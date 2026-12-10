package archiveimport

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type member struct {
	name string
	body string
	link string // non-empty: symlink to this target
}

func writeTemp(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func buildZip(t *testing.T, ms []member) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, m := range ms {
		w, err := zw.Create(m.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(m.body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func buildTar(t *testing.T, ms []member) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, m := range ms {
		h := &tar.Header{Name: m.name, Mode: 0o644, Size: int64(len(m.body)), Typeflag: tar.TypeReg}
		if m.link != "" {
			h = &tar.Header{Name: m.name, Typeflag: tar.TypeSymlink, Linkname: m.link}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if m.link == "" {
			_, _ = tw.Write([]byte(m.body))
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gz(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

func vint(n uint64) []byte {
	var out []byte
	for {
		b := byte(n & 0x7f)
		n >>= 7
		if n != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

// rarBlock frames a RAR5 header: CRC32 + size + content.
func rarBlock(content []byte) []byte {
	body := append(vint(uint64(len(content))), content...)
	crc := make([]byte, 4)
	binary.LittleEndian.PutUint32(crc, crc32.ChecksumIEEE(body))
	return append(crc, body...)
}

// buildRar writes a minimal RAR5 archive with stored (uncompressed) files.
func buildRar(ms []member) []byte {
	out := []byte("Rar!\x1a\x07\x01\x00")
	out = append(out, rarBlock(append(append(vint(1), vint(0)...), vint(0)...))...)
	for _, m := range ms {
		var h []byte
		h = append(h, vint(2)...)                   // file header
		h = append(h, vint(2)...)                   // flags: data area
		h = append(h, vint(uint64(len(m.body)))...) // data size
		h = append(h, vint(4)...)                   // file flags: CRC32
		h = append(h, vint(uint64(len(m.body)))...) // unpacked size
		h = append(h, vint(0)...)                   // attributes
		crc := make([]byte, 4)
		binary.LittleEndian.PutUint32(crc, crc32.ChecksumIEEE([]byte(m.body)))
		h = append(h, crc...)
		h = append(h, vint(0)...) // compression: stored
		h = append(h, vint(1)...) // host OS: unix
		h = append(h, vint(uint64(len(m.name)))...)
		h = append(h, []byte(m.name)...)
		out = append(out, rarBlock(h)...)
		out = append(out, m.body...)
	}
	out = append(out, rarBlock(append(append(vint(5), vint(0)...), vint(0)...))...)
	return out
}

var sample = []member{
	{name: "Notes/hello.md", body: "# Hello\n\n![pic](res/pic.png)\n"},
	{name: "Notes/res/pic.png", body: "PNGDATA"},
}

func extractBytes(t *testing.T, name string, b []byte, lim Limits) (Format, Result, string, error) {
	t.Helper()
	src := writeTemp(t, name, b)
	dst := t.TempDir()
	f, r, err := Extract(src, name, dst, lim, nil)
	return f, r, dst, err
}

func TestExtract_formats(t *testing.T) {
	sevenZ, err := os.ReadFile("testdata/sample.7z")
	if err != nil {
		t.Fatal(err)
	}
	tarBytes := buildTar(t, sample)
	cases := []struct {
		name   string
		file   string
		data   []byte
		format Format
	}{
		{"zip", "n.zip", buildZip(t, sample), FormatZip},
		{"rar", "n.rar", buildRar(sample), FormatRar},
		{"7z", "n.7z", sevenZ, Format7z},
		{"tar", "n.tar", tarBytes, FormatTar},
		{"tar.gz", "n.tar.gz", gz(t, tarBytes), FormatTarGz},
		{"tgz name wins nothing over magic", "n.tgz", gz(t, tarBytes), FormatTarGz},
		{"misnamed zip", "n.rar", buildZip(t, sample), FormatZip},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, res, dst, err := extractBytes(t, c.file, c.data, Limits{})
			if err != nil {
				t.Fatalf("extract: %v", err)
			}
			if f != c.format {
				t.Fatalf("format = %q, want %q", f, c.format)
			}
			want := []string{"Notes/hello.md", "Notes/res/pic.png"}
			if !reflect.DeepEqual(res.Files, want) {
				t.Fatalf("files = %v, want %v", res.Files, want)
			}
			got, err := os.ReadFile(filepath.Join(dst, "Notes/res/pic.png"))
			if err != nil || string(got) != "PNGDATA" {
				t.Fatalf("content = %q, %v", got, err)
			}
		})
	}
}

func TestExtract_unsupported(t *testing.T) {
	_, _, _, err := extractBytes(t, "n.pdf", []byte("%PDF-1.4 not an archive"), Limits{})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v, want ErrUnsupported", err)
	}
	_, _, _, err = extractBytes(t, "n.zip", nil, Limits{})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("empty file err = %v, want ErrUnsupported", err)
	}
}

func TestExtract_corrupt(t *testing.T) {
	z := buildZip(t, sample)
	r := buildRar(sample)
	tg := gz(t, buildTar(t, sample))
	for name, b := range map[string][]byte{
		"zip":    z[:len(z)-10],
		"rar":    r[:len(r)/2],
		"tar.gz": tg[:len(tg)/2],
	} {
		t.Run(name, func(t *testing.T) {
			_, _, _, err := extractBytes(t, "x."+name, b, Limits{})
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("err = %v, want ErrCorrupt", err)
			}
		})
	}
	t.Run("7z", func(t *testing.T) {
		b, _ := os.ReadFile("testdata/sample.7z")
		_, _, _, err := extractBytes(t, "x.7z", b[:len(b)/2], Limits{})
		if !errors.Is(err, ErrCorrupt) {
			t.Fatalf("err = %v, want ErrCorrupt", err)
		}
	})
}

func TestExtract_empty(t *testing.T) {
	_, _, _, err := extractBytes(t, "e.zip", buildZip(t, nil), Limits{})
	if !errors.Is(err, ErrEmpty) {
		t.Fatalf("err = %v, want ErrEmpty", err)
	}
}

func TestExtract_encrypted7z(t *testing.T) {
	b, err := os.ReadFile("testdata/encrypted.7z")
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, err = extractBytes(t, "e.7z", b, Limits{})
	if !errors.Is(err, ErrEncrypted) {
		t.Fatalf("err = %v, want ErrEncrypted", err)
	}
}

func TestExtract_unsafeNames(t *testing.T) {
	for _, name := range []string{"../evil.md", "a/../../evil.md", "/abs/evil.md", `..\evil.md`, "C:/evil.md"} {
		for kind, b := range map[string][]byte{
			"zip": buildZip(t, []member{{name: name, body: "x"}}),
			"tar": buildTar(t, []member{{name: name, body: "x"}}),
			"rar": buildRar([]member{{name: name, body: "x"}}),
		} {
			t.Run(kind+" "+strings.ReplaceAll(name, "\x00", "NUL"), func(t *testing.T) {
				_, _, dst, err := extractBytes(t, "u."+kind, b, Limits{})
				if !errors.Is(err, ErrUnsafe) {
					t.Fatalf("err = %v, want ErrUnsafe", err)
				}
				if _, statErr := os.Stat(filepath.Join(dst, "..", "evil.md")); statErr == nil {
					t.Fatal("file escaped destination")
				}
			})
		}
	}
}

func TestExtract_symlinksNeverMaterialised(t *testing.T) {
	b := buildTar(t, []member{
		{name: "ok.md", body: "# ok"},
		{name: "escape", link: "/etc/passwd"},
		{name: "dotdot", link: "../../x"},
	})
	_, res, dst, err := extractBytes(t, "l.tar", b, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Files, []string{"ok.md"}) || res.Ignored != 2 {
		t.Fatalf("res = %+v", res)
	}
	if _, err := os.Lstat(filepath.Join(dst, "escape")); err == nil {
		t.Fatal("symlink was created")
	}
}

func TestExtract_ignoresOSMetadata(t *testing.T) {
	b := buildZip(t, []member{
		{name: "a.md", body: "# a"},
		{name: "__MACOSX/._a.md", body: "junk"},
		{name: ".DS_Store", body: "junk"},
		{name: "dir/._b.md", body: "junk"},
	})
	_, res, _, err := extractBytes(t, "m.zip", b, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Files, []string{"a.md"}) || res.Ignored != 3 {
		t.Fatalf("res = %+v", res)
	}
}

func TestExtract_limits(t *testing.T) {
	big := strings.Repeat("x", 100)
	t.Run("entry size by content, not header", func(t *testing.T) {
		_, _, _, err := extractBytes(t, "b.tar", buildTar(t, []member{{name: "a.md", body: big}}), Limits{MaxEntrySize: 50})
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("total size", func(t *testing.T) {
		ms := []member{{name: "a.md", body: big}, {name: "b.md", body: big}}
		_, _, _, err := extractBytes(t, "b.zip", buildZip(t, ms), Limits{MaxTotalSize: 150})
		if !errors.Is(err, ErrTooLarge) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("entry count", func(t *testing.T) {
		ms := []member{{name: "a.md", body: "1"}, {name: "b.md", body: "2"}, {name: "c.md", body: "3"}}
		_, _, _, err := extractBytes(t, "c.zip", buildZip(t, ms), Limits{MaxEntries: 2})
		if !errors.Is(err, ErrTooMany) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestExtract_conflicts(t *testing.T) {
	t.Run("duplicate", func(t *testing.T) {
		b := buildTar(t, []member{{name: "a.md", body: "1"}, {name: "a.md", body: "2"}})
		_, _, _, err := extractBytes(t, "d.tar", b, Limits{})
		if !errors.Is(err, ErrUnsafe) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("file then dir of same name", func(t *testing.T) {
		b := buildTar(t, []member{{name: "a", body: "1"}, {name: "a/b.md", body: "2"}})
		_, _, _, err := extractBytes(t, "d.tar", b, Limits{})
		if !errors.Is(err, ErrUnsafe) {
			t.Fatalf("err = %v", err)
		}
	})
}
