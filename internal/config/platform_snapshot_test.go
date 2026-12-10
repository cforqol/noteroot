package config

import "testing"

func TestLoad_platformSnapshotDefaults(t *testing.T) {
	setenv(t, "NOTEROOT_DATA_DIR", t.TempDir())
	unsetenv(t, "NOTEROOT_PLATFORM_SNAPSHOT_SCHEDULE")
	unsetenv(t, "NOTEROOT_PLATFORM_SNAPSHOT_KEEP")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.PlatformSnapshotSchedule != "1h" || cfg.PlatformSnapshotKeep != 8 {
		t.Fatalf("defaults = %q, %d", cfg.PlatformSnapshotSchedule, cfg.PlatformSnapshotKeep)
	}
}

func TestLoad_platformSnapshotSchedule(t *testing.T) {
	setenv(t, "NOTEROOT_DATA_DIR", t.TempDir())
	for _, tc := range []struct {
		val     string
		wantErr bool
	}{
		{"0", false}, {"30m", false}, {"soon", true}, {"-1h", true},
	} {
		setenv(t, "NOTEROOT_PLATFORM_SNAPSHOT_SCHEDULE", tc.val)
		cfg, err := Load()
		if (err != nil) != tc.wantErr {
			t.Errorf("%q: err = %v, wantErr %v", tc.val, err, tc.wantErr)
			continue
		}
		if err == nil && cfg.PlatformSnapshotSchedule != tc.val {
			t.Errorf("%q: schedule = %q", tc.val, cfg.PlatformSnapshotSchedule)
		}
	}
}

func TestLoad_platformSnapshotKeep(t *testing.T) {
	setenv(t, "NOTEROOT_DATA_DIR", t.TempDir())
	unsetenv(t, "NOTEROOT_PLATFORM_SNAPSHOT_SCHEDULE")
	setenv(t, "NOTEROOT_PLATFORM_SNAPSHOT_KEEP", "3")
	cfg, err := Load()
	if err != nil || cfg.PlatformSnapshotKeep != 3 {
		t.Fatalf("keep = %d, err %v", cfg.PlatformSnapshotKeep, err)
	}
	for _, bad := range []string{"0", "-2"} {
		setenv(t, "NOTEROOT_PLATFORM_SNAPSHOT_KEEP", bad)
		if _, err := Load(); err == nil {
			t.Errorf("keep %q accepted", bad)
		}
	}
}
