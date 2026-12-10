package archiveimport

import (
	"errors"
	"maps"
	"os"
	"testing"
)

// The RAR and 7z readers are switched off in production (DisabledFormats).
// They stay compiled in, so the rest of this package's tests run with them
// enabled to keep them from rotting until they are switched back on.
func TestMain(m *testing.M) {
	off := maps.Clone(DisabledFormats)
	clear(DisabledFormats)
	code := m.Run()
	maps.Copy(DisabledFormats, off)
	os.Exit(code)
}

func TestDetect_rarAnd7zDisabledByDefault(t *testing.T) {
	maps.Copy(DisabledFormats, map[Format]bool{FormatRar: true, Format7z: true})
	t.Cleanup(func() { clear(DisabledFormats) })

	sevenZ, err := os.ReadFile("testdata/sample.7z")
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"n.rar": buildRar([]member{{name: "a.md", body: "# a"}}),
		"n.7z":  sevenZ,
	} {
		if _, _, _, err := extractBytes(t, name, data, Limits{}); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("%s: got %v, want ErrUnsupported", name, err)
		}
	}
	// zip and tar are unaffected.
	if f, _, _, err := extractBytes(t, "n.zip", buildZip(t, []member{{name: "a.md", body: "# a"}}), Limits{}); err != nil || f != FormatZip {
		t.Fatalf("zip: %v %v", f, err)
	}
}
