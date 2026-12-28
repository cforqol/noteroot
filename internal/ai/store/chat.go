package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// MaxRecentRuns bounds RecentRuns.
const MaxRecentRuns = 200

// MaxChunksPerPath and MaxChunksByPaths bound ChunksByPaths, so one question
// cannot load the text of fifty large notes at once.
const (
	MaxChunksPerPath = 64
	MaxChunksByPaths = 1000
)

// ChunksByPaths returns the chunks (text, no vector) of the given notes, in the
// order of paths and then by ordinal, at most MaxChunksPerPath per note and
// MaxChunksByPaths in all. Unknown paths are skipped.
func (s *Store) ChunksByPaths(paths []string) ([]Chunk, error) {
	var out []Chunk
	for _, p := range paths {
		if len(out) >= MaxChunksByPaths {
			break
		}
		rows, err := s.db.Query(`SELECT id,path,ordinal,byte_start,byte_end,line_start,line_end,breadcrumb,title,tags,text,content_hash,etag,model_id
			FROM chunk WHERE path = ? ORDER BY ordinal LIMIT ?`, p, MaxChunksPerPath)
		if err != nil {
			return nil, fmt.Errorf("store: chunks by path: %w", err)
		}
		for rows.Next() {
			var c Chunk
			var tags string
			if err := rows.Scan(&c.ID, &c.Path, &c.Ordinal, &c.ByteStart, &c.ByteEnd, &c.LineStart, &c.LineEnd,
				&c.Breadcrumb, &c.Title, &tags, &c.Text, &c.Hash, &c.ETag, &c.Model); err != nil {
				_ = rows.Close()
				return nil, fmt.Errorf("store: scan chunk: %w", err)
			}
			c.Tags = decodeTags(tags)
			out = append(out, c)
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, fmt.Errorf("store: chunks by path: %w", err)
		}
	}
	return out, nil
}

// LedgerRunsSince counts the distinct runs with a ledger row at or after at.
// The chat backend writes a zero-cost row when it accepts a run, so a purge of
// the run table (which follows a note purge) cannot lower the daily count.
func (s *Store) LedgerRunsSince(at int64) (n int, err error) {
	if err = s.db.QueryRow("SELECT count(DISTINCT run_id) FROM ledger WHERE at >= ?", at).Scan(&n); err != nil {
		err = fmt.Errorf("store: ledger runs: %w", err)
	}
	return
}

// LedgerUSDSince sums the cost rows at or after at.
func (s *Store) LedgerUSDSince(at int64) (usd float64, err error) {
	if err = s.db.QueryRow("SELECT coalesce(sum(usd), 0) FROM ledger WHERE at >= ?", at).Scan(&usd); err != nil {
		err = fmt.Errorf("store: ledger usd: %w", err)
	}
	return
}

// RecentRuns returns the newest runs first, at most limit (1 to MaxRecentRuns).
func (s *Store) RecentRuns(limit int) ([]Run, error) {
	limit = min(max(limit, 1), MaxRecentRuns)
	rows, err := s.db.Query("SELECT run_id,created_at,question_len,status,retrieved,answer FROM run ORDER BY created_at DESC, run_id DESC LIMIT ?", limit)
	if err != nil {
		return nil, fmt.Errorf("store: recent runs: %w", err)
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		var r Run
		if err := rows.Scan(&r.ID, &r.CreatedAt, &r.QuestionLen, &r.Status, &r.Retrieved, &r.Answer); err != nil {
			return nil, errors.Join(errors.New("store: scan run"), err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRun returns one run by id; ok is false when there is none (never
// started, purged with a note it retrieved, or expired).
func (s *Store) GetRun(id string) (r Run, ok bool, err error) {
	err = s.db.QueryRow("SELECT run_id,created_at,question_len,status,retrieved,answer FROM run WHERE run_id = ?", id).
		Scan(&r.ID, &r.CreatedAt, &r.QuestionLen, &r.Status, &r.Retrieved, &r.Answer)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return Run{}, false, nil
	case err != nil:
		return Run{}, false, fmt.Errorf("store: get run: %w", err)
	}
	return r, true, nil
}

// SettleLedger replaces the rows of a run with one final row, in one
// transaction: the worst-case reservation made at Start becomes the real cost.
// If it fails the reservation stays, so the monthly cap errs on the high side.
func (s *Store) SettleLedger(l Ledger) error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("store: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// a run counts for the day it started, not the day it settled
	var started int64
	if err := tx.QueryRow("SELECT min(at) FROM ledger WHERE run_id = ?", l.RunID).Scan(&started); err == nil && started > 0 {
		l.At = started
	}
	if _, err := tx.Exec("DELETE FROM ledger WHERE run_id = ?", l.RunID); err != nil {
		return fmt.Errorf("store: settle ledger: %w", err)
	}
	if _, err := tx.Exec("INSERT INTO ledger(run_id,at,model,tokens_in,tokens_out,usd) VALUES(?,?,?,?,?,?)",
		l.RunID, l.At, l.Model, l.TokensIn, l.TokensOut, l.USD); err != nil {
		return fmt.Errorf("store: settle ledger: %w", err)
	}
	return tx.Commit()
}
