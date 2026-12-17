package crypt

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"time"
)

// Version 2 of the file format (ADR 0006, #208):
//
//	magic | 2 | nonce prefix (16) | metaLen (2) | sealed meta | chunk*
//
// The meta block is sealed with the same key under a nonce no chunk can
// use, and its ciphertext is part of every chunk's additional data. It
// carries the original mtime and relative path. The plaintext is followed
// by zero padding up to a size bucket and an 8-byte plaintext length, all
// inside the sealed chunks, so the file size reveals only the bucket.
const (
	trailerLen = 8
	metaUnit   = 256
	maxPathLen = 4096

	// Padding buckets: powers of two from minBucket up to bigBucket, then
	// whole multiples of bigBucket.
	minBucket = 4096
	bigBucket = 1 << 20

	// maxHoldback bounds padding plus trailer: the most plaintext a reader
	// must buffer before it can tell data from padding.
	maxHoldback = bigBucket + trailerLen
)

// ErrMeta means the sealed metadata is malformed or too large.
var ErrMeta = errors.New("crypt: invalid file metadata")

// Meta is the metadata sealed into a version 2 header.
type Meta struct {
	MTime time.Time
	Path  string
}

// NormalizedTime is the mtime encrypted files carry on disk; the real one
// is in the sealed meta block.
var NormalizedTime = time.Unix(0, 0)

func bucket(n int64) int64 {
	if n <= minBucket {
		return minBucket
	}
	if n <= bigBucket {
		b := int64(minBucket)
		for b < n {
			b <<= 1
		}
		return b
	}
	return (n + bigBucket - 1) / bigBucket * bigBucket
}

func encodeMeta(m Meta) ([]byte, error) {
	if len(m.Path) > maxPathLen {
		return nil, ErrMeta
	}
	var ns int64
	if !m.MTime.IsZero() {
		ns = m.MTime.UnixNano()
	}
	size := (8 + 2 + len(m.Path) + metaUnit - 1) / metaUnit * metaUnit
	b := make([]byte, size)
	binary.BigEndian.PutUint64(b, uint64(ns))
	binary.BigEndian.PutUint16(b[8:], uint16(len(m.Path)))
	copy(b[10:], m.Path)
	return b, nil
}

func decodeMeta(b []byte) (Meta, error) {
	if len(b) < 10 {
		return Meta{}, ErrMeta
	}
	pl := int(binary.BigEndian.Uint16(b[8:]))
	if pl > maxPathLen || 10+pl > len(b) {
		return Meta{}, ErrMeta
	}
	m := Meta{Path: string(b[10 : 10+pl])}
	if ns := int64(binary.BigEndian.Uint64(b)); ns != 0 {
		m.MTime = time.Unix(0, ns).UTC()
	}
	return m, nil
}

// metaNonce cannot collide with a chunk nonce: chunk counters never reach
// the maximum.
func metaNonce(prefix []byte) []byte { return chunkNonce(prefix, ^uint64(0)) }

// readHeader parses and authenticates a header, returning the complete
// header bytes (the chunks' additional data), the nonce prefix, the
// version and the sealed metadata.
func readHeader(r io.Reader, aead cipherAEAD) (header, prefix []byte, ver byte, m Meta, err error) {
	header = make([]byte, headerLen)
	if _, err = io.ReadFull(r, header); err != nil || !IsEncrypted(header) {
		return nil, nil, 0, m, ErrNotEncrypted
	}
	ver = header[len(magic)]
	if ver != 1 && ver != 2 {
		return nil, nil, 0, m, ErrVersion
	}
	prefix = header[len(magic)+1:]
	if ver == 1 {
		return header, prefix, ver, m, nil
	}
	var l [2]byte
	if _, err = io.ReadFull(r, l[:]); err != nil {
		return nil, nil, 0, m, ErrDecrypt
	}
	ml := int(binary.BigEndian.Uint16(l[:]))
	if ml < tagLen+metaUnit || ml > tagLen+10+maxPathLen+metaUnit {
		return nil, nil, 0, m, ErrDecrypt
	}
	header = append(header, l[:]...)
	sealed := make([]byte, ml)
	if _, err = io.ReadFull(r, sealed); err != nil {
		return nil, nil, 0, m, ErrDecrypt
	}
	mb, oerr := aead.Open(nil, metaNonce(prefix), sealed, header)
	if oerr != nil {
		return nil, nil, 0, m, ErrDecrypt
	}
	if m, err = decodeMeta(mb); err != nil {
		return nil, nil, 0, m, ErrDecrypt
	}
	return append(header, sealed...), prefix, ver, m, nil
}

// MaxHeaderLen bounds the bytes ReadMeta reads: a header with the longest
// path the format allows.
const MaxHeaderLen = headerLen + 2 + tagLen + 10 + maxPathLen + metaUnit

// ReadMeta authenticates the header at the start of r and returns the sealed
// metadata. It reads at most MaxHeaderLen bytes and none of the body, so a
// caller can stop a download after the header (#300). A version 1 file has
// no metadata: the result is the zero Meta.
func ReadMeta(r io.Reader, k Key) (Meta, error) {
	aead, err := newAEAD(k)
	if err != nil {
		return Meta{}, err
	}
	_, _, _, m, err := readHeader(io.LimitReader(r, MaxHeaderLen), aead)
	return m, err
}

// Info describes an encrypted file without reading all of it.
type Info struct {
	PlainSize int64
	Meta      Meta
}

// Inspect authenticates the header and, for version 2, the final chunk of
// an encrypted file of the given size, and returns its plaintext size and
// sealed metadata. It reads the header and at most one chunk.
func Inspect(r io.ReaderAt, size int64, k Key) (Info, error) {
	aead, err := newAEAD(k)
	if err != nil {
		return Info{}, err
	}
	header, prefix, ver, m, err := readHeader(io.NewSectionReader(r, 0, size), aead)
	if err != nil {
		return Info{}, err
	}
	if ver == 1 {
		n, perr := PlaintextSize(size)
		return Info{PlainSize: n}, perr
	}
	body := size - int64(len(header))
	if body < tagLen+trailerLen {
		return Info{}, ErrDecrypt
	}
	stride := int64(ChunkSize + tagLen)
	idx := (body - 1) / stride
	off := int64(len(header)) + idx*stride
	ct := make([]byte, size-off)
	if _, err := r.ReadAt(ct, off); err != nil && !errors.Is(err, io.EOF) {
		return Info{}, err
	}
	pt, err := aead.Open(nil, chunkNonce(prefix, uint64(idx)), ct, chunkAAD(header, true))
	if err != nil || len(pt) < trailerLen {
		return Info{}, ErrDecrypt
	}
	return Info{PlainSize: int64(binary.BigEndian.Uint64(pt[len(pt)-trailerLen:])), Meta: m}, nil
}

// SealMeta is Seal with explicit sealed metadata.
func SealMeta(k Key, plaintext []byte, m Meta) ([]byte, error) {
	var buf bytes.Buffer
	buf.Grow(headerLen + len(plaintext) + tagLen*(len(plaintext)/ChunkSize+1))
	w, err := NewWriterMeta(&buf, k, m)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(plaintext); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
