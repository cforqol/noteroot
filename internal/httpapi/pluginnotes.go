package httpapi

import (
	"context"
	"errors"

	"noteroot/internal/frontmatter"
	"noteroot/internal/git"
	"noteroot/internal/notebooks"
	"noteroot/internal/plugins"
	"noteroot/internal/vault"
)

// errPluginLocked is what a plugin write into a content lock answers.
var errPluginLocked = errors.New("path is behind a content lock")

// pluginNoteStore is the note capability exposed to plugins. Writes
// run the same bookkeeping as putNote — identity minting, search
// index, git autocommit, audit+bus — with the plugin's own
// attribution, so a plugin write is indistinguishable from an HTTP
// write except for who the audit says did it. No preconditions: a
// plugin write is last-wins among extensions, never between humans
// (humans hold the If-Match path).
//
// A plugin runs without a session: it cannot enter a password, and what a
// person who triggers it has unlocked is not the plugin's to use. So it sees only
// the notes no content lock covers, whoever is logged in: a covered path reads as
// missing and a write to one is refused (SEC-17).
type pluginNoteStore struct {
	s    *Server
	slug string
}

// covered reports whether a content lock, open or not, covers rel. The path is
// looked up the way the vault resolves it. A lock list that cannot be read is an
// error: the caller refuses.
func (a *pluginNoteStore) covered(nb *notebooks.Notebook, rel string) (bool, error) {
	c, err := canonPath(rel)
	if err != nil {
		return false, err
	}
	paths, err := a.s.pluginLockPaths(nb)
	if err != nil {
		return false, err
	}
	return coveredByAny(paths, c), nil
}

func (a *pluginNoteStore) Read(ctx context.Context, rel string) (string, error) {
	nb, ok := a.s.reg.Get(a.slug)
	if !ok {
		return "", plugins.ErrNotFound
	}
	v, ok := a.s.vaultFor(ctx, a.slug)
	if !ok {
		return "", plugins.ErrNotFound
	}
	if covered, err := a.covered(nb, rel); err != nil {
		return "", err
	} else if covered {
		return "", plugins.ErrNotFound // no hint that a locked note exists
	}
	data, err := v.Read(rel)
	if err != nil {
		if errors.Is(err, vault.ErrNotFound) {
			return "", plugins.ErrNotFound
		}
		return "", err
	}
	return string(data), nil
}

func (a *pluginNoteStore) Write(ctx context.Context, wr plugins.WriteRequest) error {
	nb, ok := a.s.reg.Get(a.slug)
	if !ok {
		return errors.New("unknown notebook")
	}
	if covered, err := a.covered(nb, wr.Path); err != nil {
		return err
	} else if covered {
		return errPluginLocked
	}
	v, err := a.s.vaultForWrite(ctx, nb)
	if err != nil {
		return err
	}
	body := []byte(wr.Content)

	fm := frontmatter.Parse(body)
	id := fm.ID
	if !frontmatter.ValidID(id) {
		id = frontmatter.NewID()
		body = frontmatter.WithID(body, id)
	}

	res, err := v.Write(wr.Path, body, vault.WriteOpts{Actor: wr.Actor})
	if err != nil {
		return err
	}
	a.s.upsertIdentity(ctx, nb, wr.Path, id)
	a.s.reindex(ctx, nb, v)
	a.s.markGitDirty(nb, git.Op{Action: "write", Path: wr.Path, Actor: wr.Actor})
	a.s.emitAs(ctx, wr.Actor, wr.Origin, wr.Depth, nb, "note.write", wr.Path,
		map[string]any{"id": id, "sha": res.Sha, "created": res.Created})
	return nil
}
