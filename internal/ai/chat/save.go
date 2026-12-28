package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/save"
	"noteroot/internal/ai/store"
	"noteroot/internal/frontmatter"
)

// Errors of Save, matched with errors.Is.
var (
	ErrSaveUnavailable = errors.New("saving answers is not available for this notebook")
	ErrNothingToSave   = errors.New("this run has no answer to save")
	ErrBadPath         = errors.New("the note path must be under ai/ and use only a-z, 0-9, '.', '_', '-'")
	ErrPathExists      = errors.New("a different note already exists at that path; choose another name")
	ErrWriteRefused    = errors.New("noteroot refused the write")
	ErrWriteFailed     = errors.New("noteroot could not be written; download the note instead")
)

const (
	saveTimeout  = 30 * time.Second
	maxExistRead = 1 << 20
)

// NoteWriter is the part of nrclient.Client that Save needs: a create-only
// write, and a read to tell a retried save from a collision.
type NoteWriter interface {
	Create(ctx context.Context, slug, path string, content []byte) (bool, string, error)
	Raw(ctx context.Context, slug, notePath, ifNoneMatch string, maxBytes int64) (*nrclient.Raw, error)
}

// SaveInput asks to save the answer of a run. Question must be the question
// that was asked; Path is optional (derived when empty); Preview renders the
// note without writing it.
type SaveInput struct {
	RunID    string
	Question string
	Path     string
	Preview  bool
}

// SaveResult is the note: Content is set only for a preview.
type SaveResult struct {
	Path       string
	Confidence string
	Content    string
	Created    bool
}

// saveLock serializes the saves of one run, so a double click does one write.
type saveLock struct {
	mu sync.Mutex
	n  int
}

func (c *Chat) lockRun(id string) func() {
	c.smu.Lock()
	l := c.saving[id]
	if l == nil {
		l = &saveLock{}
		c.saving[id] = l
	}
	l.n++
	c.smu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		c.smu.Lock()
		if l.n--; l.n == 0 {
			delete(c.saving, id)
		}
		c.smu.Unlock()
	}
}

// Save renders the answer of a finished run as a note under ai/ and, unless
// Preview, creates it in noteroot (create-only: it never overwrites). Before
// anything is built the notes the answer was drawn from are checked again with
// noteroot: one that is locked or gone purges the run, and Save then refuses;
// one that changed is dropped from retrieved_from and from the notes the
// confidence counts as known, so the grade can only fall.
func (c *Chat) Save(ctx context.Context, in SaveInput) (SaveResult, error) {
	if c.o.Notes == nil {
		return SaveResult{}, ErrSaveUnavailable
	}
	if !idOK.MatchString(in.RunID) {
		return SaveResult{}, ErrUnknownRun
	}
	question := strings.TrimSpace(in.Question)
	if !validQuestion(question) {
		return SaveResult{}, ErrBadQuestion
	}
	path := in.Path
	if path == "" {
		path = save.Path(c.o.Now().UTC(), question, in.RunID, 1)
	}
	if save.ValidatePath(path) != nil {
		return SaveResult{}, ErrBadPath
	}
	ctx, cancel := context.WithTimeout(ctx, saveTimeout)
	defer cancel()
	defer c.lockRun(in.RunID)()
	log := c.o.Log.With("run_id", in.RunID, "notebook", c.o.Slug)

	run, ok, err := c.o.Store.GetRun(in.RunID)
	if err != nil {
		return SaveResult{}, err
	}
	if !ok {
		return SaveResult{}, ErrUnknownRun
	}
	if (run.Status != "ok" && run.Status != "degraded") || run.Answer == "" {
		return SaveResult{}, ErrNothingToSave
	}
	// Only the length of the question is kept, so that is all that can tie
	// the text the panel sends to the run.
	if n := utf8.RuneCountInString(question); n != run.QuestionLen && utf8.RuneCountInString(in.Question) != run.QuestionLen {
		return SaveResult{}, ErrBadQuestion
	}
	var rows []retrievedRow
	if err := json.Unmarshal([]byte(run.Retrieved), &rows); err != nil {
		return SaveResult{}, fmt.Errorf("chat: run %s has unreadable sources: %w", in.RunID, err)
	}
	probe := make([]store.Chunk, len(rows))
	for i, r := range rows {
		probe[i] = store.Chunk{Path: r.Path, LineStart: r.LineStart, LineEnd: r.LineEnd, ETag: r.ETag}
	}
	valid, err := c.o.Index.Revalidate(ctx, probe)
	if err != nil {
		log.Warn("save refused: the notes could not be confirmed", "err", err)
		return SaveResult{}, err
	}
	// A locked note purges the runs derived from it: read the run again.
	if _, ok, err := c.o.Store.GetRun(in.RunID); err != nil {
		return SaveResult{}, err
	} else if !ok {
		log.Info("save refused: a retrieved note was locked or removed")
		return SaveResult{}, ErrUnknownRun
	}
	known := map[string]bool{}
	sources := make([]save.Source, 0, len(valid))
	for _, ch := range valid {
		known[ch.Path] = true
		sources = append(sources, save.Source{Path: ch.Path, From: ch.LineStart, To: ch.LineEnd, ETag: ch.ETag})
	}
	confidence := save.Confidence(run.Answer, known)
	content, err := save.Build(save.Note{
		Model: c.o.Provider.Model(), GeneratedAt: time.Unix(run.CreatedAt, 0).UTC(), RunID: in.RunID,
		Question: question, Confidence: confidence, Sources: sources, Answer: run.Answer,
	})
	if err != nil {
		return SaveResult{}, fmt.Errorf("chat: render note: %w", err)
	}
	res := SaveResult{Path: path, Confidence: confidence}
	if in.Preview {
		res.Content = string(content)
		return res, nil
	}

	created, _, err := c.o.Notes.Create(ctx, c.o.Slug, path, content)
	if err != nil {
		return SaveResult{}, c.writeFailure(log, path, err)
	}
	res.Created = created
	if !created {
		// 412: the file is there. It is ours if a first attempt landed (a
		// retry, a double click); anything else is a collision.
		raw, err := c.o.Notes.Raw(ctx, c.o.Slug, path, "", maxExistRead)
		if err != nil {
			return SaveResult{}, c.writeFailure(log, path, err)
		}
		if frontmatter.Parse(raw.Body).Meta["run_id"] != in.RunID {
			log.Info("save refused: another note is at the path")
			return SaveResult{}, ErrPathExists
		}
	}
	log.Info("answer saved", "created", res.Created, "confidence", confidence)
	return res, nil
}

// writeFailure maps an error of the write to the typed errors Failure knows.
// A lock keeps its own mapping; the cause is logged, never shown.
func (c *Chat) writeFailure(log *slog.Logger, path string, err error) error {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), nrclient.IsLock(err):
		return err
	case errors.Is(err, nrclient.ErrForbidden), errors.Is(err, nrclient.ErrTokenRejected),
		errors.Is(err, nrclient.ErrEncryptedRefused), errors.Is(err, nrclient.ErrRequest):
		log.Warn("save refused by noteroot", "err", err)
		return fmt.Errorf("%w: %w", ErrWriteRefused, err)
	}
	log.Warn("save failed", "err", err)
	return fmt.Errorf("%w: %w", ErrWriteFailed, err)
}
