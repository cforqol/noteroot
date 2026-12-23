// Package storecfg keeps the owner's choice when the object store location
// changes (#252, ADR 0007). The location is only ever switched at server
// start: the choice is written as a pending change, and Apply (called by
// config.Load) turns it into the active location and the expected store id.
// Credentials never appear here; they stay in the environment.
package storecfg

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"noteroot/internal/frontmatter"
)

const (
	// LocationFile overrides the S3 endpoint, bucket and region of the
	// environment once the owner changed the location.
	LocationFile = "s3-location.json"
	// PendingFile is a confirmed change that takes effect at the next start.
	PendingFile = "s3-pending.json"
	// StoreIDFile remembers which store this server expects.
	StoreIDFile = "s3-store-id"

	// MigrationFile records a migration to a new location (#253): its plan,
	// progress and state. It outlives restarts so a killed migration resumes.
	MigrationFile = "s3-migration.json"

	ChoiceStartFresh = "start_fresh"
	ChoiceAttach     = "attach"
	ChoiceMigrate    = "migrate"
	// ChoiceToLocal brings the notes back from the object store to this
	// server's disks (#359); the store stays the backup target.
	ChoiceToLocal = "to_local"

	// ModeFile records where the notes live (#358-#360): the global mode, the
	// per-notebook overrides and the owner's answer to the offer to move.
	ModeFile = "storage-mode.json"

	ModeExternal = "external"
	ModeLocal    = "local"

	// KindToExternal and KindToLocal tell a migration's direction; the empty
	// kind is the original move of one store to a new location (#253).
	KindToExternal = "to_external"
	KindToLocal    = "to_local"

	MigrationRunning  = "running"
	MigrationFailed   = "failed"
	MigrationComplete = "complete"
)

var storeIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Location is where the object store lives. No secret belongs here.
type Location struct {
	Endpoint  string `json:"endpoint"`
	Bucket    string `json:"bucket"`
	Region    string `json:"region"`
	PathStyle bool   `json:"pathStyle"`
}

// Validate rejects a location that could not be dialled or that carries
// credentials in its URL.
func (l Location) Validate() error {
	u, err := url.Parse(l.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return errors.New("storecfg: endpoint must be an http(s) URL without credentials")
	}
	if l.Bucket == "" || l.Region == "" {
		return errors.New("storecfg: bucket and region are required")
	}
	return nil
}

// Pending is a confirmed change waiting for the next start.
type Pending struct {
	Location Location `json:"location"`
	StoreID  string   `json:"storeId"`
	Choice   string   `json:"choice"`
	// Notes is the mode Apply records ("", external or local); older files
	// carry none and leave the mode as it is.
	Notes string `json:"notes,omitempty"`
	// Books is the per-notebook form (#360): notebook id to mode, merged into
	// the mode file by Apply and leaving the global mode as it is.
	Books map[string]string `json:"books,omitempty"`
	At    time.Time         `json:"at"`
}

// Mode is storage-mode.json. The file beats the environment, like the
// location file does. Books maps notebook ids (not slugs: a rename keeps the
// id) to their own mode.
type Mode struct {
	Mode         string            `json:"mode"`
	Books        map[string]string `json:"books,omitempty"`
	DeclinedAt   time.Time         `json:"declinedAt,omitzero"`
	CleanupOffer *CleanupOffer     `json:"cleanupOffer,omitempty"`
}

// CleanupOffer is the pending offer to remove local attachment copies once
// the notes live in the object store.
type CleanupOffer struct {
	At time.Time `json:"at"`
}

func validMode(m string) bool { return m == ModeExternal || m == ModeLocal }

func hasMode(books map[string]string, mode string) bool {
	for _, v := range books {
		if v == mode {
			return true
		}
	}
	return false
}

// anyExternal reports whether some notes live in the object store by this
// file: the global mode or a notebook of its own.
func (m Mode) anyExternal() bool {
	return m.Mode == ModeExternal || hasMode(m.Books, ModeExternal)
}

func (m Mode) validate() error {
	if m.Mode != "" && !validMode(m.Mode) {
		return errors.New("storecfg: invalid storage mode")
	}
	return validBooks(m.Books)
}

// validBooks checks the notebook ids (the manifest's own format, which also
// bounds their length) and the modes of a per-notebook table.
func validBooks(books map[string]string) error {
	for id, v := range books {
		if !frontmatter.ValidID(id) {
			return errors.New("storecfg: invalid notebook id in the per-notebook storage modes")
		}
		if !validMode(v) {
			return errors.New("storecfg: invalid per-notebook storage mode")
		}
	}
	return nil
}

// PruneBooks drops the per-notebook modes of notebooks keep does not know
// (deleted ones) and returns how many went; the file is left alone when none
// does. The offer to clean up local copies ends with the last notebook in the
// store.
func PruneBooks(dir string, keep func(id string) bool) (int, error) {
	m, ok, err := ReadMode(dir)
	if err != nil || !ok {
		return 0, err
	}
	n := 0
	for id := range m.Books {
		if !keep(id) {
			delete(m.Books, id)
			n++
		}
	}
	if n == 0 {
		return 0, nil
	}
	if len(m.Books) == 0 {
		m.Books = nil
	}
	if !m.anyExternal() {
		m.CleanupOffer = nil
	}
	return n, WriteMode(dir, m)
}

// WriteMode saves the mode file atomically.
func WriteMode(dir string, m Mode) error {
	if err := m.validate(); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, ModeFile), m)
}

// ReadMode returns the recorded mode, if any. A broken file is an error: the
// notes must not silently go to a place nobody chose.
func ReadMode(dir string) (Mode, bool, error) {
	var m Mode
	ok, err := readJSON(filepath.Join(dir, ModeFile), &m)
	if err != nil || !ok {
		return Mode{}, false, err
	}
	if err := m.validate(); err != nil {
		return Mode{}, false, err
	}
	return m, true, nil
}

func (p Pending) validate() error {
	if err := p.Location.Validate(); err != nil {
		return err
	}
	if !storeIDRe.MatchString(p.StoreID) {
		return errors.New("storecfg: invalid store id")
	}
	switch p.Choice {
	case ChoiceStartFresh, ChoiceAttach, ChoiceMigrate, ChoiceToLocal:
	default:
		return errors.New("storecfg: invalid choice")
	}
	if p.Notes != "" && !validMode(p.Notes) {
		return errors.New("storecfg: invalid notes mode")
	}
	return validBooks(p.Books)
}

func writeJSON(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".storecfg-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err = tmp.Write(b); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o600)
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	return err
}

func readJSON(path string, v any) (bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return false, fmt.Errorf("storecfg: %s is unreadable", filepath.Base(path))
	}
	return true, nil
}

// WritePending records a confirmed change for the next start.
func WritePending(dir string, p Pending) error {
	if p.At.IsZero() {
		p.At = time.Now().UTC()
	}
	if err := p.validate(); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, PendingFile), p)
}

// ReadPending returns the waiting change, if any.
func ReadPending(dir string) (Pending, bool, error) {
	var p Pending
	ok, err := readJSON(filepath.Join(dir, PendingFile), &p)
	if err != nil || !ok {
		return Pending{}, false, err
	}
	if err := p.validate(); err != nil {
		return Pending{}, false, err
	}
	return p, true, nil
}

// ClearPending cancels a waiting change.
func ClearPending(dir string) error {
	err := os.Remove(filepath.Join(dir, PendingFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// ReadLocation returns the active location chosen by the owner, if any.
func ReadLocation(dir string) (Location, bool, error) {
	var l Location
	ok, err := readJSON(filepath.Join(dir, LocationFile), &l)
	if err != nil || !ok {
		return Location{}, false, err
	}
	if err := l.Validate(); err != nil {
		return Location{}, false, err
	}
	return l, true, nil
}

// Apply makes a pending change active: the location file first, then the
// expected store id, then the notes mode, then the pending file goes. A failure leaves the
// pending file, so the next start repeats the (idempotent) steps.
func Apply(dir string, saveID func(string) error) (bool, error) {
	p, ok, err := ReadPending(dir)
	if err != nil || !ok {
		return false, err
	}
	if err := writeJSON(filepath.Join(dir, LocationFile), p.Location); err != nil {
		return false, err
	}
	if err := saveID(p.StoreID); err != nil {
		return false, err
	}
	if p.Notes != "" || len(p.Books) > 0 {
		m, _, err := ReadMode(dir)
		if err != nil {
			return false, err
		}
		if p.Notes != "" {
			m.Mode = p.Notes
		}
		if len(p.Books) > 0 && m.Books == nil {
			m.Books = map[string]string{}
		}
		for id, v := range p.Books {
			m.Books[id] = v
		}
		switch {
		case m.anyExternal() && m.CleanupOffer == nil && (p.Notes == ModeExternal || hasMode(p.Books, ModeExternal)):
			// the notes now live in the object store: offer to free the
			// local attachment copies (a crash-repeated Apply keeps the first)
			m.CleanupOffer = &CleanupOffer{At: time.Now().UTC()}
		case !m.anyExternal():
			m.CleanupOffer = nil
		}
		if err := WriteMode(dir, m); err != nil {
			return false, err
		}
	}
	if p.Choice == ChoiceMigrate || p.Choice == ChoiceToLocal {
		// the migration is over once its result is the active location
		if err := ClearMigration(dir); err != nil {
			return false, err
		}
	}
	return true, ClearPending(dir)
}

// Migration is the persisted state of a migration to a new location. The
// destination holds the objects under DstID; the source is never changed.
// Units are worked one at a time in order: Unit is the one in progress and
// Cursor the last source key of it that was verified, so a restart carries on
// after it without copying a verified object again.
type Migration struct {
	// Kind is KindToExternal, KindToLocal or empty (the move of #253); Books
	// limits it to those notebook slugs, empty meaning every notebook.
	Kind          string    `json:"kind,omitempty"`
	Books         []string  `json:"books,omitempty"`
	Dest          Location  `json:"dest"`
	SrcID         string    `json:"srcId"`
	DstID         string    `json:"dstId"`
	Units         []string  `json:"units"`
	Unit          int       `json:"unit"`
	Cursor        string    `json:"cursor"`
	Verified      int64     `json:"verified"`
	VerifiedBytes int64     `json:"verifiedBytes"`
	TotalObjects  int64     `json:"totalObjects"`
	TotalBytes    int64     `json:"totalBytes"`
	State         string    `json:"state"`
	Reason        string    `json:"reason,omitempty"`
	StartedAt     time.Time `json:"startedAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
}

func (m Migration) validate() error {
	if err := m.Dest.Validate(); err != nil {
		return err
	}
	if !storeIDRe.MatchString(m.SrcID) || !storeIDRe.MatchString(m.DstID) || m.SrcID == m.DstID {
		return errors.New("storecfg: invalid store id in migration")
	}
	switch m.Kind {
	case "", KindToExternal, KindToLocal:
	default:
		return errors.New("storecfg: invalid migration kind")
	}
	for _, b := range m.Books {
		if b == "" {
			return errors.New("storecfg: invalid notebook in migration")
		}
	}
	if m.Unit < 0 || m.Unit > len(m.Units) {
		return errors.New("storecfg: invalid migration progress")
	}
	switch m.State {
	case MigrationRunning, MigrationFailed, MigrationComplete:
	default:
		return errors.New("storecfg: invalid migration state")
	}
	return nil
}

// WriteMigration saves the migration atomically (the file is the record
// resume relies on).
func WriteMigration(dir string, m Migration) error {
	m.UpdatedAt = time.Now().UTC()
	if err := m.validate(); err != nil {
		return err
	}
	return writeJSON(filepath.Join(dir, MigrationFile), m)
}

// ReadMigration returns the recorded migration, if any.
func ReadMigration(dir string) (Migration, bool, error) {
	var m Migration
	ok, err := readJSON(filepath.Join(dir, MigrationFile), &m)
	if err != nil || !ok {
		return Migration{}, false, err
	}
	if err := m.validate(); err != nil {
		return Migration{}, false, err
	}
	return m, true, nil
}

// ClearMigration forgets the migration (cancelled, or applied).
func ClearMigration(dir string) error {
	err := os.Remove(filepath.Join(dir, MigrationFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
