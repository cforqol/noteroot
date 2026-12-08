package vault

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// isConvTemp reports whether name is the temp file Encrypt writes a copy to
// (".<id>.conv.<random>") before renaming it to the id.
func isConvTemp(name string) bool {
	rest, ok := strings.CutPrefix(name, ".")
	if !ok || len(rest) <= 33 {
		return false
	}
	return validID(rest[:32]) && strings.HasPrefix(rest[32:], ".conv.")
}

// sweepTemps removes the temp files a crash left in the fan-out folders.
// They hold a partial copy of a note that the retry converts again, so
// nothing is lost. Only ".<id>.conv.*" names inside a two-character fan-out
// folder whose name matches the id's first two characters are removed.
func (c *OpaqueConverter) sweepTemps() error {
	return filepath.WalkDir(c.v.root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if abs != c.v.root && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		fan := filepath.Base(filepath.Dir(abs))
		if d.Type().IsRegular() && isConvTemp(name) && len(fan) == 2 && name[1:3] == fan {
			if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	})
}
