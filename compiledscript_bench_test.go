package quickjs

import (
	"fmt"
	"strings"
	"testing"
)

// preludeLike is about 64 KB of helper functions, the size of a host prelude.
func preludeLike() string {
	var sb strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&sb, "function helper%d(a, b) { const m = new Map(); for (let i = 0; i < a.length; i++) { m.set(a[i], (m.get(a[i]) || 0) + b); } return [...m].map(([k, v]) => `${k}:${v}`).join(',') + /x(\\d+)/.test(String(b)); }\n", i)
	}
	return sb.String()
}

// BenchmarkScriptRealmStart is a realm start: a new runtime and the prelude
// evaluated, the process's caches empty each time (a fresh process), with no
// store (compile), and with a filled store (decode).
func BenchmarkScriptRealmStart(b *testing.B) {
	// Serial: installs a process-wide code store and resets the module cache.
	src := preludeLike()
	run := func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ResetModuleCache()
			rt := New()
			if _, err := rt.Eval(src); err != nil {
				b.Fatal(err)
			}
			rt.Close()
		}
	}
	b.Run("compile", run)
	b.Run("store", func(b *testing.B) {
		st := &memStore{m: map[string][]byte{}}
		SetCodeStore(st)
		defer SetCodeStore(nil)
		ResetModuleCache()
		rt := New()
		_, _ = rt.Eval(src)
		rt.Close()
		run(b)
	})
}
