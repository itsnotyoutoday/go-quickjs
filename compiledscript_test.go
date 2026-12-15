package quickjs

import (
	"strings"
	"testing"
)

// pad makes a script long enough for the script cache (scriptCacheMin).
func padScript(s string) string { return s + "\n//" + strings.Repeat(" padding", 80) + "\n" }

// Feature scripts: each leaves its result in globalThis.__out; the run of
// the compiled-and-decoded form must give what a direct compile gives.
var codecScripts = []string{
	`var a = 1; let b = "x"; const c = [1,2,3].map(n => n * 2); function f(n) { return n * 2 + a; }
	 globalThis.__out = [a, b, c, f(4), typeof this];`,
	`function* gen() { yield 1; yield* [2, 3]; return 4; } async function g(x) { await null; return x + 1; }
	 var out = []; for (const v of gen()) out.push(v);
	 globalThis.__out = out; globalThis.__p = g(1).then(v => { globalThis.__out = [out, v]; });`,
	`"use strict"; class A { #p = 1; static s = 5; get v() { return this.#p; } set v(x) { this.#p = x; } static { A.t = A.s + 1; } }
	 const o = new A(); o.v = 9; globalThis.__out = [A.s, A.t, o.v, (function () { return this === undefined; })()];`,
	`globalThis.__out = [eval("var inner = 5; inner + 1"), typeof inner, /(?<y>\d{4})-(\d\d)/.exec("on 2024-05").groups.y,
	   [10n ** 20n + 1n].join(), ((s, ...v) => s.raw.join("|") + v)` + "`a${1}b${2}`" + `];`,
	`outer: for (var i = 0; i < 3; i++) { for (var j = 0; j < 3; j++) { if (j == 1) continue outer; if (i == 2) break outer; } }
	 var {x, y: [z = 4] = []} = {x: 1}; switch (x) { case 1: var sw = "one"; break; default: sw = "other"; }
	 globalThis.__out = [i, j, x, z, sw, (() => { try { null.f } catch (e) { return e instanceof TypeError } })()];`,
}

func runScriptOut(t *testing.T, src string) string {
	t.Helper()
	rt := New()
	defer rt.Close()
	if _, err := rt.Eval(src); err != nil {
		t.Fatal(err)
	}
	v, err := rt.Eval("JSON.stringify(globalThis.__out)")
	if err != nil {
		t.Fatal(err)
	}
	return v.String()
}

func TestCompiledScriptEquivalence(t *testing.T) {
	// Serial: resets the process-wide module cache.
	for i, raw := range codecScripts {
		src := padScript(raw)
		ResetModuleCache()
		want := runScriptOut(t, src)
		cs, err := CompileScriptBytes("<s>", src, false)
		if err != nil {
			t.Fatalf("script %d: %v", i, err)
		}
		if err := cs.Verify(src); err != nil {
			t.Fatalf("script %d: verify: %v", i, err)
		}
		cs2, err := ParseCompiledScript("<s>", src, false, cs.Bytes())
		if err != nil {
			t.Fatalf("script %d: %v", i, err)
		}
		ResetModuleCache()
		if err := cs2.Prepare(src); err != nil {
			t.Fatalf("script %d: prepare: %v", i, err)
		}
		if got := runScriptOut(t, src); got != want {
			t.Fatalf("script %d: decoded run gave %s, direct %s", i, got, want)
		}
	}
}

func TestCompiledScriptRejects(t *testing.T) {
	t.Parallel()
	src := padScript(codecScripts[0])
	cs, err := CompileScriptBytes("<s>", src, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, src string
		quirks    bool
	}{{"<other>", src, false}, {"<s>", src + " ", false}, {"<s>", src, true}} {
		if _, err := ParseCompiledScript(c.name, c.src, c.quirks, cs.Bytes()); err == nil {
			t.Fatalf("accepted for %q quirks=%v", c.name, c.quirks)
		}
	}
	// a module's file is no script's
	cm, err := CompileModuleBytes("<s>", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseCompiledScript("<s>", src, false, cm.Bytes()); err == nil {
		t.Fatal("a module's file was accepted as a script")
	}
	if _, err := ParseCompiledModule("<s>", src, false, cs.Bytes()); err == nil {
		t.Fatal("a script's file was accepted as a module")
	}
	if _, err := CompileScriptBytes("<s>", "var = ;", false); err == nil {
		t.Fatal("a syntax error was compiled")
	}
}

func TestCompiledScriptCorruption(t *testing.T) {
	t.Parallel()
	src := `var a = 1; function f(x) { return /a(b)/.test(x) ? "t" + x : [x, 2n]; } class C { #p = 1; get p() { return this.#p; } }`
	cs, err := CompileScriptBytes("<s>", src, false)
	if err != nil {
		t.Fatal(err)
	}
	data := cs.Bytes()
	for i := range data {
		for _, mask := range []byte{0x01, 0x80, 0xff} {
			bad := append([]byte(nil), data...)
			bad[i] ^= mask
			if _, err := ParseCompiledScript("<s>", src, false, bad); err == nil {
				t.Fatalf("flip of byte %d (mask %#x) was accepted", i, mask)
			}
			if i >= 48 {
				fixed := append([]byte(nil), bad...)
				fixChecksum(fixed)
				_, _ = decodeScript("<s>", src, false, true, fixed)
			}
		}
	}
	for n := 0; n < len(data); n += 7 {
		if _, err := ParseCompiledScript("<s>", src, false, data[:n]); err == nil {
			t.Fatalf("truncation to %d accepted", n)
		}
	}
}

func FuzzDecodeCompiledScript(f *testing.F) {
	for _, src := range codecScripts {
		if cs, err := CompileScriptBytes("<s>", src, false); err == nil {
			f.Add(cs.Bytes(), 0)
		}
	}
	f.Fuzz(func(t *testing.T, data []byte, which int) {
		src := codecScripts[0]
		if which > 0 && which < len(codecScripts) {
			src = codecScripts[which]
		}
		d := append([]byte(nil), data...)
		fixChecksum(d)
		fn, err := decodeScript("<s>", src, false, true, d)
		if err == nil && fn == nil {
			t.Fatal("nil script without error")
		}
	})
}

func TestScriptCodeStore(t *testing.T) {
	// Serial: installs a process-wide code store and resets the module cache.
	st := &memStore{m: map[string][]byte{}}
	SetCodeStore(st)
	defer SetCodeStore(nil)
	src := padScript(codecScripts[0])
	ResetModuleCache()
	rt := New()
	if _, err := rt.Eval(src); err != nil {
		t.Fatal(err)
	}
	rt.Close()
	if st.puts != 1 || len(st.m) != 1 {
		t.Fatalf("puts %d entries %d", st.puts, len(st.m))
	}
	// a new process: the memory cache is empty; the store serves it
	ResetModuleCache()
	st.puts = 0
	if got := runScriptOut(t, src); got != `[1,"x",[2,4,6],9,"object"]` {
		t.Fatalf("got %s", got)
	}
	if st.puts != 0 {
		t.Fatal("a store hit wrote again")
	}
	// a damaged entry is ignored: the script compiles and the entry is rewritten
	for k := range st.m {
		st.m[k] = st.m[k][:60]
	}
	ResetModuleCache()
	if got := runScriptOut(t, src); got != `[1,"x",[2,4,6],9,"object"]` || st.puts != 1 {
		t.Fatalf("damaged entry: %s puts %d", got, st.puts)
	}
	// a short script is never stored
	st.puts = 0
	rt = New()
	defer rt.Close()
	if _, err := rt.Eval("1 + 1"); err != nil || st.puts != 0 {
		t.Fatalf("short script: %v puts %d", err, st.puts)
	}
}
