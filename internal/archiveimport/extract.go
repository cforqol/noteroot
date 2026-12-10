// Package archiveimport unpacks foreign note archives (zip, tar,
// tar.gz) into a scratch directory and plans how their notes and
// attachments map into a notebook (#140).
//
// Extraction is the trust boundary: every entry name is validated before a
// byte is written, links and special files are never materialised, and
// entry-count / size limits are enforced against the bytes actually read
// rather than against what an archive header claims.
package archiveimport

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bodgit/sevenzip"
	"github.com/nwaples/rardecode/v2"
)

// Format is a supported archive container.
type Format string

const (
	FormatZip   Format = "zip"
	FormatRar   Format = "rar"
	Format7z    Format = "7z"
	FormatTar   Format = "tar"
	FormatTarGz Format = "tar.gz"
)

// DisabledFormats lists containers whose support is switched off: Detect
// reports them as ErrUnsupported. RAR and 7z are disabled for now; delete
// the entries to re-enable them (the readers below are kept and tested).
var DisabledFormats = map[Format]bool{FormatRar: true, Format7z: true}

var (
	// ErrUnsupported means the file is not one of the supported formats.
	ErrUnsupported = errors.New("unsupported archive type (supported: zip, tar, tar.gz)")
	// ErrEmpty means the archive held no regular files.
	ErrEmpty = errors.New("archive contains no files")
	// ErrUnsafe means an entry tried to escape the destination.
	ErrUnsafe = errors.New("archive contains an unsafe entry")
	// ErrTooLarge means an entry or the whole archive exceeds a size limit.
	ErrTooLarge = errors.New("archive exceeds the size limit")
	// ErrTooMany means the archive exceeds the entry-count limit.
	ErrTooMany = errors.New("archive has too many entries")
	// ErrCorrupt wraps a decoder failure.
	ErrCorrupt = errors.New("archive is corrupt or unreadable")
	// ErrEncrypted means the archive needs a password, which is unsupported.
	ErrEncrypted = errors.New("password-protected archives are not supported")
)

// Limits bound what Extract will write.
type Limits struct {
	MaxEntries   int   // regular files accepted
	MaxEntrySize int64 // bytes per file
	MaxTotalSize int64 // bytes across all files
}

// DefaultLimits are used when a field of Limits is zero.
var DefaultLimits = Limits{MaxEntries: 10000, MaxEntrySize: 50 << 20, MaxTotalSize: 2 << 30}

func (l Limits) withDefaults() Limits {
	if l.MaxEntries <= 0 {
		l.MaxEntries = DefaultLimits.MaxEntries
	}
	if l.MaxEntrySize <= 0 {
		l.MaxEntrySize = DefaultLimits.MaxEntrySize
	}
	if l.MaxTotalSize <= 0 {
		l.MaxTotalSize = DefaultLimits.MaxTotalSize
	}
	return l
}

// Detect identifies the container of the file at srcPath. Magic bytes win
// over the display name, which only breaks the tie for an uncompressed tar
// (whose magic sits at offset 257) when that is unreadable.
func Detect(srcPath, name string) (Format, error) {
	f, err := os.Open(srcPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	format := sniff(head, name)
	if format == "" || DisabledFormats[format] {
		return "", ErrUnsupported
	}
	return format, nil
}

func sniff(head []byte, name string) Format {
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")):
		return FormatZip
	case bytes.HasPrefix(head, []byte("Rar!\x1a\x07")):
		return FormatRar
	case bytes.HasPrefix(head, []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C}):
		return Format7z
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		return FormatTarGz
	case len(head) >= 262 && bytes.Equal(head[257:262], []byte("ustar")):
		return FormatTar
	}
	if strings.HasSuffix(strings.ToLower(name), ".tar") && len(head) > 0 {
		return FormatTar
	}
	return ""
}

// Result describes an extraction.
type Result struct {
	Files   []string // slash-separated relative paths, sorted
	Ignored int      // links, devices and OS metadata that were skipped
}

// cleanName validates one entry name and returns its slash-separated,
// relative form. ok=false with a nil error means the entry is a harmless
// directory marker or OS metadata to ignore.
func cleanName(raw string) (name string, ignore bool, err error) {
	if strings.ContainsRune(raw, 0) {
		return "", false, fmt.Errorf("%w: %q", ErrUnsafe, raw)
	}
	n := strings.ReplaceAll(raw, `\`, "/")
	if strings.HasPrefix(n, "/") || (len(n) >= 2 && n[1] == ':') {
		return "", false, fmt.Errorf("%w: absolute path %q", ErrUnsafe, raw)
	}
	for _, seg := range strings.Split(n, "/") {
		if seg == ".." {
			return "", false, fmt.Errorf("%w: path traversal %q", ErrUnsafe, raw)
		}
	}
	n = path.Clean(n)
	if n == "." || n == "" {
		return "", true, nil
	}
	for _, seg := range strings.Split(n, "/") {
		if seg == "__MACOSX" || seg == ".DS_Store" || strings.HasPrefix(seg, "._") {
			return "", true, nil
		}
	}
	return n, false, nil
}

// extractor accumulates the limit state shared by every format reader.
type extractor struct {
	dst   string
	lim   Limits
	total int64
	files []string
	seen  map[string]bool
	skip  int
	log   *slog.Logger
}

func (x *extractor) ignore(why, name string) {
	x.skip++
	x.log.Debug("archive entry ignored", "reason", why, "entry", name)
}

// add validates name and, for a regular file, streams r into dst.
func (x *extractor) add(raw string, declared int64, r func() (io.Reader, error)) error {
	name, ign, err := cleanName(raw)
	if err != nil {
		return err
	}
	if ign {
		x.ignore("metadata", raw)
		return nil
	}
	if len(x.files) >= x.lim.MaxEntries {
		return ErrTooMany
	}
	if declared > x.lim.MaxEntrySize {
		return fmt.Errorf("%w: %q is %d bytes", ErrTooLarge, name, declared)
	}
	if x.seen[name] {
		return fmt.Errorf("%w: duplicate entry %q", ErrUnsafe, name)
	}
	src, err := r()
	if err != nil {
		return x.readErr(err)
	}
	if c, ok := src.(io.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	target := filepath.Join(x.dst, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		// A file/dir clash such as "a" and "a/b" inside one archive.
		return fmt.Errorf("%w: conflicting entry %q", ErrUnsafe, name)
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		// A file/dir clash such as "a" and "a/b" inside one archive.
		return fmt.Errorf("%w: conflicting entry %q", ErrUnsafe, name)
	}
	n, copyErr := io.Copy(f, io.LimitReader(src, x.lim.MaxEntrySize+1))
	closeErr := f.Close()
	if copyErr != nil {
		return x.readErr(copyErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if n > x.lim.MaxEntrySize {
		return fmt.Errorf("%w: %q", ErrTooLarge, name)
	}
	x.total += n
	if x.total > x.lim.MaxTotalSize {
		return ErrTooLarge
	}
	x.seen[name] = true
	x.files = append(x.files, name)
	return nil
}

func (x *extractor) readErr(err error) error {
	var re *sevenzip.ReadError
	if errors.As(err, &re) && re.Encrypted {
		return ErrEncrypted
	}
	if errors.Is(err, rardecode.ErrArchivedFileEncrypted) {
		return ErrEncrypted
	}
	return fmt.Errorf("%w: %v", ErrCorrupt, err)
}

// Extract unpacks the archive at srcPath into the existing directory dst.
// On any error the caller is expected to discard dst; Extract never writes
// outside it.
func Extract(srcPath, name, dst string, lim Limits, log *slog.Logger) (Format, Result, error) {
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	format, err := Detect(srcPath, name)
	if err != nil {
		return "", Result{}, err
	}
	x := &extractor{dst: dst, lim: lim.withDefaults(), seen: map[string]bool{}, log: log}
	switch format {
	case FormatZip:
		err = x.zip(srcPath)
	case Format7z:
		err = x.sevenZip(srcPath)
	case FormatRar:
		err = x.rar(srcPath)
	case FormatTar:
		err = x.tarFile(srcPath, false)
	case FormatTarGz:
		err = x.tarFile(srcPath, true)
	}
	if err != nil {
		return format, Result{}, err
	}
	if len(x.files) == 0 {
		return format, Result{}, ErrEmpty
	}
	sort.Strings(x.files)
	return format, Result{Files: x.files, Ignored: x.skip}, nil
}

func (x *extractor) zip(p string) error {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			continue
		}
		if f.Mode()&fs.ModeType != 0 {
			x.ignore("special", f.Name)
			continue
		}
		if f.Flags&0x1 != 0 {
			return ErrEncrypted
		}
		f := f
		if err := x.add(f.Name, int64(f.UncompressedSize64), func() (io.Reader, error) { return f.Open() }); err != nil {
			return err
		}
	}
	return nil
}

func (x *extractor) sevenZip(p string) error {
	zr, err := sevenzip.OpenReader(p)
	if err != nil {
		var re *sevenzip.ReadError
		if errors.As(err, &re) && re.Encrypted {
			return ErrEncrypted
		}
		return fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	defer func() { _ = zr.Close() }()
	for _, f := range zr.File {
		fi := f.FileInfo()
		if fi.IsDir() {
			continue
		}
		if fi.Mode()&fs.ModeType != 0 {
			x.ignore("special", f.Name)
			continue
		}
		f := f
		if err := x.add(f.Name, int64(f.UncompressedSize), func() (io.Reader, error) { return f.Open() }); err != nil {
			return err
		}
	}
	return nil
}

func (x *extractor) rar(p string) error {
	rr, err := rardecode.OpenReader(p)
	if err != nil {
		return x.rarErr(err)
	}
	defer func() { _ = rr.Close() }()
	for {
		h, err := rr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return x.rarErr(err)
		}
		if h.IsDir {
			continue
		}
		if h.Encrypted {
			return ErrEncrypted
		}
		if h.LinkType != 0 || h.Mode()&fs.ModeType != 0 {
			x.ignore("link", h.Name)
			continue
		}
		size := h.UnPackedSize
		if h.UnKnownSize {
			size = 0
		}
		if err := x.add(h.Name, size, func() (io.Reader, error) { return rr, nil }); err != nil {
			return err
		}
	}
}

func (x *extractor) rarErr(err error) error {
	if errors.Is(err, rardecode.ErrArchiveEncrypted) || errors.Is(err, rardecode.ErrArchivedFileEncrypted) {
		return ErrEncrypted
	}
	return fmt.Errorf("%w: %v", ErrCorrupt, err)
}

func (x *extractor) tarFile(p string, gz bool) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var src io.Reader = f
	if gz {
		g, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrCorrupt, err)
		}
		defer func() { _ = g.Close() }()
		src = g
	}
	tr := tar.NewReader(src)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %v", ErrCorrupt, err)
		}
		switch h.Typeflag {
		case tar.TypeReg:
		case tar.TypeDir, tar.TypeXGlobalHeader, tar.TypeXHeader:
			continue
		default:
			x.ignore("link or special", h.Name)
			continue
		}
		if err := x.add(h.Name, h.Size, func() (io.Reader, error) { return tr, nil }); err != nil {
			return err
		}
	}
}
