package vault

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

// A store call that hangs inside one notebook's write must not delay a write
// to the same path of another notebook (#273): the per path locks are kept
// per notebook, not shared by all of them.
func TestWrite_aHungStoreInOneNotebookDoesNotDelayAnotherNotebook(t *testing.T) {
	entered := make(chan struct{}, 1)
	st := &spyStore{Store: objstore.NewMem(), block: true, onPut: func(string) {
		select {
		case entered <- struct{}{}:
		default:
		}
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := Open(t.TempDir()).WithRemote(ctx, &Remote{Store: st, Keys: testKeys(t), Timeout: time.Minute})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = a.Write("same/path.md", []byte("a"), WriteOpts{})
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the blocked put never started")
	}

	b := Open(t.TempDir())
	finished := make(chan error, 1)
	go func() {
		_, err := b.Write("same/path.md", []byte("b"), WriteOpts{})
		finished <- err
	}()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a hung store held up a write in another notebook")
	}
	cancel()
	<-done
}

func TestRestore_aHungStoreInOneNotebookDoesNotDelayAWriteInAnother(t *testing.T) {
	rootA := t.TempDir()
	write(t, rootA, "same/path.md", "a")
	st := &failKeyStore{spyStore: spyStore{Store: objstore.NewMem()}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := Open(rootA).WithRemote(ctx, &Remote{Store: st, Keys: testKeys(t), Timeout: time.Minute})
	tr := OpenTrash(a, filepath.Join(t.TempDir(), "trash"))
	es, err := tr.Put("same/path.md", WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{}, 1)
	st.block = true
	st.onPut = func(string) {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = tr.Restore(es[0].Name)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the blocked restore never reached the store")
	}
	finished := make(chan error, 1)
	go func() {
		_, err := Open(t.TempDir()).Write("same/path.md", []byte("b"), WriteOpts{})
		finished <- err
	}()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a hung restore held up a write in another notebook")
	}
	cancel()
	<-done
}

// Two renames whose locks cross (one takes lock i then j by path order, the
// other j then i) must still take them in the same order, or they can wait on
// each other for ever.
func TestLockPair_ordersByLockPositionNotByPath(t *testing.T) {
	v := Open(t.TempDir())
	var x, y, z, w string
	found := false
	for i := 0; i < 400 && !found; i++ {
		for j := 0; j < 400 && !found; j++ {
			a, b := fmt.Sprintf("n%03d", i), fmt.Sprintf("n%03d", j)
			if a >= b || stripeIndex(a) == stripeIndex(b) {
				continue
			}
			// a hunt for c<d whose locks are b's and a's, crossed
			for k := 0; k < 400 && !found; k++ {
				c := fmt.Sprintf("m%03d", k)
				if stripeIndex(c) != stripeIndex(b) {
					continue
				}
				for l := 0; l < 400; l++ {
					d := fmt.Sprintf("m%03d", l)
					if c < d && stripeIndex(d) == stripeIndex(a) {
						x, y, z, w, found = a, b, c, d, true
						break
					}
				}
			}
		}
	}
	if !found {
		t.Skip("no crossing pair found")
	}
	f1, s1 := v.pairOrder(x, y)
	f2, s2 := v.pairOrder(z, w)
	if f1 != f2 || s1 != s2 {
		t.Fatal("renames over the same two locks take them in different orders")
	}
	if f, s := v.pairOrder(x, x); f == nil || s != nil {
		t.Fatal("equal positions must give one lock")
	}
}

func TestStripe_twoVaultValuesOnOneRootShareLocksAndOtherRootsDoNot(t *testing.T) {
	root := t.TempDir()
	a, b, other := Open(root), Open(root), Open(t.TempDir())
	if a.stripe("x.md") != b.stripe("x.md") {
		t.Fatal("two handles on one notebook must share the lock")
	}
	if a.stripe("x.md") == other.stripe("x.md") {
		t.Fatal("another notebook must not share the lock")
	}
}

func TestLockPair_concurrentCrossingRenamesFinish(t *testing.T) {
	v := Open(t.TempDir())
	done := make(chan struct{})
	go func() {
		defer close(done)
		var wg sync.WaitGroup
		for i := 0; i < 50; i++ {
			a, b := fmt.Sprintf("p%d", i), fmt.Sprintf("q%d", i)
			for _, pair := range [][2]string{{a, b}, {b, a}} {
				wg.Add(1)
				go func(s, d string) {
					defer wg.Done()
					unlock := v.lockPair(s, d)
					unlock()
				}(pair[0], pair[1])
			}
		}
		wg.Wait()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deadlock")
	}
}
