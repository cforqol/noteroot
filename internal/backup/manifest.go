package backup

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const manifestSuffix = "-manifest.json"

// SaveManifest writes m next to the backup files it describes, as
// <stamp>-manifest.json, so a later restore drill can check the files
// against the hashes recorded at backup time. Call it after Seal, so the
// hashes describe the files that are on disk. The manifest holds names of
// backup files and hashes only. It returns the path written.
func SaveManifest(dir string, m Manifest) (string, error) {
	name := m.BundlePath
	suffix := "-vault.bundle"
	if name == "" {
		name, suffix = m.StatePath, "-state.db"
	}
	stamp := strings.TrimSuffix(name, suffix)
	if name == "" || stamp == "" || stamp == name {
		return "", errors.New("save manifest: the backup has no files to name it by")
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", fmt.Errorf("save manifest: %w", err)
	}
	p := filepath.Join(dir, stamp+manifestSuffix)
	if err := os.WriteFile(p, append(raw, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("save manifest: %w", err)
	}
	return p, nil
}

// LoadManifest reads a manifest written by SaveManifest.
func LoadManifest(path string) (Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("load manifest: %w", err)
	}
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return Manifest{}, fmt.Errorf("load manifest: %w", err)
	}
	return m, nil
}

// LatestManifest returns the newest saved manifest in dir: the latest stamp,
// and within one second the highest counter suffix.
func LatestManifest(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("latest manifest: %w", err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), manifestSuffix) {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return "", errors.New("latest manifest: no backup manifest found")
	}
	sort.Slice(names, func(i, j int) bool { return manifestBefore(names[i], names[j]) })
	return filepath.Join(dir, names[len(names)-1]), nil
}

// manifestKey splits a manifest name into its stamp and the same-second
// counter (0 for the plain name), so "<stamp>-2-" sorts after "<stamp>-".
func manifestKey(name string) (string, int) {
	m := offsiteName.FindStringSubmatch(name)
	if m == nil {
		return name, 0
	}
	n, _ := strconv.Atoi(m[2])
	return m[1], n
}

func manifestBefore(a, b string) bool {
	sa, na := manifestKey(a)
	sb, nb := manifestKey(b)
	if sa != sb {
		return sa < sb
	}
	return na < nb
}

// IsManifestFile reports whether name is a manifest written by
// SaveManifest. Conversion to or from encryption leaves these alone: they
// hold file names and hashes only, and a drill must be able to read them.
func IsManifestFile(name string) bool { return strings.HasSuffix(name, manifestSuffix) }

// RefreshManifestFor re-hashes file (a backup file name inside dir) in every
// saved manifest that lists it. A conversion to or from encryption rewrites
// the backup files in place, so the hashes recorded at backup time must follow.
// A directory without manifests, or a manifest that does not list the file,
// is not an error.
//
// A signed manifest is signed again with signer when it is the key that
// signed it. Without that key (none configured, or another one) the
// signature can no longer hold, so it is dropped and the manifest reads as
// unauthenticated rather than as a forgery; an unsigned manifest stays so.
func RefreshManifestFor(dir, file string, signer *Signer) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("refresh manifest: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() || !IsManifestFile(e.Name()) {
			continue
		}
		p := filepath.Join(dir, e.Name())
		m, err := LoadManifest(p)
		if err != nil {
			continue // not ours to repair; the drill reports it
		}
		var target *string
		switch file {
		case m.BundlePath:
			target = &m.BundleSHA
		case m.StatePath:
			target = &m.StateSHA
		default:
			continue
		}
		sum, err := sha256File(filepath.Join(dir, file))
		if err != nil {
			return fmt.Errorf("refresh manifest: %w", err)
		}
		if *target == sum {
			continue
		}
		*target = sum
		if m.HMAC != "" {
			if signer != nil && signer.KeyID() == m.KeyID {
				signer.Sign(&m)
			} else {
				m.HMAC, m.KeyID = "", ""
			}
		}
		raw, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			return fmt.Errorf("refresh manifest: %w", err)
		}
		if err := os.WriteFile(p, append(raw, '\n'), 0o600); err != nil {
			return fmt.Errorf("refresh manifest: %w", err)
		}
	}
	return nil
}
