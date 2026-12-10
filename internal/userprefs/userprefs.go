// Package userprefs persists per-user interface choices on the server, so
// they follow the user to any device or browser (#277). Today that is the
// list of sidebar sections the user hid.
//
// The store keeps a deny list of section ids, not the registry: a section
// added to the web registry later is shown by default, and an id the web
// no longer knows is simply ignored there. The trash section is pinned: it
// can never be stored as hidden.
//
// Like folderprefs this is a plain JSON file rather than a state.db table:
// there is nothing to rebuild it from.
package userprefs

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"
)

// TrashSection is the sidebar section id that is always visible.
const TrashSection = "trash"

// MaxHidden bounds how many section ids one user can store.
const MaxHidden = 32

var (
	// ErrTrashPinned is returned when a write tries to hide the trash.
	ErrTrashPinned = errors.New("the trash section is always visible and cannot be hidden")
	// ErrBadSection is returned for a malformed id or too many ids.
	ErrBadSection = errors.New("invalid sidebar section id")
)

var sectionIDRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

type userPrefs struct {
	HiddenSections []string `json:"hiddenSections"`
}

// Store reads and writes the preference file at one path.
type Store struct {
	path string
	log  *slog.Logger
}

// Read-modify-write cycles on one file are serialized by path, so any number
// of Store values on the same path (one per request, say) cannot lose each
// other's writes.
var (
	locksMu sync.Mutex
	locks   = map[string]*sync.Mutex{}
)

func lockPath(path string) (unlock func()) {
	locksMu.Lock()
	mu, ok := locks[path]
	if !ok {
		mu = &sync.Mutex{}
		locks[path] = mu
	}
	locksMu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// New returns a store backed by the JSON file at path (created on first
// write). log may be nil.
func New(path string, log *slog.Logger) *Store {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Store{path: path, log: log}
}

// load returns every user's preferences. A missing file is empty. A file
// that does not parse is also empty, with damaged set so a save can keep
// the bad file aside instead of overwriting it; any other read error is
// returned so a save never overwrites data that could not be read.
func (s *Store) load() (all map[string]userPrefs, damaged bool, err error) {
	raw, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return map[string]userPrefs{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var out map[string]userPrefs
	if json.Unmarshal(raw, &out) != nil || out == nil {
		return map[string]userPrefs{}, true, nil
	}
	return out, false, nil
}

// HiddenSections returns the section ids the user hid, sorted. The trash is
// never among them, even if the file was edited by hand.
func (s *Store) HiddenSections(user string) ([]string, error) {
	defer lockPath(s.path)()
	all, _, err := s.load()
	if err != nil {
		return nil, err
	}
	return clean(all[user].HiddenSections), nil
}

// SetHiddenSections replaces the user's hidden list and returns what was
// stored (deduplicated and sorted). It refuses the trash and malformed ids
// without changing anything.
func (s *Store) SetHiddenSections(user string, ids []string) ([]string, error) {
	if len(ids) > MaxHidden {
		return nil, ErrBadSection
	}
	for _, id := range ids {
		if id == TrashSection {
			return nil, ErrTrashPinned
		}
		if !sectionIDRe.MatchString(id) {
			return nil, ErrBadSection
		}
	}
	stored := clean(ids)

	defer lockPath(s.path)()
	all, damaged, err := s.load()
	if err != nil {
		return nil, err
	}
	if damaged {
		// Keep the unreadable file for the owner; the save below would
		// otherwise replace it, and every user's choices with it.
		aside := s.path + ".damaged-" + strconv.FormatInt(time.Now().UnixNano(), 10)
		if err := os.Rename(s.path, aside); err != nil {
			return nil, err
		}
		s.log.Warn("user preferences file was unreadable and was set aside", "kept_as", filepath.Base(aside))
	}
	all[user] = userPrefs{HiddenSections: stored}
	if err := s.save(all); err != nil {
		return nil, err
	}
	return stored, nil
}

// clean drops duplicates and the trash and sorts, always returning a
// non-nil slice.
func clean(ids []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, id := range ids {
		if id == TrashSection || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// save writes atomically: a temp file in the same directory, fsynced, then
// renamed over the target.
func (s *Store) save(all map[string]userPrefs) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, _ := json.Marshal(all) // strings and slices only: cannot fail
	f, err := os.CreateTemp(dir, ".user-prefs-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
