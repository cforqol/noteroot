package objstore

import (
	"errors"
	"testing"
)

func TestKeyspacePlatformSnapshotKeys(t *testing.T) {
	ks, err := NewKeyspace("store1", "nb1")
	if err != nil {
		t.Fatal(err)
	}
	if got := ks.PlatformPrefix(); got != "store1/nb1/platform/" {
		t.Errorf("PlatformPrefix = %q", got)
	}
	key, err := ks.PlatformSnapshot("snapshot-20260301T100000.000Z.db")
	if err != nil || key != "store1/nb1/platform/snapshot-20260301T100000.000Z.db" {
		t.Errorf("PlatformSnapshot = %q, %v", key, err)
	}
	if err := ks.Owns(key); err != nil {
		t.Errorf("a snapshot key is not owned by its notebook: %v", err)
	}
	for _, name := range []string{"", "..", "a/b", "x\n"} {
		if _, err := ks.PlatformSnapshot(name); !errors.Is(err, ErrBadKey) {
			t.Errorf("PlatformSnapshot(%q) = %v, want ErrBadKey", name, err)
		}
	}
}
