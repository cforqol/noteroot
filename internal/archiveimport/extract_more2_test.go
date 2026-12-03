package archiveimport

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/bodgit/sevenzip"
	rardecode "github.com/nwaples/rardecode/v2"
)

func newExtractor(t *testing.T) *extractor {
	t.Helper()
	return &extractor{
		dst: t.TempDir(), lim: Limits{}.withDefaults(), seen: map[string]bool{},
		log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("boom") }

func TestReadErr_classifiesEncryptedAndCorrupt(t *testing.T) {
	x := newExtractor(t)
	if err := x.readErr(&sevenzip.ReadError{Encrypted: true}); !errors.Is(err, ErrEncrypted) {
		t.Fatalf("7z encrypted: %v", err)
	}
	if err := x.readErr(rardecode.ErrArchivedFileEncrypted); !errors.Is(err, ErrEncrypted) {
		t.Fatalf("rar file encrypted: %v", err)
	}
	if err := x.readErr(errors.New("bad")); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("generic: %v", err)
	}
}

func TestRarErr_classifiesEncryptedAndCorrupt(t *testing.T) {
	x := newExtractor(t)
	for _, e := range []error{rardecode.ErrArchiveEncrypted, rardecode.ErrArchivedFileEncrypted} {
		if err := x.rarErr(e); !errors.Is(err, ErrEncrypted) {
			t.Fatalf("%v -> %v", e, err)
		}
	}
	if err := x.rarErr(errors.New("bad")); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("generic: %v", err)
	}
}

func TestAdd_readerFailures(t *testing.T) {
	x := newExtractor(t)
	err := x.add("a.md", 1, func() (io.Reader, error) { return nil, errors.New("open failed") })
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("open error: %v", err)
	}
	err = x.add("b.md", 1, func() (io.Reader, error) { return errReader{}, nil })
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("copy error: %v", err)
	}
	if len(x.files) != 0 {
		t.Fatalf("files recorded: %v", x.files)
	}
}

func TestAdd_existingTargetIsConflict(t *testing.T) {
	x := newExtractor(t)
	if err := os.WriteFile(filepath.Join(x.dst, "a.md"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := x.add("a.md", 1, func() (io.Reader, error) { return bytes.NewReader([]byte("y")), nil })
	if !errors.Is(err, ErrUnsafe) {
		t.Fatalf("got %v", err)
	}
}

func TestExtract_zipSymlinkIgnoredAndEncryptedRejected(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	h := &zip.FileHeader{Name: "link.md"}
	h.SetMode(os.ModeSymlink | 0o777)
	w, _ := zw.CreateHeader(h)
	_, _ = w.Write([]byte("/etc/passwd"))
	w, _ = zw.Create("a.md")
	_, _ = w.Write([]byte("# a"))
	_ = zw.Close()
	_, res, _, err := extractBytes(t, "s.zip", buf.Bytes(), Limits{})
	if err != nil || !reflect.DeepEqual(res.Files, []string{"a.md"}) {
		t.Fatalf("res=%+v err=%v", res, err)
	}

	buf.Reset()
	zw = zip.NewWriter(&buf)
	w, _ = zw.CreateHeader(&zip.FileHeader{Name: "secret.md", Flags: 0x1})
	_, _ = w.Write([]byte("x"))
	_ = zw.Close()
	if _, _, _, err := extractBytes(t, "e.zip", buf.Bytes(), Limits{}); !errors.Is(err, ErrEncrypted) {
		t.Fatalf("encrypted zip: %v", err)
	}
}

func TestExtract_tarDirectoryEntriesSkipped(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	_ = tw.WriteHeader(&tar.Header{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = tw.WriteHeader(&tar.Header{Name: "dir/a.md", Typeflag: tar.TypeReg, Mode: 0o644, Size: 3})
	_, _ = tw.Write([]byte("# a"))
	_ = tw.Close()
	_, res, _, err := extractBytes(t, "d.tar", buf.Bytes(), Limits{})
	if err != nil || !reflect.DeepEqual(res.Files, []string{"dir/a.md"}) {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestExtract_tarGzBadGzipHeader(t *testing.T) {
	// gzip magic followed by a truncated header: detected as tar.gz, unreadable.
	_, _, _, err := extractBytes(t, "x.tar.gz", []byte{0x1f, 0x8b, 0x08}, Limits{})
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("got %v", err)
	}
}

func TestTarFile_missingFile(t *testing.T) {
	x := newExtractor(t)
	if err := x.tarFile(filepath.Join(t.TempDir(), "nope.tar"), false); err == nil {
		t.Fatal("expected an error")
	}
}
