// Package collections persists a notebook's saved searches: a named
// query the sidebar lists and evaluates with the ordinary search (#40).
//
// A collection holds no note membership, only its query, so it can never
// disagree with the notes. The list lives in its own versioned JSON file
// rather than a state.db table: it has no vault-derived source, and
// state.db's rebuild path (docs/adr/0002-state-db-is-rebuildable.md)
// discards anything that cannot be reconstructed. The file travels with
// the notebook directory, so backups and git-synced copies carry it.
package collections

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"noteroot/internal/crypt"
)

// Limits keep one notebook's file small and its sidebar usable.
const (
	MaxNameRunes   = 80
	MaxQueryRunes  = 500
	MaxCollections = 200

	fileVersion = 1
)

var (
	// ErrInvalid is a name or query that is empty, too long, or holds
	// control characters, or an update that changes nothing.
	ErrInvalid = errors.New("invalid collection")
	// ErrNameTaken is a name another collection of the notebook uses.
	ErrNameTaken = errors.New("collection name already in use")
	// ErrNotFound is an id the notebook has no collection for.
	ErrNotFound = errors.New("no such collection")
	// ErrTooMany is the per-notebook count limit.
	ErrTooMany = errors.New("too many collections")
	// ErrVersion is a file written by a newer release; saving over it
	// would drop fields this one does not know.
	ErrVersion = errors.New("collections file is from a newer version")
)

// Collection is one saved search.
type Collection struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Query string `json:"query"`
}

type file struct {
	Version     int          `json:"version"`
	Collections []Collection `json:"collections"`
}

// fileLocks serializes load-modify-save cycles per file path, like
// folderprefs: two concurrent writers must not drop each other's change.
var (
	fileLocksMu sync.Mutex
	fileLocks   = map[string]*sync.Mutex{}
)

func lockFile(path string) (unlock func()) {
	fileLocksMu.Lock()
	mu, ok := fileLocks[path]
	if !ok {
		mu = &sync.Mutex{}
		fileLocks[path] = mu
	}
	fileLocksMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// load reads the file. A missing file is empty. A corrupt, newer or
// sealed-without-key file is an error, never an empty list: the next save
// would replace the user's collections with nothing. root is the vault
// root the keyring knows the notebook by; empty means a plain notebook.
func load(path, root string) ([]Collection, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if crypt.IsEncrypted(raw) {
		k, err := crypt.Keys.Lookup(root).Require()
		if err != nil {
			return nil, err
		}
		defer k.Zero()
		if raw, err = crypt.Open(k, raw); err != nil {
			return nil, err
		}
	}
	var f file
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("collections file unreadable: %w", err)
	}
	if f.Version > fileVersion {
		return nil, ErrVersion
	}
	return f.Collections, nil
}

// save writes atomically: a temp file in the same directory, fsynced,
// then renamed over the target. An encrypted notebook's file is sealed.
func save(path, root string, list []Collection) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if list == nil {
		list = []Collection{}
	}
	raw, err := json.Marshal(file{Version: fileVersion, Collections: list})
	if err != nil {
		return err
	}
	if st := crypt.Keys.Lookup(root); st.Enabled {
		k, err := st.Require()
		if err != nil {
			return err
		}
		defer k.Zero()
		if raw, err = crypt.SealMeta(k, raw, crypt.Meta{MTime: time.Now()}); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(dir, ".collections-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// clean trims and validates a name or query.
func clean(s string, maxRunes int) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" || utf8.RuneCountInString(s) > maxRunes || !utf8.ValidString(s) {
		return "", ErrInvalid
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", ErrInvalid
		}
	}
	return s, nil
}

func nameTaken(list []Collection, name, exceptID string) bool {
	for _, c := range list {
		if c.ID != exceptID && strings.EqualFold(c.Name, name) {
			return true
		}
	}
	return false
}

func newID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// List returns the notebook's collections in creation order.
func List(path, root string) ([]Collection, error) {
	unlock := lockFile(path)
	defer unlock()
	list, err := load(path, root)
	if list == nil {
		list = []Collection{}
	}
	return list, err
}

// Get returns one collection by id.
func Get(path, root, id string) (Collection, error) {
	list, err := List(path, root)
	if err != nil {
		return Collection{}, err
	}
	for _, c := range list {
		if c.ID == id {
			return c, nil
		}
	}
	return Collection{}, ErrNotFound
}

// Create adds a collection with a new id.
func Create(path, root, name, query string) (Collection, error) {
	name, err := clean(name, MaxNameRunes)
	if err != nil {
		return Collection{}, err
	}
	query, err = clean(query, MaxQueryRunes)
	if err != nil {
		return Collection{}, err
	}
	unlock := lockFile(path)
	defer unlock()
	list, err := load(path, root)
	if err != nil {
		return Collection{}, err
	}
	if len(list) >= MaxCollections {
		return Collection{}, ErrTooMany
	}
	if nameTaken(list, name, "") {
		return Collection{}, ErrNameTaken
	}
	id, err := newID()
	if err != nil {
		return Collection{}, err
	}
	c := Collection{ID: id, Name: name, Query: query}
	if err := save(path, root, append(list, c)); err != nil {
		return Collection{}, err
	}
	return c, nil
}

// Update renames a collection and/or replaces its query; a nil pointer
// leaves that field as it is. Changing nothing is ErrInvalid.
func Update(path, root, id string, name, query *string) (Collection, error) {
	if name == nil && query == nil {
		return Collection{}, ErrInvalid
	}
	var newName, newQuery string
	var err error
	if name != nil {
		if newName, err = clean(*name, MaxNameRunes); err != nil {
			return Collection{}, err
		}
	}
	if query != nil {
		if newQuery, err = clean(*query, MaxQueryRunes); err != nil {
			return Collection{}, err
		}
	}
	unlock := lockFile(path)
	defer unlock()
	list, err := load(path, root)
	if err != nil {
		return Collection{}, err
	}
	for i := range list {
		if list[i].ID != id {
			continue
		}
		if name != nil {
			if nameTaken(list, newName, id) {
				return Collection{}, ErrNameTaken
			}
			list[i].Name = newName
		}
		if query != nil {
			list[i].Query = newQuery
		}
		if err := save(path, root, list); err != nil {
			return Collection{}, err
		}
		return list[i], nil
	}
	return Collection{}, ErrNotFound
}

// Delete removes a collection. The notes it matched are untouched.
func Delete(path, root, id string) error {
	unlock := lockFile(path)
	defer unlock()
	list, err := load(path, root)
	if err != nil {
		return err
	}
	for i := range list {
		if list[i].ID == id {
			return save(path, root, append(list[:i:i], list[i+1:]...))
		}
	}
	return ErrNotFound
}
