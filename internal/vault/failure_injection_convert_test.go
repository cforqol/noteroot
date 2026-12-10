package vault

import (
	"os"
	"path/filepath"
	"testing"
)

// convRun is one conversion run the way the notebook layer drives it: every
// note, then Finish. It stops at the first failure.
func (f *inj) convRun(encrypt bool, rels []string) error {
	f.t.Helper()
	oc, err := f.v.NewOpaqueConverter()
	if err != nil {
		return err
	}
	for _, rel := range rels {
		if encrypt {
			_, err = oc.Encrypt(rel)
		} else {
			_, err = oc.Decrypt(rel)
		}
		if err != nil {
			oc.Close()
			return err
		}
	}
	return oc.Finish(encrypt)
}

var convNotes = []string{"a/one.md", "a/sub/two.md", "keep.md"}

func convFixture(t *testing.T, encrypt bool) *inj {
	t.Helper()
	f := newInj(t, true)
	if encrypt {
		for _, rel := range convNotes {
			plainInStore(t, f.root, f.mem, f.ks, rel, "body of "+rel)
		}
	} else {
		f.write(convNotes...)
	}
	f.st.n = 0
	return f
}

// recoverable asserts every note is still readable, as an opaque note or as
// a plain file, with its body.
func (f *inj) recoverable(when string) {
	f.t.Helper()
	f.restart()
	for _, rel := range convNotes {
		want := "body of " + rel
		if b, err := f.v.ReadNote(rel); err == nil && string(b) == want {
			continue
		}
		if b, err := os.ReadFile(filepath.Join(f.root, filepath.FromSlash(rel))); err == nil && string(b) == want {
			continue
		}
		f.t.Errorf("%s: the note %s is lost", when, rel)
	}
}

// resumeRels is what the next run still has to convert: plain files left on
// disk when encrypting, the indexed notes when decrypting.
func (f *inj) resumeRels(encrypt bool) []string {
	f.restart()
	var rels []string
	if encrypt {
		for _, rel := range convNotes {
			if _, err := os.Stat(filepath.Join(f.root, filepath.FromSlash(rel))); err == nil {
				rels = append(rels, rel)
			}
		}
		return rels
	}
	if !IsOpaque(f.root) {
		return nil
	}
	if idx, err := f.v.index(); err == nil && idx != nil {
		for _, e := range idx.List() {
			rels = append(rels, e.Path)
		}
	}
	return rels
}

func TestFailureInjection_conversionNeverLetsTheManifestReferenceAMissingObject(t *testing.T) {
	for _, encrypt := range []bool{true, false} {
		name := map[bool]string{true: "encrypt", false: "decrypt"}[encrypt]
		t.Run(name, func(t *testing.T) {
			probe := convFixture(t, encrypt)
			if err := probe.convRun(encrypt, convNotes); err != nil {
				t.Fatal(err)
			}
			calls := probe.st.n
			for _, mode := range []string{"fail one call", "killed from a call"} {
				for n := 1; n <= calls; n++ {
					f := convFixture(t, encrypt)
					if mode == "fail one call" {
						f.st.failAt = n
					} else {
						f.st.cutFrom = n
					}
					_ = f.convRun(encrypt, convNotes)
					when := name + " " + mode + " " + itoa(n) + "/" + itoa(calls)
					f.checkManifestObjects(when, false)
					f.recoverable(when)

					// the next run, with the store back, finishes the job
					rels := f.resumeRels(encrypt)
					if encrypt || IsOpaque(f.root) {
						if err := f.convRun(encrypt, rels); err != nil {
							t.Fatalf("%s: the resumed run failed: %v", when, err)
						}
					}
					f.checkManifestObjects(when+" resumed", false)
					f.recoverable(when + " resumed")
					keys := remoteKeysAll(t, f.mem)
					if len(keys) != len(convNotes) {
						t.Fatalf("%s: one object per note expected after the resumed run: %v", when, keys)
					}
					for _, k := range keys {
						isPlain := false
						for _, rel := range convNotes {
							if k == keyOf(t, f.ks, rel) {
								isPlain = true
							}
						}
						if isPlain == encrypt {
							t.Fatalf("%s: the store holds the wrong form after the resumed run: %v", when, keys)
						}
					}
				}
			}
		})
	}
}
