// Package store is the per-notebook ai-<slug>.db (design 6.3): chunks with their
// vectors, the per-file state the reconcile sweep diffs against, the run audit
// rows and the cost ledger. The file holds plaintext note text and embeddings,
// so it is as sensitive as the vault: 0600 in a 0700 directory, never exported.
package store

import (
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	_ "modernc.org/sqlite" // pure Go driver, registered as "sqlite"
)

// SchemaVersion is carried in PRAGMA user_version from day one.
const SchemaVersion = 1

// File states recorded in file_state.status. Anything else starting with
// "skip:" is a reason the note is deliberately not indexed.
const StatusIndexed = "indexed"

// ErrNewerSchema is returned when the file was written by a newer sidecar.
var ErrNewerSchema = errors.New("store: database schema is newer than this sidecar")

var slugRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

const schema = `
CREATE TABLE IF NOT EXISTS chunk (
  id           INTEGER PRIMARY KEY,
  path         TEXT NOT NULL,
  ordinal      INTEGER NOT NULL,
  byte_start   INTEGER NOT NULL,
  byte_end     INTEGER NOT NULL,
  line_start   INTEGER NOT NULL,
  line_end     INTEGER NOT NULL,
  breadcrumb   TEXT NOT NULL,
  title        TEXT NOT NULL,
  tags         TEXT NOT NULL,
  text         TEXT NOT NULL,
  content_hash TEXT NOT NULL,
  etag         TEXT NOT NULL,
  model_id     TEXT NOT NULL,
  vec          BLOB,
  UNIQUE(path, byte_start, content_hash)
);
CREATE INDEX IF NOT EXISTS chunk_path ON chunk(path);
CREATE TABLE IF NOT EXISTS file_state (
  path       TEXT PRIMARY KEY,
  etag       TEXT NOT NULL,
  size       INTEGER NOT NULL,
  mtime      INTEGER NOT NULL,
  status     TEXT NOT NULL,
  chunks     INTEGER NOT NULL,
  model_id   TEXT NOT NULL,
  indexed_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS run (
  run_id       TEXT PRIMARY KEY,
  created_at   INTEGER NOT NULL,
  question_len INTEGER NOT NULL,
  status       TEXT NOT NULL,
  retrieved    TEXT NOT NULL,
  answer       TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS run_cite (
  run_id TEXT NOT NULL REFERENCES run(run_id) ON DELETE CASCADE,
  path   TEXT NOT NULL,
  PRIMARY KEY (run_id, path)
);
CREATE INDEX IF NOT EXISTS run_cite_path ON run_cite(path);
CREATE TABLE IF NOT EXISTS ledger (
  id         INTEGER PRIMARY KEY,
  run_id     TEXT NOT NULL,
  at         INTEGER NOT NULL,
  model      TEXT NOT NULL,
  tokens_in  INTEGER NOT NULL,
  tokens_out INTEGER NOT NULL,
  usd        REAL NOT NULL
);
`

// Store is one notebook's database. It is safe for concurrent use.
type Store struct {
	db *sql.DB
}

// FileState is what the sweep remembers about one note.
type FileState struct {
	Path      string
	ETag      string
	Size      int64
	MTime     int64
	Status    string
	Chunks    int
	ModelID   string
	IndexedAt int64
}

// Chunk is a stored chunk. Vec is normalised by the caller.
type Chunk struct {
	ID         int64
	Path       string
	Ordinal    int
	ByteStart  int
	ByteEnd    int
	LineStart  int
	LineEnd    int
	Breadcrumb string
	Title      string
	Tags       []string
	Text       string
	Hash       string
	ETag       string
	Model      string
	Vec        []float32
}

// Run is a row of the audit table (written by the chat backend).
type Run struct {
	ID          string
	CreatedAt   int64
	QuestionLen int
	Status      string
	Retrieved   string
	Answer      string
}

// Ledger is one cost row.
type Ledger struct {
	RunID     string
	At        int64
	Model     string
	TokensIn  int
	TokensOut int
	USD       float64
}

func dbPath(dir, slug string) (string, error) {
	if !slugRe.MatchString(slug) {
		return "", fmt.Errorf("store: invalid notebook slug")
	}
	return filepath.Join(dir, "ai-"+slug+".db"), nil
}

// Open creates dir (0700) and ai-<slug>.db (0600) when missing and migrates the
// schema. An existing directory that others can read is refused.
func Open(dir, slug string) (*Store, error) {
	file, err := dbPath(dir, slug)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("store: create data dir: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("store: data dir: %w", err)
	} else if !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("store: data dir must be a directory with mode 0700 (it holds plaintext note text)")
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("store: create database: %w", err)
	}
	_ = f.Close()
	u := url.URL{Scheme: "file", Path: file, RawQuery: "_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=secure_delete(1)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("store: open: %w", err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate() error {
	var v int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		return fmt.Errorf("store: read schema version: %w", err)
	}
	if v > SchemaVersion {
		return fmt.Errorf("%w (file %d, sidecar %d)", ErrNewerSchema, v, SchemaVersion)
	}
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("store: create schema: %w", err)
	}
	if _, err := s.db.Exec(fmt.Sprintf("PRAGMA user_version = %d", SchemaVersion)); err != nil {
		return fmt.Errorf("store: set schema version: %w", err)
	}
	return nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// Remove deletes a notebook's database and its WAL files (the documented
// delete-notebook-data command). A missing file is not an error.
func Remove(dir, slug string) error {
	file, err := dbPath(dir, slug)
	if err != nil {
		return err
	}
	for _, f := range []string{file, file + "-wal", file + "-shm"} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("store: remove %s: %w", filepath.Base(f), err)
		}
	}
	return nil
}

func encodeVec(v []float32) []byte {
	if v == nil {
		return nil
	}
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

func decodeVec(b []byte) ([]float32, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if len(b)%4 != 0 {
		return nil, fmt.Errorf("store: vector blob of %d bytes", len(b))
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v, nil
}

func encodeTags(t []string) string {
	b, _ := json.Marshal(t)
	return string(b)
}

func decodeTags(s string) []string {
	var t []string
	_ = json.Unmarshal([]byte(s), &t)
	return t
}

// ReplaceFile swaps every chunk of fs.Path for chunks and records the file
// state, in one transaction. With no chunks it only records the state (a
// deliberate skip). It returns the chunks with their ids.
func (s *Store) ReplaceFile(fs FileState, chunks []Chunk) ([]Chunk, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("DELETE FROM chunk WHERE path = ?", fs.Path); err != nil {
		return nil, fmt.Errorf("store: clear chunks: %w", err)
	}
	out := make([]Chunk, len(chunks))
	for i, c := range chunks {
		res, err := tx.Exec(`INSERT INTO chunk(path,ordinal,byte_start,byte_end,line_start,line_end,breadcrumb,title,tags,text,content_hash,etag,model_id,vec)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			fs.Path, c.Ordinal, c.ByteStart, c.ByteEnd, c.LineStart, c.LineEnd, c.Breadcrumb, c.Title,
			encodeTags(c.Tags), c.Text, c.Hash, c.ETag, c.Model, encodeVec(c.Vec))
		if err != nil {
			return nil, fmt.Errorf("store: insert chunk: %w", err)
		}
		c.Path = fs.Path
		c.ID, _ = res.LastInsertId()
		out[i] = c
	}
	if fs.IndexedAt == 0 {
		fs.IndexedAt = time.Now().Unix()
	}
	fs.Chunks = len(chunks)
	if _, err := tx.Exec(`INSERT OR REPLACE INTO file_state(path,etag,size,mtime,status,chunks,model_id,indexed_at) VALUES(?,?,?,?,?,?,?,?)`,
		fs.Path, fs.ETag, fs.Size, fs.MTime, fs.Status, fs.Chunks, fs.ModelID, fs.IndexedAt); err != nil {
		return nil, fmt.Errorf("store: record state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit: %w", err)
	}
	return out, nil
}

// States returns the per-file state by path.
func (s *Store) States() (map[string]FileState, error) {
	rows, err := s.db.Query("SELECT path,etag,size,mtime,status,chunks,model_id,indexed_at FROM file_state")
	if err != nil {
		return nil, fmt.Errorf("store: states: %w", err)
	}
	defer rows.Close()
	out := map[string]FileState{}
	for rows.Next() {
		var f FileState
		if err := rows.Scan(&f.Path, &f.ETag, &f.Size, &f.MTime, &f.Status, &f.Chunks, &f.ModelID, &f.IndexedAt); err != nil {
			return nil, fmt.Errorf("store: scan state: %w", err)
		}
		out[f.Path] = f
	}
	return out, rows.Err()
}

// VectorsByHash returns the stored vectors of path made by model, by content
// hash, so an edit that leaves most chunks alone re-embeds only the new ones.
func (s *Store) VectorsByHash(path, model string) (map[string][]float32, error) {
	rows, err := s.db.Query("SELECT content_hash, vec FROM chunk WHERE path = ? AND model_id = ? AND vec IS NOT NULL", path, model)
	if err != nil {
		return nil, fmt.Errorf("store: vectors: %w", err)
	}
	defer rows.Close()
	out := map[string][]float32{}
	for rows.Next() {
		var h string
		var blob []byte
		if err := rows.Scan(&h, &blob); err != nil {
			return nil, fmt.Errorf("store: scan vector: %w", err)
		}
		v, err := decodeVec(blob)
		if err != nil {
			return nil, err
		}
		out[h] = v
	}
	return out, rows.Err()
}

// LoadVectors streams id, path, model and vector of every chunk (no text) to
// fill the resident matrix at startup.
func (s *Store) LoadVectors(fn func(Chunk) error) error {
	rows, err := s.db.Query("SELECT id, path, model_id, vec FROM chunk WHERE vec IS NOT NULL ORDER BY id")
	if err != nil {
		return fmt.Errorf("store: load vectors: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var c Chunk
		var blob []byte
		if err := rows.Scan(&c.ID, &c.Path, &c.Model, &blob); err != nil {
			return fmt.Errorf("store: scan vector: %w", err)
		}
		if c.Vec, err = decodeVec(blob); err != nil {
			return err
		}
		if err := fn(c); err != nil {
			return err
		}
	}
	return rows.Err()
}

// ChunksByID returns the chunks that exist, by id.
func (s *Store) ChunksByID(ids []int64) (map[int64]Chunk, error) {
	out := map[int64]Chunk{}
	for _, id := range ids {
		var c Chunk
		var tags string
		var blob []byte
		err := s.db.QueryRow(`SELECT id,path,ordinal,byte_start,byte_end,line_start,line_end,breadcrumb,title,tags,text,content_hash,etag,model_id,vec
			FROM chunk WHERE id = ?`, id).Scan(&c.ID, &c.Path, &c.Ordinal, &c.ByteStart, &c.ByteEnd, &c.LineStart, &c.LineEnd,
			&c.Breadcrumb, &c.Title, &tags, &c.Text, &c.Hash, &c.ETag, &c.Model, &blob)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("store: chunk: %w", err)
		}
		c.Tags = decodeTags(tags)
		if c.Vec, err = decodeVec(blob); err != nil {
			return nil, err
		}
		out[c.ID] = c
	}
	return out, nil
}

// DeletePath purges one note: its chunks and vectors, cached text, file state
// and every run row that cites it. It returns the number of chunks removed.
func (s *Store) DeletePath(path string) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec("DELETE FROM chunk WHERE path = ?", path)
	if err != nil {
		return 0, fmt.Errorf("store: purge chunks: %w", err)
	}
	n, _ := res.RowsAffected()
	for _, q := range []string{
		"DELETE FROM run WHERE run_id IN (SELECT run_id FROM run_cite WHERE path = ?)",
		"DELETE FROM file_state WHERE path = ?",
	} {
		if _, err := tx.Exec(q, path); err != nil {
			return 0, fmt.Errorf("store: purge: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit: %w", err)
	}
	if err := s.scrub(); err != nil {
		return int(n), err
	}
	return int(n), nil
}

// scrub empties the write-ahead log after a purge. With secure_delete the freed
// pages are zeroed, but the old page images stay in the -wal file until it is
// checkpointed and truncated.
func (s *Store) scrub() error {
	var busy, logFrames, checkpointed int
	if err := s.db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logFrames, &checkpointed); err != nil {
		return fmt.Errorf("store: checkpoint after purge: %w", err)
	}
	if busy != 0 {
		return errors.New("store: checkpoint after purge was blocked")
	}
	return nil
}

// DeleteAll purges the whole notebook. The ledger (cost history) stays.
func (s *Store) DeleteAll() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, t := range []string{"chunk", "file_state", "run"} {
		if _, err := tx.Exec("DELETE FROM " + t); err != nil {
			return fmt.Errorf("store: purge %s: %w", t, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit: %w", err)
	}
	return s.scrub()
}

// Counts returns the number of known files and chunks.
func (s *Store) Counts() (files, chunks int, err error) {
	if err = s.db.QueryRow("SELECT (SELECT count(*) FROM file_state), (SELECT count(*) FROM chunk)").Scan(&files, &chunks); err != nil {
		err = fmt.Errorf("store: counts: %w", err)
	}
	return
}

// PutRun records a run and links it to the notes it retrieved or cites: a
// purge of any of them removes the run, its answer text and its retrieved paths.
func (s *Store) PutRun(r Run, cited []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("INSERT OR REPLACE INTO run(run_id,created_at,question_len,status,retrieved,answer) VALUES(?,?,?,?,?,?)",
		r.ID, r.CreatedAt, r.QuestionLen, r.Status, r.Retrieved, r.Answer); err != nil {
		return fmt.Errorf("store: put run: %w", err)
	}
	for _, p := range cited {
		if _, err := tx.Exec("INSERT OR IGNORE INTO run_cite(run_id,path) VALUES(?,?)", r.ID, p); err != nil {
			return fmt.Errorf("store: put run cite: %w", err)
		}
	}
	return tx.Commit()
}

// RunCount is the number of run rows.
func (s *Store) RunCount() (int, error) { return s.count("run") }

// LedgerCount is the number of ledger rows.
func (s *Store) LedgerCount() (int, error) { return s.count("ledger") }

func (s *Store) count(table string) (n int, err error) {
	err = s.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n)
	return
}

// AddLedger appends a cost row.
func (s *Store) AddLedger(l Ledger) error {
	_, err := s.db.Exec("INSERT INTO ledger(run_id,at,model,tokens_in,tokens_out,usd) VALUES(?,?,?,?,?,?)",
		l.RunID, l.At, l.Model, l.TokensIn, l.TokensOut, l.USD)
	if err != nil {
		return fmt.Errorf("store: ledger: %w", err)
	}
	return nil
}

// TouchState records a new size and mtime for a note whose content did not
// change (the raw ETag matched), so the next sweep skips it without a read.
func (s *Store) TouchState(path string, size, mtime int64) error {
	if _, err := s.db.Exec("UPDATE file_state SET size = ?, mtime = ? WHERE path = ?", size, mtime, path); err != nil {
		return fmt.Errorf("store: touch state: %w", err)
	}
	return nil
}

// State returns one note's recorded state.
func (s *Store) State(path string) (FileState, bool, error) {
	var f FileState
	err := s.db.QueryRow("SELECT path,etag,size,mtime,status,chunks,model_id,indexed_at FROM file_state WHERE path = ?", path).
		Scan(&f.Path, &f.ETag, &f.Size, &f.MTime, &f.Status, &f.Chunks, &f.ModelID, &f.IndexedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}
	if err != nil {
		return f, false, fmt.Errorf("store: state: %w", err)
	}
	return f, true, nil
}
