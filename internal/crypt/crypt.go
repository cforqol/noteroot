// Package crypt implements encryption at rest for notebook files.
//
// It is distinct from internal/lock, which is only a UI gate. Here the
// bytes written to disk are ciphertext.
//
// File format (version 2 is written, version 1 stays readable; see
// format2.go for the header, padding and trailer):
//
//	magic "NRENC\0" | version (1) | nonce prefix (16) | chunk*
//
// The body is split into chunks of ChunkSize plaintext bytes, each sealed
// with XChaCha20-Poly1305. The 24-byte nonce is the file's random prefix
// followed by a 64-bit big-endian chunk counter. The additional data is
// the header plus a final-chunk flag, so chunks cannot be reordered,
// dropped from the end, or moved between files undetected.
//
// Keys come from a per-notebook password via argon2id (see Params). This
// package never logs and never retains a password.
package crypt

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	// ChunkSize is the plaintext size of every chunk but the last.
	ChunkSize = 64 * 1024

	version    = 2
	prefixLen  = 16
	tagLen     = chacha20poly1305.Overhead
	headerLen  = 6 + 1 + prefixLen // magic + version + nonce prefix
	keyLen     = 32
	saltLen    = 16
	checkLabel = "noteroot-keycheck-v1"

	// MinPasswordLen is the shortest encryption password accepted.
	MinPasswordLen = 8
)

// magic ends in a NUL so ordinary text files can never be mistaken for it.
var magic = []byte("NRENC\x00")

var (
	// ErrNotEncrypted means the data does not start with the format header.
	ErrNotEncrypted = errors.New("crypt: not an encrypted file")
	// ErrVersion means the header carries an unsupported format version.
	ErrVersion = errors.New("crypt: unsupported format version")
	// ErrDecrypt means authentication failed: wrong key, corruption,
	// truncation or tampering. Callers must not distinguish further.
	ErrDecrypt = errors.New("crypt: decryption failed")
	// ErrWrongPassword means the password did not match the key check.
	ErrWrongPassword = errors.New("crypt: wrong password")
	// ErrBadParams means the KDF parameters are missing or out of bounds.
	ErrBadParams = errors.New("crypt: invalid key derivation parameters")
	// ErrPasswordTooShort means the password is below MinPasswordLen.
	ErrPasswordTooShort = errors.New("crypt: password too short")
)

// Key is a 256-bit file encryption key.
type Key [keyLen]byte

// Zero wipes the key from memory.
func (k *Key) Zero() {
	for i := range k {
		k[i] = 0
	}
}

// IsEncrypted reports whether b begins with an encrypted-file header.
func IsEncrypted(b []byte) bool {
	return len(b) >= len(magic) && bytes.Equal(b[:len(magic)], magic)
}

// PlaintextSize returns the plaintext length of a version 1 encrypted file
// of the given on-disk size, without reading it. Version 2 files are padded;
// use Inspect for those.
func PlaintextSize(ctSize int64) (int64, error) {
	body := ctSize - int64(headerLen)
	if body < tagLen {
		return 0, ErrNotEncrypted
	}
	full := body / (ChunkSize + tagLen)
	rem := body % (ChunkSize + tagLen)
	if rem == 0 {
		return full * ChunkSize, nil
	}
	if rem < tagLen {
		return 0, ErrDecrypt
	}
	return full*ChunkSize + rem - tagLen, nil
}

func newAEAD(k Key) (cipherAEAD, error) {
	return chacha20poly1305.NewX(k[:])
}

type cipherAEAD interface {
	Seal(dst, nonce, plaintext, additionalData []byte) []byte
	Open(dst, nonce, ciphertext, additionalData []byte) ([]byte, error)
}

func chunkNonce(prefix []byte, counter uint64) []byte {
	n := make([]byte, chacha20poly1305.NonceSizeX)
	copy(n, prefix)
	binary.BigEndian.PutUint64(n[prefixLen:], counter)
	return n
}

func chunkAAD(header []byte, final bool) []byte {
	aad := make([]byte, 0, len(header)+1)
	aad = append(aad, header...)
	if final {
		return append(aad, 1)
	}
	return append(aad, 0)
}

// Writer encrypts everything written to it. Close must be called to emit
// the final chunk; data is not durable before then.
type Writer struct {
	w       io.Writer
	aead    cipherAEAD
	header  []byte
	prefix  []byte
	buf     []byte
	counter uint64
	total   int64
	version byte
	closed  bool
	err     error
}

// NewWriter writes the file header to w and returns an encrypting Writer.
// The sealed mtime is the current time.
func NewWriter(w io.Writer, k Key) (*Writer, error) {
	return NewWriterMeta(w, k, Meta{MTime: time.Now()})
}

// NewWriterMeta is NewWriter with explicit sealed metadata.
func NewWriterMeta(w io.Writer, k Key, m Meta) (*Writer, error) {
	return newWriter(w, k, m, version)
}

func newWriter(w io.Writer, k Key, m Meta, ver byte) (*Writer, error) {
	aead, err := newAEAD(k)
	if err != nil {
		return nil, err
	}
	header := make([]byte, 0, headerLen+2+metaUnit+tagLen)
	header = append(header, magic...)
	header = append(header, ver)
	prefix := make([]byte, prefixLen)
	if _, err := rand.Read(prefix); err != nil {
		return nil, err
	}
	header = append(header, prefix...)
	if ver >= 2 {
		mb, err := encodeMeta(m)
		if err != nil {
			return nil, err
		}
		header = binary.BigEndian.AppendUint16(header, uint16(len(mb)+tagLen))
		header = aead.Seal(header, metaNonce(prefix), mb, header)
	}
	if _, err := w.Write(header); err != nil {
		return nil, err
	}
	return &Writer{w: w, aead: aead, header: header, prefix: prefix, version: ver, buf: make([]byte, 0, ChunkSize)}, nil
}

func (e *Writer) flush(final bool) error {
	ct := e.aead.Seal(nil, chunkNonce(e.prefix, e.counter), e.buf, chunkAAD(e.header, final))
	e.counter++
	e.buf = e.buf[:0]
	_, err := e.w.Write(ct)
	return err
}

// Write buffers p, emitting a chunk whenever a full one is known not to
// be the last.
func (e *Writer) Write(p []byte) (int, error) {
	n, err := e.put(p)
	e.total += int64(n)
	return n, err
}

func (e *Writer) put(p []byte) (int, error) {
	if e.closed {
		return 0, errors.New("crypt: write after close")
	}
	if e.err != nil {
		return 0, e.err
	}
	n := 0
	for len(p) > 0 {
		if len(e.buf) == ChunkSize {
			if err := e.flush(false); err != nil {
				e.err = err
				return n, err
			}
		}
		take := ChunkSize - len(e.buf)
		if take > len(p) {
			take = len(p)
		}
		e.buf = append(e.buf, p[:take]...)
		p = p[take:]
		n += take
	}
	return n, nil
}

// Close seals and writes the final chunk. It does not close the
// underlying writer. It is idempotent.
func (e *Writer) Close() error {
	if e.closed {
		return e.err
	}
	e.closed = true
	if e.err != nil {
		return e.err
	}
	if e.version >= 2 {
		if e.err = e.padAndTrail(); e.err != nil {
			return e.err
		}
	}
	e.err = e.flush(true)
	return e.err
}

// padAndTrail appends zero padding up to the size bucket and the plaintext
// length, so the final chunk is never empty.
func (e *Writer) padAndTrail() error {
	pad := bucket(e.total+trailerLen) - e.total - trailerLen
	e.closed = false
	defer func() { e.closed = true }()
	zeros := make([]byte, ChunkSize)
	for pad > 0 {
		n := int64(len(zeros))
		if n > pad {
			n = pad
		}
		if _, err := e.put(zeros[:n]); err != nil {
			return err
		}
		pad -= n
	}
	var tr [trailerLen]byte
	binary.BigEndian.PutUint64(tr[:], uint64(e.total))
	_, err := e.put(tr[:])
	return err
}

// Reader decrypts and authenticates a stream produced by Writer.
type Reader struct {
	r       *bufio.Reader
	aead    cipherAEAD
	header  []byte
	prefix  []byte
	counter uint64
	out     []byte
	done    bool
	err     error
	version byte
	meta    Meta
	emitted int64
	pend    []byte
}

// Meta returns the sealed metadata (zero for version 1 files).
func (d *Reader) Meta() Meta { return d.meta }

// NewReader reads and validates the header from r.
func NewReader(r io.Reader, k Key) (*Reader, error) {
	aead, err := newAEAD(k)
	if err != nil {
		return nil, err
	}
	header, prefix, ver, m, err := readHeader(r, aead)
	if err != nil {
		return nil, err
	}
	return &Reader{
		r: bufio.NewReaderSize(r, ChunkSize+tagLen+1), aead: aead,
		header: header, prefix: prefix, version: ver, meta: m,
	}, nil
}

func (d *Reader) next() error {
	ct := make([]byte, ChunkSize+tagLen)
	n, err := io.ReadFull(d.r, ct)
	switch {
	case err == nil, errors.Is(err, io.ErrUnexpectedEOF):
	case errors.Is(err, io.EOF):
		return ErrDecrypt // stream ended without a final chunk
	default:
		return err
	}
	ct = ct[:n]
	final := true
	if n == ChunkSize+tagLen {
		if _, perr := d.r.Peek(1); perr == nil {
			final = false
		}
	}
	pt, err := d.aead.Open(nil, chunkNonce(d.prefix, d.counter), ct, chunkAAD(d.header, final))
	if err != nil {
		return ErrDecrypt
	}
	d.counter++
	if d.version < 2 {
		d.out = pt
		d.done = final
		return nil
	}
	// Version 2: zero padding and the length trailer follow the data. They
	// are at most maxHoldback bytes, so nothing is released until that much
	// newer plaintext is buffered or the final chunk reveals the length.
	d.pend = append(d.pend, pt...)
	if !final {
		if rel := len(d.pend) - maxHoldback; rel > 0 {
			d.out = d.pend[:rel:rel]
			d.pend = d.pend[rel:]
			d.emitted += int64(rel)
		}
		return nil
	}
	if len(d.pend) < trailerLen {
		return ErrDecrypt
	}
	total := int64(binary.BigEndian.Uint64(d.pend[len(d.pend)-trailerLen:]))
	here := total - d.emitted
	if here < 0 || here > int64(len(d.pend)-trailerLen) {
		return ErrDecrypt
	}
	d.out = d.pend[:here:here]
	d.pend = nil
	d.done = true
	return nil
}

// Read implements io.Reader. Authentication errors surface as ErrDecrypt
// before any unauthenticated byte of that chunk is returned.
func (d *Reader) Read(p []byte) (int, error) {
	for len(d.out) == 0 {
		if d.err != nil {
			return 0, d.err
		}
		if d.done {
			return 0, io.EOF
		}
		if err := d.next(); err != nil {
			d.err = err
			return 0, err
		}
	}
	n := copy(p, d.out)
	d.out = d.out[n:]
	return n, nil
}

// Seal encrypts plaintext into a complete encrypted file.
func Seal(k Key, plaintext []byte) ([]byte, error) {
	return SealMeta(k, plaintext, Meta{MTime: time.Now()})
}

// Open authenticates and decrypts a complete encrypted file.
func Open(k Key, ct []byte) ([]byte, error) {
	r, err := NewReader(bytes.NewReader(ct), k)
	if err != nil {
		return nil, err
	}
	pt, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return pt, nil
}

// Params are the stored, non-secret inputs for deriving a notebook key.
type Params struct {
	Salt      []byte
	Time      uint32
	MemoryKiB uint32
	Threads   uint8
	// Check lets Unlock tell a wrong password from corrupt data.
	Check []byte
}

// Upper bounds stop a tampered manifest from forcing a huge allocation.
const (
	maxTime    = 10
	maxMemKiB  = 1 << 20 // 1 GiB
	maxThreads = 16
	minMemKiB  = 8
)

// NewParams returns default argon2id parameters with a fresh random salt.
func NewParams() (Params, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return Params{}, err
	}
	return Params{Salt: salt, Time: 3, MemoryKiB: 64 * 1024, Threads: 4}, nil
}

func (p Params) validate() error {
	if len(p.Salt) != saltLen || p.Time < 1 || p.Time > maxTime ||
		p.MemoryKiB < minMemKiB || p.MemoryKiB > maxMemKiB ||
		p.Threads < 1 || p.Threads > maxThreads {
		return ErrBadParams
	}
	return nil
}

func (p Params) derive(password []byte) Key {
	var k Key
	copy(k[:], argon2.IDKey(password, p.Salt, p.Time, p.MemoryKiB, p.Threads, keyLen))
	return k
}

func keyCheck(k Key) []byte {
	m := hmac.New(sha256.New, k[:])
	m.Write([]byte(checkLabel))
	return m.Sum(nil)
}

// Setup derives a key for a new encrypted notebook and returns the Params
// (with key check filled in) to persist.
func Setup(password []byte, p Params) (Key, Params, error) {
	if len(password) < MinPasswordLen {
		return Key{}, p, ErrPasswordTooShort
	}
	if err := p.validate(); err != nil {
		return Key{}, p, err
	}
	k := p.derive(password)
	p.Check = keyCheck(k)
	return k, p, nil
}

// Unlock derives the key from password and verifies it against the
// stored key check in constant time.
func (p Params) Unlock(password []byte) (Key, error) {
	if err := p.validate(); err != nil {
		return Key{}, err
	}
	k := p.derive(password)
	if subtle.ConstantTimeCompare(keyCheck(k), p.Check) != 1 {
		k.Zero()
		return Key{}, ErrWrongPassword
	}
	return k, nil
}

// ConvertFile rewrites the file at path in place, encrypting it when
// encrypt is true and decrypting it otherwise. It returns false without
// touching the file when it is already in the requested form, so a
// conversion can be re-run after an interruption.
//
// The new contents are written to a temp file in the same directory,
// fsynced and renamed over the original, so a crash leaves either the old
// or the new file, never a mix. Mode is preserved; the real mtime moves into the header and back. A failed
// authentication leaves the original untouched.
func ConvertFile(path string, k Key, encrypt bool) (changed bool, err error) {
	return ConvertFileHook(path, k, encrypt, nil)
}

// ConvertFileHook is ConvertFile that calls before with the finished temp
// file just ahead of the rename over the original. An error from before
// stops the conversion and leaves the original untouched: the caller can put
// the new bytes somewhere durable first (the object store, #276). It is not
// called when the file is already in the requested form.
func ConvertFileHook(path string, k Key, encrypt bool, before func(tmp string) error) (changed bool, err error) {
	src, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = src.Close() }()
	fi, err := src.Stat()
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("crypt: %s is not a regular file", filepath.Base(path))
	}
	var hdr [len("NRENC\x00")]byte
	hn, _ := io.ReadFull(src, hdr[:])
	if IsEncrypted(hdr[:hn]) == encrypt {
		return false, nil
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		return false, err
	}

	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".conv.*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()

	// Encrypted files carry no real mtime on disk (ADR 0006); decrypting
	// puts back the one sealed in the header, or the disk's for version 1.
	mtime := fi.ModTime()
	if encrypt {
		w, werr := NewWriterMeta(tmp, k, Meta{MTime: fi.ModTime()})
		if werr == nil {
			_, werr = io.Copy(w, src)
			if werr == nil {
				werr = w.Close()
			}
		}
		err = werr
	} else {
		var r *Reader
		r, err = NewReader(src, k)
		if err == nil {
			_, err = io.Copy(tmp, r)
			if err == nil && !r.Meta().MTime.IsZero() {
				mtime = r.Meta().MTime // sealed by a version 2 file
			}
		}
	}
	if err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Chmod(fi.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if encrypt {
		mtime = NormalizedTime
	}
	if err := os.Chtimes(tmpName, mtime, mtime); err != nil {
		return false, err
	}
	if before != nil {
		if err := before(tmpName); err != nil {
			return false, err
		}
	}
	if err := os.Rename(tmpName, path); err != nil {
		return false, err
	}
	if d, derr := os.Open(filepath.Dir(path)); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return true, nil
}
