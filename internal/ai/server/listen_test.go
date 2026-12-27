package server

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestListen_unixSocketModeAndDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "ai.sock")
	ln, err := Listen("unix:" + sock)
	if err != nil {
		t.Skipf("no unix sockets: %v", err)
	}
	fi, err := os.Stat(sock)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("socket mode = %v %v", fi, err)
	}
	_ = ln.Close()
	// A stale socket left by an earlier run is replaced; a regular file is not touched.
	if c, err := net.Listen("unix", sock); err == nil {
		_ = c.(*net.UnixListener).Close()
	}
	ln2, err := Listen("unix:" + sock)
	if err != nil {
		t.Fatalf("stale socket: %v", err)
	}
	_ = ln2.Close()
	file := filepath.Join(dir, "plain")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen("unix:" + file); err == nil {
		t.Error("a regular file was replaced by a socket")
	}
	open := filepath.Join(t.TempDir(), "open")
	if err := os.Mkdir(open, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen("unix:" + filepath.Join(open, "ai.sock")); err == nil {
		t.Error("socket in a world-readable directory accepted")
	}
	if _, err := Listen("unix:" + filepath.Join(dir, "missing", "ai.sock")); err == nil {
		t.Error("socket in a missing directory accepted")
	}
}

func TestNew_defaults(t *testing.T) {
	s := New(Options{ProxySecret: "s"})
	if s.maxBody != defaultHookBody || s.cap != defaultDedupe || s.log == nil {
		t.Errorf("defaults = %+v", s)
	}
	if s.HTTPServer().Handler == nil {
		t.Error("no handler")
	}
}

func TestVerify_edgeCases(t *testing.T) {
	if verify("s", []byte("b"), "") || verify("s", []byte("b"), "sha256=") || verify("s", []byte("b"), "sha256="+string(make([]byte, 64))) {
		t.Error("malformed signature accepted")
	}
}
