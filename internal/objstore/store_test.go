package objstore_test

import (
	"errors"
	"fmt"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
)

func TestFSContract(t *testing.T) {
	objstoretest.Contract(t, func(t *testing.T) objstore.Store {
		s, err := objstore.NewFS(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return s
	})
}

func TestMemContract(t *testing.T) {
	objstoretest.Contract(t, func(*testing.T) objstore.Store { return objstore.NewMem() })
}

func TestTypedErrors(t *testing.T) {
	all := []error{objstore.ErrNotFound, objstore.ErrAccessDenied, objstore.ErrUnavailable, objstore.ErrTimeout}
	for i, e := range all {
		if !errors.Is(fmt.Errorf("op: %w", e), e) {
			t.Fatalf("%v", e)
		}
		for j, o := range all {
			if i != j && errors.Is(e, o) {
				t.Fatalf("%v must differ from %v", e, o)
			}
		}
	}
}
