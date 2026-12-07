package crypt

import "testing"

func TestKeyringReleaseHooksRunOnLockDisableAndUnlock(t *testing.T) {
	kr := NewKeyring()
	var got []string
	kr.OnRelease(func(root string) { got = append(got, root) })
	var k Key
	kr.Unlock("r1", k)
	kr.Lock("r1")
	kr.Disable("r1")
	if len(got) != 3 || got[0] != "r1" {
		t.Fatalf("hooks ran for %v", got)
	}
}
