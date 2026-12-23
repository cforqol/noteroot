package storemigrate

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
	"noteroot/internal/objstore/s3"
	"noteroot/internal/resources"
	"noteroot/internal/storecfg"
)

// #370: notes whose path has a space or a non-ASCII character failed to
// verify on a real S3 backend, because the server stored them under the
// decoded name. The fake S3 decodes the URL path once, like a real server.
func TestRun_copiesAndVerifiesNotesWithSpacesAndUnicodeToS3(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	c, err := resources.NewS3Store(resources.S3Config{
		Endpoint: f.URL, Bucket: f.Bucket, Region: "us-east-1",
		AccessKey: "AKIDEXAMPLE", SecretKey: "secret", PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	dst := s3.New(c)

	b := book(t, "work")
	notes := map[string]string{
		"sub dir/my note.md": "# spaced",
		"ünï/é 100%.md":      "# unicode",
		"a%20b.md":           "# literal escape",
		"x#y?z+w.md":         "# reserved",
	}
	for rel, body := range notes {
		write(t, filepath.Join(b.Vault, filepath.FromSlash(rel)), body)
	}
	write(t, filepath.Join(b.Trash, "old note.md"), "# old")
	write(t, filepath.Join(b.Trash, "old note.md.json"), `{"name":"old note.md"}`)

	src := &LocalStore{ID: srcID, Books: []LocalBook{b}}
	dir := t.TempDir()
	deps := Deps{
		Src: src, Dst: dst, Dir: dir,
		Notebooks: func() []string { return []string{"work"} },
		LiveBlobs: func(context.Context, string) (map[string]bool, error) { return nil, nil },
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Sleep:     func(context.Context, time.Duration) error { return nil },
	}
	plan, err := BuildPlan(context.Background(), deps, srcID)
	if err != nil {
		t.Fatal(err)
	}
	m, err := Start(deps, testLoc, srcID, dstID, plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), deps, &m); err != nil {
		t.Fatalf("run: %v (%+v)", err, m)
	}
	if m.State != storecfg.MigrationComplete {
		t.Fatalf("state %q reason %q", m.State, m.Reason)
	}

	ks, err := objstore.NewKeyspace(dstID, "work")
	if err != nil {
		t.Fatal(err)
	}
	for rel, body := range notes {
		k, err := ks.VaultPath(rel)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := f.Object(k)
		if !ok || string(got) != body {
			t.Errorf("%q: stored under %q = %q %v; keys %q", rel, k, got, ok, f.Keys())
		}
	}
	for _, k := range f.Keys() {
		if _, err := dst.Head(context.Background(), k); err != nil {
			t.Errorf("stored key %q does not head: %v", k, err)
		}
	}
}
