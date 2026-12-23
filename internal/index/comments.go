package index

import (
	"context"
	"strings"
)

// commentsDir is the folder name that holds comment notes (#363): a comment
// on selected text is an ordinary note at DIR/_comments/ID.md, linked from
// the commented note by the wikilink [[ID|selected text]].
const commentsDir = "_comments"

// DefaultCommentsLimit is how many comment notes Comments lists when asked
// for no limit.
const DefaultCommentsLimit = 500

// Comment is one comment note with the notes that link to it.
type Comment struct {
	Path       string   `json:"path"`
	ID         string   `json:"id"`
	Title      string   `json:"title"`
	LinkedFrom []string `json:"linkedFrom"` // notes with a link to it, by path
	Orphan     bool     `json:"orphan"`     // no note links to it
}

// IsCommentPath reports whether path is a comment note: a markdown file that
// sits directly in a folder named _comments.
func IsCommentPath(path string) bool {
	if !strings.HasSuffix(path, ".md") {
		return false
	}
	// the file is the last segment, its folder the one before it
	parts := strings.Split(path, "/")
	return len(parts) >= 2 && parts[len(parts)-2] == commentsDir
}

// Comments lists the comment notes (notes directly under a _comments folder)
// in path order, at most limit of them (DefaultCommentsLimit when limit <= 0),
// each with the notes that link to it. A comment nothing links to is an orphan.
func (x *Index) Comments(ctx context.Context, limit int) ([]Comment, error) {
	if limit <= 0 {
		limit = DefaultCommentsLimit
	}
	rows, err := x.db.QueryContext(ctx, `
		SELECT d.path, d.id, d.title, COALESCE(l.from_path, '')
		FROM docs d
		LEFT JOIN (SELECT DISTINCT from_path, to_path FROM links) l ON l.to_path = d.path
		WHERE d.path LIKE '%\_comments/%' ESCAPE '\'
		ORDER BY d.path, l.from_path`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []Comment{}
	for rows.Next() {
		var path, id, title, from string
		if err := rows.Scan(&path, &id, &title, &from); err != nil {
			return nil, err
		}
		if !IsCommentPath(path) {
			continue
		}
		if n := len(out); n == 0 || out[n-1].Path != path {
			if n == limit {
				break
			}
			out = append(out, Comment{Path: path, ID: id, Title: title, LinkedFrom: []string{}, Orphan: true})
		}
		if from != "" {
			c := &out[len(out)-1]
			c.LinkedFrom = append(c.LinkedFrom, from)
			c.Orphan = false
		}
	}
	return out, rows.Err()
}
