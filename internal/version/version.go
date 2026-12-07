// Package version exposes the build version.
//
// The single source of truth is the embedded VERSION file, "X.Y.Z+N":
// X.Y.Z is the milestone, N the build counter (bumped in every
// behaviour-changing commit, stripped by the chore(release) commit).
// Dev builds are stamped by the Makefile or Dockerfile with
// -ldflags "-X noteroot/internal/version.V=X.Y.Z+N-<hash5>", where
// <hash5> is the last five characters of the HEAD commit.
package version

import (
	_ "embed"
	"regexp"
	"strconv"
	"strings"
)

//go:embed VERSION
var source string

// V is the stamped build version; empty means "use the VERSION file".
var V = ""

var pattern = regexp.MustCompile(`^(\d+\.\d+\.\d+)(?:\+(\d+))?(?:-[0-9a-f]+)?$`)

// Source returns the version recorded in the VERSION file.
func Source() string { return strings.TrimSpace(source) }

// String is the version reported by the health endpoints, diagnostics
// and `noteroot --version`.
func String() string {
	if V != "" {
		return V
	}
	return Source()
}

// Parse splits "X.Y.Z[+N][-hash]" into the release and the build
// counter (0 when absent). ok is false for any other shape.
func Parse(s string) (release string, build int, ok bool) {
	m := pattern.FindStringSubmatch(s)
	if m == nil {
		return "", 0, false
	}
	if m[2] != "" {
		build, _ = strconv.Atoi(m[2])
	}
	return m[1], build, true
}

// BuildNumber is the counter N as text, or "" when the version has none.
func BuildNumber() string {
	_, n, ok := Parse(String())
	if !ok || n == 0 {
		return ""
	}
	return strconv.Itoa(n)
}

// SetEnv publishes APP_VERSION and APP_BUILD_NUMBER through set
// (os.Setenv in production) so child processes and plugins see them.
func SetEnv(set func(key, value string) error) {
	_ = set("APP_VERSION", String())
	_ = set("APP_BUILD_NUMBER", BuildNumber())
}
