package archiveimport

import (
	"archive/zip"
	"bytes"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCleanName_nulAndDot(t *testing.T) {
	if _, _, err := cleanName("a\x00b.md"); !errors.Is(err, ErrUnsafe) {
		t.Fatalf("err = %v", err)
	}
	if n, ign, err := cleanName("./a/./b.md"); err != nil || ign || n != "a/b.md" {
		t.Fatalf("got %q %v %v", n, ign, err)
	}
	if _, ign, _ := cleanName("."); !ign {
		t.Fatal("dot should be ignored")
	}
}

func TestDetect_nameFallbackAndMissingFile(t *testing.T) {
	p := writeTemp(t, "x.tar", []byte("not really a tar, but named like one"))
	if f, err := Detect(p, "Backup.TAR"); err != nil || f != FormatTar {
		t.Fatalf("got %q %v", f, err)
	}
	if _, _, err := Extract(p, "Backup.TAR", t.TempDir(), Limits{}, nil); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("err = %v, want ErrCorrupt", err)
	}
	if _, err := Detect(filepath.Join(t.TempDir(), "nope"), "x.zip"); err == nil {
		t.Fatal("expected error for a missing file")
	}
}

func TestExtract_rarTruncatedEarly(t *testing.T) {
	b := buildRar(sample)
	for _, cut := range []int{9, 14, 30} {
		_, _, _, err := extractBytes(t, "t.rar", b[:cut], Limits{})
		if !errors.Is(err, ErrCorrupt) {
			t.Fatalf("cut %d: err = %v, want ErrCorrupt", cut, err)
		}
	}
}

func TestExtract_rarOversizedHeader(t *testing.T) {
	_, _, _, err := extractBytes(t, "b.rar", buildRar([]member{{name: "a.md", body: strings.Repeat("x", 100)}}), Limits{MaxEntrySize: 50})
	if !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v", err)
	}
}

func TestExtract_zipDirectoryEntriesSkipped(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	_, _ = zw.Create("dir/")
	w, _ := zw.Create("dir/a.md")
	_, _ = w.Write([]byte("# a"))
	_ = zw.Close()
	_, res, _, err := extractBytes(t, "d.zip", buf.Bytes(), Limits{})
	if err != nil || !reflect.DeepEqual(res.Files, []string{"dir/a.md"}) {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}
