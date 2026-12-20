package plugins

import (
	"context"
	"fmt"
	"math"
	"runtime/metrics"
	"strings"
	"sync/atomic"
	"time"

	"github.com/yuin/gopher-lua"
)

// The VM context stops Lua instructions, but a single call into a Go
// string function is opaque to it, and gopher-lua has no memory limit.
// These limits close the two ways a plugin could still take the host
// down: one call that allocates gigabytes, and one call that backtracks
// for hours.
const (
	// maxStringBytes caps what string.rep may build (a note is capped at
	// the same size, vault.MaxReadBytes).
	maxStringBytes = 8 << 20
	// maxPatternLen caps a Lua pattern.
	maxPatternLen = 256
	// maxPatternCost caps the estimated worst-case steps of one match,
	// subject_len^(unbounded quantifiers [+1 when unanchored]).
	maxPatternCost = 1e10
	// maxFormatNumber is the longest digit run (width/precision) that
	// string.format accepts.
	maxFormatNumber = 4
	memoryPoll      = 20 * time.Millisecond
)

// memoryAllowance is how much the process heap may grow while one plugin
// invocation runs before the invocation is torn down. The heap is
// process-wide, so this is a backstop against runaway allocation, not an
// accounting of the plugin's own bytes. A variable so tests can lower it.
var memoryAllowance uint64 = 512 << 20

const heapMetric = "/memory/classes/heap/objects:bytes"

func heapBytes() uint64 {
	s := []metrics.Sample{{Name: heapMetric}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return s[0].Value.Uint64()
}

// watchMemory cancels an invocation (via cancel) when heap growth since
// the call began exceeds memoryAllowance. The returned stop function
// ends the watch and reports whether the limit was hit.
func watchMemory(cancel context.CancelFunc) (stop func() bool) {
	base := heapBytes()
	limit := memoryAllowance
	var hit atomic.Bool
	done := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		tick := time.NewTicker(memoryPoll)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				if cur := heapBytes(); cur > base && cur-base > limit {
					hit.Store(true)
					cancel()
					return
				}
			}
		}
	}()
	return func() bool {
		close(done)
		<-finished
		return hit.Load()
	}
}

var errMemory = fmt.Errorf("plugin memory limit exceeded")

// hardenStrings replaces the string functions that can run away inside a
// single Go call with guarded wrappers, and drops debug leftovers.
func hardenStrings(L *lua.LState) {
	str, ok := L.GetGlobal("string").(*lua.LTable)
	if !ok {
		return
	}
	for _, name := range []string{"dump"} {
		str.RawSetString(name, lua.LNil)
	}
	L.SetGlobal("_printregs", lua.LNil)

	wrap := func(name string, guard func(L *lua.LState)) {
		orig, ok := str.RawGetString(name).(*lua.LFunction)
		if !ok {
			return
		}
		str.RawSetString(name, L.NewFunction(func(L *lua.LState) int {
			guard(L)
			top := L.GetTop()
			L.Push(orig)
			for i := 1; i <= top; i++ {
				L.Push(L.Get(i))
			}
			L.Call(top, lua.MultRet)
			return L.GetTop() - top
		}))
	}
	wrap("rep", guardRep)
	wrap("format", guardFormat)
	for _, name := range []string{"find", "match", "gmatch", "gfind", "gsub"} {
		name := name
		wrap(name, func(L *lua.LState) { guardPattern(L, name == "find") })
	}
}

func guardRep(L *lua.LState) {
	s, ok := L.Get(1).(lua.LString)
	n, isNum := L.Get(2).(lua.LNumber)
	if !ok || !isNum || n < 1 {
		return // the original reports bad arguments
	}
	sep, _ := L.Get(3).(lua.LString)
	total := float64(len(s))*float64(n) + float64(len(sep))*(float64(n)-1)
	if total > maxStringBytes {
		L.RaiseError("string.rep: result too large (limit %d bytes)", maxStringBytes)
	}
}

func guardFormat(L *lua.LState) {
	f, ok := L.Get(1).(lua.LString)
	if !ok {
		return
	}
	run := 0
	for i := 0; i < len(f); i++ {
		if f[i] >= '0' && f[i] <= '9' {
			if run++; run > maxFormatNumber {
				L.RaiseError("string.format: width or precision too large")
			}
		} else {
			run = 0
		}
	}
}

// guardPattern refuses patterns whose worst case is not bounded in a way
// the VM context can interrupt. plainFind is true for find(); a plain
// search has no pattern semantics at all.
func guardPattern(L *lua.LState, isFind bool) {
	subject, ok1 := L.Get(1).(lua.LString)
	pat, ok2 := L.Get(2).(lua.LString)
	if !ok1 || !ok2 {
		return
	}
	if isFind && lua.LVAsBool(L.Get(4)) {
		return
	}
	if len(pat) > maxPatternLen {
		L.RaiseError("pattern too long (limit %d bytes)", maxPatternLen)
	}
	q := countQuantifiers(string(pat))
	if q <= 1 {
		return
	}
	exp := q
	if !strings.HasPrefix(string(pat), "^") {
		exp++
	}
	if math.Pow(float64(len(subject)), float64(exp)) > maxPatternCost {
		L.RaiseError("pattern too complex for a %d byte subject", len(subject))
	}
}

// countQuantifiers counts the unbounded repetition items (* + -) of a
// Lua pattern, skipping escapes and character sets.
func countQuantifiers(p string) int {
	n := 0
	for i := 0; i < len(p); i++ {
		switch p[i] {
		case '%':
			if i+1 < len(p) && p[i+1] == 'b' {
				i += 2
			}
			i++
		case '[':
			i++
			if i < len(p) && p[i] == '^' {
				i++
			}
			for i < len(p) && (p[i] != ']' || i == 0) {
				if p[i] == '%' {
					i++
				}
				i++
				if i < len(p) && p[i] == ']' {
					break
				}
			}
		case '*', '+', '-':
			n++
		}
	}
	return n
}
