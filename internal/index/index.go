// Package index is the disposable per-notebook full-text search index.
//
// index.db lives in the notebook app dir and holds no primary data: every
// row is derived from vault files and the whole database can be deleted and
// rebuilt at any time. Corrupt files are quarantined, never repaired.
package index

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"noteroot/internal/frontmatter"
	"noteroot/internal/markdown"
	"noteroot/internal/state"
	"noteroot/internal/vault"
)

// Index is a per-notebook FTS5 search index over vault notes.
type Index struct {
	db *state.DB
	st *state.DB
	// shared marks db as the process-wide in-memory index of an encrypted
	// notebook (see volatile.go): closing one request's Index must not
	// close it.
	shared bool
}

// Open creates or opens the index database, quarantining corrupt files.
// The parent directory is created when missing. stateDBPath is the
// notebook's durable state.db: the index holds it open because link
// resolution reads note_identity (design §5.1) and the backfill pass
// (design §3) writes it during Build/Update.
func Open(ctx context.Context, dbPath, stateDBPath string) (*Index, bool, error) {
	return OpenFor(ctx, dbPath, stateDBPath, "")
}

// OpenFor is Open for a notebook whose files live under root: when root is
// encrypted, the state.db paths the index reads and writes are sealed with
// the notebook's key. An empty root opens the state database plain.
func OpenFor(ctx context.Context, dbPath, stateDBPath, root string) (*Index, bool, error) {
	if dir := filepath.Dir(dbPath); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, false, err
		}
	}
	var st *state.DB
	var stRebuilt bool
	var err error
	if root == "" {
		st, stRebuilt, err = state.Open(ctx, stateDBPath)
	} else {
		st, stRebuilt, err = state.OpenFor(ctx, stateDBPath, root)
	}
	if err != nil {
		return nil, false, err
	}
	if mem, ok, err := volatileDB(dbPath, func(d *sql.DB) error { return Migrate(ctx, d) }); ok {
		if err != nil {
			_ = st.Close()
			return nil, false, err
		}
		return &Index{db: mem, st: st, shared: true}, stRebuilt, nil
	}
	db, rebuilt, err := state.OpenDB(ctx, dbPath, Migrate)
	if err != nil {
		_ = st.Close()
		return nil, false, err
	}
	return &Index{db: db, st: st}, rebuilt || stRebuilt, nil
}

func (x *Index) Close() error {
	var err error
	if !x.shared {
		err = x.db.Close()
	}
	if stErr := x.st.Close(); err == nil {
		err = stErr
	}
	return err
}

// Stats reports what a Build or Update did. Files is notes scanned;
// Updated, Deleted and Skipped classify the notes that needed action.
type Stats struct {
	Files   int
	Updated int
	Deleted int
	Skipped int // unreadable notes; counted, never fatal

	// linksExamined is how many stored link rows the last Update looked
	// at to re-resolve; it must track the edit, never the vault size.
	linksExamined int

	// identityFullPass reports that this round re-read the whole vault to
	// backfill note_identity; it must be true once per state.db.
	identityFullPass bool
}

// Hit is one ranked search result.
//
// Snippet marks matches with \x01..\x02 control bytes, never HTML: callers
// serving snippets into HTML must escape first, then convert the markers to
// tags. Raw note text can contain anything, including tags that look exactly
// like highlight markup.
type Hit struct {
	Path    string
	Title   string
	Snippet string
	Rank    float64
}

// Build reindexes the whole vault from scratch in one transaction.
func (x *Index) Build(ctx context.Context, v *vault.Vault) (Stats, error) {
	start := time.Now()
	stats, err := x.build(ctx, v)
	trace(ctx, "index: build", start, err, statsAttrs(v.Root(), stats)...)
	return stats, err
}

func (x *Index) build(ctx context.Context, v *vault.Vault) (Stats, error) {
	notes, err := listNotes(v)
	if err != nil {
		return Stats{}, err
	}
	docs, stats := readAll(ctx, v, notes)
	if err := ctx.Err(); err != nil {
		return Stats{}, err
	}
	// Backfill note_identity before resolving: the durable map feeds id
	// links (design §5.1) and a full rebuild is the one moment where a
	// full vault pass is cheap enough to be free (design §3).
	if _, err := x.st.SyncIdentityFromVault(ctx, v); err != nil {
		return Stats{}, err
	}
	if err := x.st.MarkIdentityPass(ctx); err != nil {
		return Stats{}, err
	}
	if err := x.metaSet(ctx, metaIdentitySynced, "1"); err != nil {
		return Stats{}, err
	}
	idMap, err := x.st.IdentityMap(ctx)
	if err != nil {
		return Stats{}, err
	}
	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return Stats{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM docs`); err != nil {
		_ = tx.Rollback()
		return Stats{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM docs_fts`); err != nil {
		_ = tx.Rollback()
		return Stats{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM links`); err != nil {
		_ = tx.Rollback()
		return Stats{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM doc_tags`); err != nil {
		_ = tx.Rollback()
		return Stats{}, err
	}
	for _, d := range docs {
		if err := insertDoc(ctx, tx, d); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
	}
	// Build resolution map and store links
	resolver := buildResolver(docs, idMap)
	for _, d := range docs {
		if err := storeLinks(ctx, tx, d, resolver); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Stats{}, err
	}
	return stats, nil
}

// Update reindexes changed notes and drops indexed notes that are gone,
// using stored mtime and size as the change signal.
func (x *Index) Update(ctx context.Context, v *vault.Vault) (Stats, error) {
	start := time.Now()
	stats, err := x.update(ctx, v)
	trace(ctx, "index: update", start, err, statsAttrs(v.Root(), stats)...)
	return stats, err
}

func (x *Index) update(ctx context.Context, v *vault.Vault) (Stats, error) {
	notes, err := listNotes(v)
	if err != nil {
		return Stats{}, err
	}
	known, err := x.known(ctx)
	if err != nil {
		return Stats{}, err
	}
	var stats Stats
	var changed []doc
	seen := make(map[string]bool, len(notes))
	for _, n := range notes {
		if err := ctx.Err(); err != nil {
			return Stats{}, err
		}
		stats.Files++
		reportProgress(ctx, stats.Files, len(notes))
		seen[n.Path] = true
		prev, ok := known[n.Path]
		if ok && prev.mtime == n.ModTime && prev.size == n.Size {
			continue
		}
		d, ok := readOne(v, n)
		if !ok {
			stats.Skipped++
			continue
		}
		changed = append(changed, d)
	}
	var gone []string
	for p := range known {
		if !seen[p] {
			gone = append(gone, p)
		}
	}
	// Keep note_identity in step with what this Update already knows
	// changed or vanished (design §3 backfill): nothing else can differ
	// from the vault without tripping the mtime/size comparison above.
	full, err := x.syncIdentity(ctx, v, changed, gone)
	if err != nil {
		return Stats{}, err
	}
	stats.identityFullPass = full
	if len(changed) == 0 && len(gone) == 0 {
		return stats, nil
	}
	tx, err := x.db.BeginTx(ctx, nil)
	if err != nil {
		return Stats{}, err
	}
	// What this round can re-point: remember the keys the old versions
	// answered to before they are overwritten or removed.
	aff := newAffected()
	for _, d := range changed {
		aff.addDoc(d)
		if err := aff.addStored(ctx, tx, d.path); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
	}
	for _, p := range gone {
		if err := aff.addStored(ctx, tx, p); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
	}
	for _, d := range changed {
		if err := upsertDoc(ctx, tx, d); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
	}
	for _, p := range gone {
		if _, err := tx.ExecContext(ctx, `DELETE FROM docs WHERE path = ?`, p); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM docs_fts WHERE path = ?`, p); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM links WHERE from_path = ?`, p); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM doc_tags WHERE path = ?`, p); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
	}
	// Rebuild links for changed docs from a resolver over ALL current
	// docs (changed + unchanged) plus the durable identity map, then
	// reconcile every stored row: an edit that never touched the linking
	// note can still re-point or dead-end its targets (title change,
	// rename, deletion).
	allDocs, err := x.loadAllDocs(ctx, tx)
	if err != nil {
		_ = tx.Rollback()
		return Stats{}, err
	}
	idMap, err := x.st.IdentityMap(ctx)
	if err != nil {
		_ = tx.Rollback()
		return Stats{}, err
	}
	resolver := buildResolver(allDocs, idMap)
	for _, d := range changed {
		// Delete old links first
		if _, err := tx.ExecContext(ctx, `DELETE FROM links WHERE from_path = ?`, d.path); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
		if err := storeLinks(ctx, tx, d, resolver); err != nil {
			_ = tx.Rollback()
			return Stats{}, err
		}
	}
	aff.addIdentity(idMap)
	examined, err := reconcileLinks(ctx, tx, resolver, aff)
	if err != nil {
		_ = tx.Rollback()
		return Stats{}, err
	}
	if err := tx.Commit(); err != nil {
		return Stats{}, err
	}
	stats.Updated = len(changed)
	stats.Deleted = len(gone)
	stats.linksExamined = examined
	return stats, nil
}

// metaIdentitySynced marks the one-time full backfill of note_identity
// as done; after that only changed/gone paths are synced.
const metaIdentitySynced = "identity_synced"

func (x *Index) metaSet(ctx context.Context, key, value string) error {
	_, err := x.db.ExecContext(ctx,
		`INSERT INTO meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// syncIdentity applies the identity backfill rules to one Update round.
// A full vault pass runs when either marker is missing: the index one
// (first run after an upgrade or index rebuild) or the one in state.db
// (state.db recreated under a healthy index.db, which also lost the map).
// An empty map alone is not a trigger: a vault where no note carries an
// id legitimately has none. Otherwise only the changed and gone paths are
// touched. It reports whether the full pass ran.
func (x *Index) syncIdentity(ctx context.Context, v *vault.Vault, changed []doc, gone []string) (bool, error) {
	marker, err := x.metaGet(ctx, metaIdentitySynced)
	if err != nil {
		return false, err
	}
	full := marker != "1"
	if !full {
		done, err := x.st.IdentityPassDone(ctx)
		if err != nil {
			return false, err
		}
		full = !done
	}
	if full {
		if _, err := x.st.SyncIdentityFromVault(ctx, v); err != nil {
			return false, err
		}
		if err := x.st.MarkIdentityPass(ctx); err != nil {
			return false, err
		}
		return true, x.metaSet(ctx, metaIdentitySynced, "1")
	}
	updates := make(map[string]string, len(changed))
	for _, d := range changed {
		updates[d.path] = d.id
	}
	_, err = x.st.SyncIdentityPaths(ctx, updates, gone)
	return false, err
}

func (x *Index) metaGet(ctx context.Context, key string) (string, error) {
	var v string
	err := x.db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err != nil:
		return "", err
	}
	return v, nil
}

// affected is what one Update can change in the resolver: the keys a
// link target may use to reach a changed or removed note (id, path, path
// stem, title, aliases, identity-map uids), taken from its old and new
// versions, and the paths themselves. buildResolver is a pure function
// of the docs and the identity map, so a link row whose target is not in
// keys and whose to_path is not in paths resolves exactly as before.
type affected struct {
	keys  map[string]bool
	paths map[string]bool
}

func newAffected() *affected {
	return &affected{keys: map[string]bool{}, paths: map[string]bool{}}
}

func (a *affected) addDoc(d doc) {
	a.paths[d.path] = true
	a.keys[d.path] = true
	a.keys[strings.TrimSuffix(d.path, ".md")] = true
	a.keys[d.title] = true
	if d.id != "" {
		a.keys[d.id] = true
	}
	for _, al := range strings.Split(d.aliases, "\n") {
		if al = strings.TrimSpace(al); al != "" {
			a.keys[al] = true
		}
	}
}

// addStored adds the version of path currently in docs, if any.
func (a *affected) addStored(ctx context.Context, tx *sql.Tx, path string) error {
	d := doc{path: path}
	err := tx.QueryRowContext(ctx, `SELECT title, id, aliases FROM docs WHERE path = ?`, path).
		Scan(&d.title, &d.id, &d.aliases)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.paths[path] = true
		return nil
	case err != nil:
		return err
	}
	a.addDoc(d)
	return nil
}

// addIdentity adds the uids the durable map binds to affected paths.
func (a *affected) addIdentity(idMap map[string]string) {
	for uid, p := range idMap {
		if a.paths[p] {
			a.keys[uid] = true
		}
	}
}

// linkChunk bounds the number of bound variables per query.
const linkChunk = 500

// reconcileLinks re-resolves the stored link rows an Update can have
// affected against resolver and rewrites those whose to_path drifted. A
// stale to_path is a correctness bug, not a freshness nicety: a deleted
// target must become a dead link, a renamed title must re-point, and the
// rendered HTML, which reads these rows, must agree with the panels. It
// returns the number of rows examined, which depends on the edit and not
// on the total number of links (indexes links_target and links_to_path).
func reconcileLinks(ctx context.Context, tx *sql.Tx, resolver map[string]string, aff *affected) (int, error) {
	type row struct{ from, target string }
	seen := map[row]bool{}
	type drift struct{ from, target, want string }
	var fixes []drift
	scan := func(column string, values map[string]bool) error {
		list := make([]string, 0, len(values))
		for v := range values {
			list = append(list, v)
		}
		for start := 0; start < len(list); start += linkChunk {
			chunk := list[start:min(start+linkChunk, len(list))]
			args := make([]any, len(chunk))
			marks := make([]byte, 0, 2*len(chunk))
			for i, v := range chunk {
				args[i] = v
				if i > 0 {
					marks = append(marks, ',')
				}
				marks = append(marks, '?')
			}
			rows, err := tx.QueryContext(ctx,
				`SELECT from_path, target, to_path FROM links WHERE `+column+` IN (`+string(marks)+`)`, args...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var r row
				var cur string
				if err := rows.Scan(&r.from, &r.target, &cur); err != nil {
					_ = rows.Close()
					return err
				}
				if seen[r] {
					continue
				}
				seen[r] = true
				if want := resolver[r.target]; want != cur {
					fixes = append(fixes, drift{r.from, r.target, want})
				}
			}
			err = rows.Err()
			_ = rows.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	if err := scan("target", aff.keys); err != nil {
		return 0, err
	}
	if err := scan("to_path", aff.paths); err != nil {
		return 0, err
	}
	for _, f := range fixes {
		if _, err := tx.ExecContext(ctx,
			`UPDATE links SET to_path = ? WHERE from_path = ? AND target = ?`,
			f.want, f.from, f.target); err != nil {
			return 0, err
		}
	}
	return len(seen), nil
}

const defaultLimit = 50

// Search returns ranked hits with snippets. Malformed FTS5 queries,
// including unbalanced quotes, are reported as errors.
func (x *Index) Search(ctx context.Context, query string, limit int) ([]Hit, error) {
	start := time.Now()
	hits, err := x.search(ctx, query, limit)
	// The length, not the text: what someone searched for stays out of the log.
	trace(ctx, "index: search", start, err, "query_len", len(query), "hits", len(hits))
	return hits, err
}

func (x *Index) search(ctx context.Context, query string, limit int) ([]Hit, error) {
	if limit <= 0 {
		limit = defaultLimit
	}
	rows, err := x.db.QueryContext(ctx, `
		SELECT path, title, rank,
			snippet(docs_fts, 3, char(1), char(2), '…', 12) AS snippet
		FROM docs_fts WHERE docs_fts MATCH ? ORDER BY rank LIMIT ?`,
		query, limit)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var hits []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.Path, &h.Title, &h.Rank, &h.Snippet); err != nil {
			return nil, err
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	return hits, nil
}

type doc struct {
	path    string
	title   string
	id      string
	aliases string
	tags    string
	tagList []string // normalized, de-duplicated, for doc_tags
	body    string
	links   []markdown.Wikilink // parsed by the same extension that renders them
	mtime   int64
	size    int64
	simhash sql.NullInt64 // fingerprint of the body; NULL when too short
}

func listNotes(v *vault.Vault) ([]*vault.Node, error) {
	t, err := v.Tree()
	if err != nil {
		return nil, err
	}
	var out []*vault.Node
	var walk func(n *vault.Node)
	walk = func(n *vault.Node) {
		for _, c := range n.Children {
			if c.IsDir {
				walk(c)
			} else {
				out = append(out, c)
			}
		}
	}
	walk(t)
	return out, nil
}

func readAll(ctx context.Context, v *vault.Vault, notes []*vault.Node) ([]doc, Stats) {
	var docs []doc
	var stats Stats
	for _, n := range notes {
		if err := ctx.Err(); err != nil {
			return nil, Stats{}
		}
		stats.Files++
		reportProgress(ctx, stats.Files, len(notes))
		d, ok := readOne(v, n)
		if !ok {
			stats.Skipped++
			continue
		}
		docs = append(docs, d)
	}
	return docs, stats
}

func readOne(v *vault.Vault, n *vault.Node) (doc, bool) {
	rel := n.Path
	src, err := v.Read(rel)
	if err != nil {
		return doc{}, false
	}
	parsed := frontmatter.Parse(src)
	title := parsed.Title
	if title == "" {
		title = strings.TrimSuffix(path.Base(rel), ".md")
	}
	aliases := frontmatter.Strings(parsed.Meta, "aliases")
	var fp sql.NullInt64
	if h, ok := SimHash(string(parsed.Body)); ok {
		fp = sql.NullInt64{Int64: int64(h), Valid: true}
	}
	return doc{
		path:    rel,
		title:   title,
		id:      parsed.ID,
		aliases: strings.Join(aliases, "\n"),
		tags:    strings.Join(frontmatter.Strings(parsed.Meta, "tags"), " "),
		tagList: normalizeTags(frontmatter.Strings(parsed.Meta, "tags")),
		body:    string(parsed.Body),
		links:   markdown.ExtractWikilinks(parsed.Body),
		mtime:   n.ModTime,
		size:    n.Size,
		simhash: fp,
	}, true
}

func insertDoc(ctx context.Context, tx *sql.Tx, d doc) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO docs(path, title, id, aliases, mtime, size, simhash) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		d.path, d.title, d.id, d.aliases, d.mtime, d.size, d.simhash); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO docs_fts(path, title, tags, body) VALUES (?, ?, ?, ?)`,
		d.path, d.title, d.tags, d.body); err != nil {
		return err
	}
	return storeTags(ctx, tx, d)
}

func upsertDoc(ctx context.Context, tx *sql.Tx, d doc) error {
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO docs(path, title, id, aliases, mtime, size, simhash) VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(path) DO UPDATE SET title=excluded.title, id=excluded.id, aliases=excluded.aliases, mtime=excluded.mtime, size=excluded.size, simhash=excluded.simhash`,
		d.path, d.title, d.id, d.aliases, d.mtime, d.size, d.simhash); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM docs_fts WHERE path = ?`, d.path); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO docs_fts(path, title, tags, body) VALUES (?, ?, ?, ?)`,
		d.path, d.title, d.tags, d.body); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM doc_tags WHERE path = ?`, d.path); err != nil {
		return err
	}
	return storeTags(ctx, tx, d)
}

// normalizeTags trims whitespace and a leading '#', drops empties and
// duplicates, keeping first-seen order.
func normalizeTags(raw []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, t := range raw {
		t = strings.TrimPrefix(strings.TrimSpace(t), "#")
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}

func storeTags(ctx context.Context, tx *sql.Tx, d doc) error {
	for _, t := range d.tagList {
		if _, err := tx.ExecContext(ctx, `INSERT INTO doc_tags(path, tag) VALUES (?, ?)`, d.path, t); err != nil {
			return err
		}
	}
	return nil
}

// Tags returns every tag with the notes carrying it (sorted paths), read
// from the index instead of re-parsing every note.
func (x *Index) Tags(ctx context.Context) (map[string][]string, error) {
	rows, err := x.db.QueryContext(ctx, `SELECT tag, path FROM doc_tags ORDER BY tag, path`)
	if err != nil {
		return nil, fmt.Errorf("tags: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := map[string][]string{}
	for rows.Next() {
		var tag, p string
		if err := rows.Scan(&tag, &p); err != nil {
			return nil, fmt.Errorf("tags: %w", err)
		}
		out[tag] = append(out[tag], p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tags: %w", err)
	}
	return out, nil
}

type stored struct {
	mtime int64
	size  int64
}

func (x *Index) known(ctx context.Context) (map[string]stored, error) {
	rows, err := x.db.QueryContext(ctx, `SELECT path, mtime, size FROM docs`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]stored{}
	for rows.Next() {
		var p string
		var s stored
		if err := rows.Scan(&p, &s.mtime, &s.size); err != nil {
			return nil, err
		}
		out[p] = s
	}
	return out, rows.Err()
}

// loadAllDocs reads all indexed docs (for building a complete resolver).
// Uses the provided transaction so it sees docs upserted in the same tx.
func (x *Index) loadAllDocs(ctx context.Context, tx *sql.Tx) ([]doc, error) {
	rows, err := tx.QueryContext(ctx, `SELECT path, title, id, aliases FROM docs`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var docs []doc
	for rows.Next() {
		var d doc
		if err := rows.Scan(&d.path, &d.title, &d.id, &d.aliases); err != nil {
			return nil, err
		}
		docs = append(docs, d)
	}
	return docs, rows.Err()
}

// buildResolver creates the resolution map in design §5 order — exact
// id, path stem, unique title, unique alias — first match wins, so a
// later class can never shadow an earlier one.
//
// idMap is the durable note_identity map (uid→path) behind §5.1: ids it
// owns resolve even when the frontmatter id was lost, as long as the
// path is still indexed. Ids parsed from frontmatter count only when
// they are well-formed and unique across the vault — two notes sharing
// an id is ambiguous and renders dead rather than guessing.
//
// Aliases are newline-joined in doc.aliases (one entry per line) so a
// multi-word alias stays one alias; each doc counts an alias at most
// once, and only aliases unique across docs resolve.
func buildResolver(docs []doc, idMap map[string]string) map[string]string {
	res := make(map[string]string)

	have := make(map[string]bool, len(docs))
	for _, d := range docs {
		have[d.path] = true
	}

	// 1. Exact id: durable map first, then unique frontmatter ids that
	// the map does not already own.
	for uid, p := range idMap {
		if !frontmatter.ValidID(uid) || !have[p] {
			continue
		}
		if _, exists := res[uid]; !exists {
			res[uid] = p
		}
	}
	idCount := make(map[string]int, len(docs))
	for _, d := range docs {
		if d.id != "" && frontmatter.ValidID(d.id) {
			idCount[d.id]++
		}
	}
	for _, d := range docs {
		if d.id == "" || idCount[d.id] != 1 {
			continue
		}
		if _, exists := res[d.id]; !exists {
			res[d.id] = d.path
		}
	}

	// 2. Path stem and full path.
	for _, d := range docs {
		stem := strings.TrimSuffix(d.path, ".md")
		if _, exists := res[stem]; !exists {
			res[stem] = d.path
		}
		if _, exists := res[d.path]; !exists {
			res[d.path] = d.path
		}
	}

	// 3. Unique titles (case-sensitive, per design §5), as a full class
	// before aliases so a title never loses to another note's alias.
	titleCount := make(map[string]int, len(docs))
	for _, d := range docs {
		titleCount[d.title]++
	}
	for _, d := range docs {
		if titleCount[d.title] != 1 {
			continue
		}
		if _, exists := res[d.title]; !exists {
			res[d.title] = d.path
		}
	}

	// 4. Unique aliases, counted per doc so one note repeating an alias
	// cannot make its own alias ambiguous; they only fill keys the
	// earlier classes left open.
	aliasCount := make(map[string]int)
	aliasSets := make([]map[string]bool, len(docs))
	for i, d := range docs {
		set := make(map[string]bool)
		for _, a := range strings.Split(d.aliases, "\n") {
			a = strings.TrimSpace(a)
			if a == "" || set[a] {
				continue
			}
			set[a] = true
			aliasCount[a]++
		}
		aliasSets[i] = set
	}
	for i, d := range docs {
		for a := range aliasSets[i] {
			if aliasCount[a] != 1 {
				continue
			}
			if _, exists := res[a]; !exists {
				res[a] = d.path
			}
		}
	}
	return res
}

// storeLinks resolves each wikilink in doc and inserts a links row,
// keeping the display label so the outgoing panel can show it.
func storeLinks(ctx context.Context, tx *sql.Tx, d doc, resolver map[string]string) error {
	for _, wl := range d.links {
		toPath := resolver[wl.Target]
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO links(from_path, target, to_path, label) VALUES (?, ?, ?, ?)`,
			d.path, wl.Target, toPath, wl.Label); err != nil {
			return err
		}
	}
	return nil
}

// Link describes one wikilink with its resolution status. JSON tags pin
// the API shape of design §7 (lowercase keys; label only when the
// source wikilink set one).
type Link struct {
	Target string `json:"target,omitempty"` // raw wikilink target text
	Path   string `json:"path"`             // resolved path, "" if unresolved
	Title  string `json:"title"`            // title of resolved note, "" if unresolved
	Label  string `json:"label,omitempty"`  // display text when the source used [[target|label]]
}

// Backlinks returns notes that link to the given path (incoming).
func (x *Index) Backlinks(ctx context.Context, targetPath string) ([]Link, error) {
	rows, err := x.db.QueryContext(ctx, `
		SELECT DISTINCT l.from_path, d.title
		FROM links l
		JOIN docs d ON d.path = l.from_path
		WHERE l.to_path = ?
		ORDER BY d.title`, targetPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var links []Link
	for rows.Next() {
		var link Link
		if err := rows.Scan(&link.Path, &link.Title); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

// Outgoing returns wikilinks from the given path with resolution (forward).
func (x *Index) Outgoing(ctx context.Context, fromPath string) ([]Link, error) {
	rows, err := x.db.QueryContext(ctx, `
		SELECT l.target, l.to_path, COALESCE(d.title, '') AS title, l.label
		FROM links l
		LEFT JOIN docs d ON d.path = l.to_path
		WHERE l.from_path = ?
		ORDER BY l.target`, fromPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var links []Link
	for rows.Next() {
		var link Link
		if err := rows.Scan(&link.Target, &link.Path, &link.Title, &link.Label); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}
