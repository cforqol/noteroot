package objstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// MarkerFormat is the store format version this build writes and the
// newest it reads.
const MarkerFormat = 1

// maxMarker bounds how much of the marker object is read: it is a few
// hundred bytes, anything larger is not a marker.
const maxMarker = 4 << 10

// Refusals of the start check. None of them is fixed automatically: a
// store that is not the one this server expects is never served from and
// never written to until the owner chooses (ADR 0007).
var (
	// ErrStoreMismatch: the marker belongs to another store than the one
	// this server remembers, or the server remembers none.
	ErrStoreMismatch = errors.New("objstore: store does not match this server")
	// ErrMarkerMissing: this server remembers a store, but the marker is gone.
	ErrMarkerMissing = errors.New("objstore: store marker is missing")
	// ErrMarkerCorrupt: the marker exists but cannot be understood.
	ErrMarkerCorrupt = errors.New("objstore: store marker is unreadable")
	// ErrMarkerUnsupported: the marker was written by a newer format.
	ErrMarkerUnsupported = errors.New("objstore: store format is newer than this server")
)

var storeIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Marker is the object at MarkerKey. It is written once. It holds no
// credentials and no key material.
type Marker struct {
	StoreID       string    `json:"store_id"`
	FormatVersion int       `json:"format_version"`
	CreatedAt     time.Time `json:"created_at"`
}

func (m Marker) validate() error {
	if !storeIDRe.MatchString(m.StoreID) || m.FormatVersion < 1 {
		return ErrMarkerCorrupt
	}
	if m.FormatVersion > MarkerFormat {
		return ErrMarkerUnsupported
	}
	return nil
}

// Identity remembers, outside the object store, which store this server
// expects.
type Identity interface {
	// Load returns the remembered store id, "" when none was ever saved.
	Load() (string, error)
	Save(id string) error
}

// FileIdentity keeps the expected store id in one file (mode 0600).
func FileIdentity(path string) Identity { return fileIdentity(path) }

type fileIdentity string

func (f fileIdentity) Load() (string, error) {
	b, err := os.ReadFile(string(f))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("objstore: read store id: %w", err)
	}
	id := strings.TrimSpace(string(b))
	if !storeIDRe.MatchString(id) {
		return "", errors.New("objstore: local store id file is corrupt")
	}
	return id, nil
}

func (f fileIdentity) Save(id string) error {
	if !storeIDRe.MatchString(id) {
		return errors.New("objstore: invalid store id")
	}
	dir := filepath.Dir(string(f))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("objstore: save store id: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".store-id-*")
	if err != nil {
		return fmt.Errorf("objstore: save store id: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err = tmp.WriteString(id + "\n"); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), string(f))
	}
	if err != nil {
		return fmt.Errorf("objstore: save store id: %w", err)
	}
	return nil
}

// ResolveOptions tunes Resolve.
type ResolveOptions struct {
	// Conditional is true when Probe confirmed conditional writes. Without
	// it the marker is created with HEAD, PUT and a read-back, which relies
	// on the single-instance rule (#233).
	Conditional bool
	// ReadOnly never writes: where Resolve would create the marker of a new
	// store it answers ErrMarkerMissing instead (a restore drill only reads).
	ReadOnly bool
	// Now and Rand are for tests; nil means the clock and crypto/rand.
	Now  func() time.Time
	Rand io.Reader
}

// ReadMarker reads and checks the marker. ErrMarkerMissing when absent.
func ReadMarker(ctx context.Context, st Store) (Marker, error) {
	rc, err := st.Get(ctx, MarkerKey)
	if errors.Is(err, ErrNotFound) {
		return Marker{}, ErrMarkerMissing
	}
	if err != nil {
		return Marker{}, Typed(err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(io.LimitReader(rc, maxMarker+1))
	if err != nil {
		return Marker{}, Typed(err)
	}
	var m Marker
	if len(b) > maxMarker || json.Unmarshal(b, &m) != nil {
		return Marker{}, ErrMarkerCorrupt
	}
	if err := m.validate(); err != nil {
		return Marker{}, err
	}
	return m, nil
}

// Resolve is the start check of a durable store. It returns the store's
// marker when the store is the one this server expects.
//
//   - No marker and no remembered id: a new store. The marker is created
//     once (a refused conditional write means someone else won: their marker
//     is used) and the id is remembered.
//   - Marker and remembered id agree: nothing is written.
//   - Anything else is refused with a typed error and nothing is written,
//     read from other keys, or repaired: choosing between migrate, start
//     fresh and attach is the owner's (ADR 0007).
//
// The marker is created before the id is remembered. A crash in between
// leaves a marker and no remembered id, which is refused as a mismatch.
func Resolve(ctx context.Context, st Store, local Identity, opt ResolveOptions) (Marker, error) {
	have, err := local.Load()
	if err != nil {
		return Marker{}, err
	}
	if have != "" && !storeIDRe.MatchString(have) {
		return Marker{}, errors.New("objstore: local store id is invalid")
	}
	m, err := ReadMarker(ctx, st)
	switch {
	case errors.Is(err, ErrMarkerMissing) && have == "" && opt.ReadOnly:
		return Marker{}, refuse(ctx, err)
	case errors.Is(err, ErrMarkerMissing) && have == "":
		if m, err = createMarker(ctx, st, opt); err != nil {
			return Marker{}, refuse(ctx, err)
		}
		if err := local.Save(m.StoreID); err != nil {
			return Marker{}, err
		}
		return m, nil
	case err != nil:
		return Marker{}, refuse(ctx, err)
	case have != m.StoreID:
		return Marker{}, refuse(ctx, ErrStoreMismatch)
	}
	slog.DebugContext(ctx, "objstore store marker matches")
	return m, nil
}

// refuse logs a refusal by reason only: never the marker's content, its
// store id, nor anything the backend said.
func refuse(ctx context.Context, err error) error {
	for _, e := range []error{ErrStoreMismatch, ErrMarkerMissing, ErrMarkerCorrupt, ErrMarkerUnsupported} {
		if errors.Is(err, e) {
			slog.WarnContext(ctx, "objstore store refused", "reason", e.Error())
			return err
		}
	}
	slog.WarnContext(ctx, "objstore store check failed", "reason", reason(err))
	return err
}

func createMarker(ctx context.Context, st Store, opt ResolveOptions) (Marker, error) {
	now, rnd := opt.Now, opt.Rand
	if now == nil {
		now = time.Now
	}
	if rnd == nil {
		rnd = rand.Reader
	}
	var raw [16]byte
	if _, err := io.ReadFull(rnd, raw[:]); err != nil {
		return Marker{}, fmt.Errorf("objstore: store id: %w", err)
	}
	mine := Marker{StoreID: hex.EncodeToString(raw[:]), FormatVersion: MarkerFormat, CreatedAt: now().UTC()}
	body, err := json.Marshal(mine)
	if err != nil {
		return Marker{}, err
	}
	size := int64(len(body))

	err = ErrUnsupported
	if cp, ok := st.(ConditionalPutter); ok && opt.Conditional {
		err = cp.PutIfAbsent(ctx, MarkerKey, bytes.NewReader(body), size)
	}
	if errors.Is(err, ErrUnsupported) {
		// No conditional writes: HEAD first so an existing marker is never
		// overwritten, then a plain put, then the read-back below.
		if _, herr := st.Head(ctx, MarkerKey); herr == nil {
			return ReadMarker(ctx, st)
		} else if !errors.Is(herr, ErrNotFound) {
			return Marker{}, Typed(herr)
		}
		err = st.Put(ctx, MarkerKey, bytes.NewReader(body), size)
	}
	switch {
	case errors.Is(err, ErrExists):
		return ReadMarker(ctx, st) // lost the race: use the winner's
	case err != nil:
		return Marker{}, Typed(err)
	}
	// Read back what is stored: with a plain put another writer may have
	// replaced ours, and then theirs is the store's identity.
	got, err := ReadMarker(ctx, st)
	if err != nil {
		return Marker{}, err
	}
	slog.InfoContext(ctx, "objstore store marker created", "format_version", got.FormatVersion)
	return got, nil
}
