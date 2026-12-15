package quickjs

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Feature modules: each sets globalThis.__out; the compiled-and-decoded run
// must observe what a direct compile does.
var codecModules = []string{
	`export const a = 1; export let b = "x"; export function f(n) { return n * 2 + a; }
	 globalThis.__out = [a, b, f(4)];`,
	`async function g(x) { await null; return x + 1; }
	 function* gen() { yield 1; yield* [2, 3]; return 4; }
	 async function* ag() { yield 1; yield 2; }
	 let out = [];
	 for (const v of gen()) out.push(v);
	 globalThis.__out = out; globalThis.__p = g(1).then(v => { globalThis.__out = [out, v]; });
	 export {};`,
	`class A { #p = 1; static s = 5; static #sp = 7; get v() { return this.#p; } set v(x) { this.#p = x; }
	   static { A.t = A.#sp + 1; } #m() { return 3; } m() { return this.#m() + this.#p; } }
	 class B extends A { constructor() { super(); this.q = super.m(); } }
	 const b = new B(); b.v = 10;
	 globalThis.__out = [A.s, A.t, b.v, b.q, b.m(), typeof A];`,
	"function tag(s, ...v) { return s.raw.join('|') + v.join(','); }\n globalThis.__out = [tag`a${1}b${2}\\n`, `x${1 + 1}y`, tag`\\unicode`];",
	`const re = [/(?<year>\d{4})-(?<m>\d\d)/u, /[\p{L}--[a-z]]/v, /a+?b*/gimsy, /\k<n>(?<n>x)/];
	 const m = "2024-05".match(re[0]);
	 globalThis.__out = [m.groups.year, m.groups.m, re[1].test("A"), re[1].test("a"), re[2].flags, re[3].exec("xx") !== null];`,
	`const big = 12345678901234567890n; globalThis.__out = [String(big * 2n), typeof big, 0x10n ** 3n + ""];`,
	`const r = eval("var q = 7; q + 1"); function f() { let z = 3; return eval("z * 2"); }
	 globalThis.__out = [r, f(), (0, eval)("1+1"), typeof q];`,
	`const x = await Promise.resolve(41); globalThis.__out = [x + 1];`,
	`import { K, helper } from "./util.js"; import * as ns from "./util.js"; import d from "./def.js";
	 export { K as KK }; export * from "./util.js"; export default function () { return 1; }
	 globalThis.__out = [K, helper("ab", 1), Object.keys(ns).sort(), d];`,
	`label: for (var i = 0; i < 5; i++) { switch (i) { case 1: continue label; case "s": break; case 3: break label; default: } }
	 const o = { a: 1, b: 2, ...{ c: 3 }, get g() { return 4; }, ["k" + 1]: 5, __proto__: { p: 6 } };
	 try { null.x; } catch ({ message }) { var msg = message.length > 0; } finally { var fin = 1; }
	 const { a, ...rest } = o; const [p, , q = 9, ...r] = [1, 2, undefined, 4, 5];
	 globalThis.__out = [i, o.g, o.k1, o.p, a, Object.keys(rest), msg, fin, p, q, r, o?.zz?.y, o.a ?? 0, 2 ** 10];`,
	`function f() { return arguments.length + Array.prototype.slice.call(arguments).join(); }
	 function g(a, b = a + 1, ...c) { return [a, b, c.length]; }
	 var h = (x) => x => x + this_is_undefined(); function this_is_undefined() { return typeof this; }
	 globalThis.__out = [f(1, 2, 3), g(1), g(1, 2, 3, 4), h(1)(2)];`,
	`using_test: { const sym = Symbol("s"); const o = { [sym]: 1 }; var t = Object.getOwnPropertySymbols(o).length; }
	 with_free: { } globalThis.__out = [t, new Date(0).getTime(), [1, 2, 3].map(v => v * 2), JSON.stringify({ a: [1, { b: 2 }] })];`,
}

func codecLoader(spec, ref string) (string, string, error) {
	switch spec {
	case "./util.js":
		return `export const K = 3; export function helper(s, i) { return s.length + i; }`, "util.js", nil
	case "./def.js":
		return `export default "dflt";`, "def.js", nil
	}
	return "", "", fmt.Errorf("no module %q", spec)
}

func runModuleOut(t *testing.T, src string, viaCompiled bool, cm *CompiledModule) string {
	t.Helper()
	ResetModuleCache()
	rt := New()
	defer rt.Close()
	rt.SetModuleLoader(codecLoader)
	var err error
	if viaCompiled {
		_, err = rt.EvalCompiledModule(cm, src)
	} else {
		_, err = rt.EvalModule("<m>", src)
	}
	if err != nil {
		return "ERR " + strings.SplitN(err.Error(), "\n", 2)[0]
	}
	v, err := rt.Eval("JSON.stringify(globalThis.__out)")
	if err != nil {
		return "ERR2 " + err.Error()
	}
	// let promise jobs run
	v2, _ := rt.Eval("JSON.stringify(globalThis.__out)")
	return v.String() + "|" + v2.String()
}

func TestCompiledModuleEquivalence(t *testing.T) {
	// Serial: resets the process-wide module cache between runs.
	for i, src := range codecModules {
		ResetModuleCache()
		cm, err := CompileModuleBytes("<m>", src, false)
		if err != nil {
			t.Fatalf("module %d: %v", i, err)
		}
		want := runModuleOut(t, src, false, nil)
		got := runModuleOut(t, src, true, cm)
		if want != got {
			t.Errorf("module %d: direct %s, compiled %s", i, want, got)
		}
		if strings.HasPrefix(want, "ERR") {
			t.Errorf("module %d: direct run failed: %s", i, want)
		}
		// decode(encode(x)) re-encodes to the same bytes
		mc, err := decodeModule("<m>", src, false, true, cm.Bytes())
		if err != nil {
			t.Fatalf("module %d decode: %v", i, err)
		}
		again, err := encodeModule("<m>", src, false, mc)
		if err != nil {
			t.Fatalf("module %d re-encode: %v", i, err)
		}
		if !bytes.Equal(again, cm.Bytes()) {
			t.Errorf("module %d: re-encoded file differs (%d vs %d bytes)", i, len(again), len(cm.Bytes()))
		}
	}
}

func TestCompiledModuleRejects(t *testing.T) {
	t.Parallel()
	src := codecModules[0]
	cm, err := CompileModuleBytes("<m>", src, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseCompiledModule("<m>", src+" ", false, cm.Bytes()); !errors.Is(err, ErrCompiledModule) {
		t.Errorf("other source: %v", err)
	}
	if _, err := ParseCompiledModule("<n>", src, false, cm.Bytes()); !errors.Is(err, ErrCompiledModule) {
		t.Errorf("other name: %v", err)
	}
	if _, err := ParseCompiledModule("<m>", src, true, cm.Bytes()); !errors.Is(err, ErrCompiledModule) {
		t.Errorf("other options: %v", err)
	}
	rt := New()
	defer rt.Close()
	if _, err := rt.EvalCompiledModule(cm, src+" "); err == nil {
		// cm itself verifies against its own source only
		t.Errorf("swapped source ran")
	}
}

// every byte of a small file flipped: an error, never a panic or a hang.
func TestCompiledModuleCorruption(t *testing.T) {
	t.Parallel()
	src := `export const a = 1; export function f(x) { return /a(b)/.test(x) ? "t" + x : [x, 2n]; } class C { #p = 1; get p() { return this.#p; } }`
	cm, err := CompileModuleBytes("<m>", src, false)
	if err != nil {
		t.Fatal(err)
	}
	data := cm.Bytes()
	for i := range data {
		for _, mask := range []byte{0x01, 0x80, 0xff} {
			bad := append([]byte(nil), data...)
			bad[i] ^= mask
			if _, err := ParseCompiledModule("<m>", src, false, bad); err == nil {
				t.Fatalf("flip of byte %d (mask %#x) was accepted", i, mask)
			}
			// with the checksum repaired the decoder itself is exercised: it may
			// accept (a changed flag), but must not panic.
			if i >= 48 {
				fixed := append([]byte(nil), bad...)
				fixChecksum(fixed)
				_, _ = decodeModule("<m>", src, false, true, fixed)
			}
		}
	}
	for n := 0; n < len(data); n += 7 {
		if _, err := ParseCompiledModule("<m>", src, false, data[:n]); err == nil {
			t.Fatalf("truncation to %d accepted", n)
		}
	}
}

func FuzzDecodeCompiledModule(f *testing.F) {
	for _, src := range codecModules[:6] {
		if cm, err := CompileModuleBytes("<m>", src, false); err == nil {
			f.Add(cm.Bytes(), 0)
		}
	}
	src0 := codecModules[0]
	f.Fuzz(func(t *testing.T, data []byte, which int) {
		src := codecModules[0]
		if which > 0 && which < 6 {
			src = codecModules[which]
		}
		_ = src0
		d := append([]byte(nil), data...)
		fixChecksum(d)
		mc, err := decodeModule("<m>", src, false, true, d)
		if err == nil && mc == nil {
			t.Fatal("nil module without error")
		}
	})
}

// the repo's own JS under testdata and test262 module files, when given,
// are compiled, serialized, decoded and re-serialized to the same bytes.
func TestCompiledModuleCorpus(t *testing.T) {
	// Serial: resets the process-wide module cache between files.
	var files []string
	if m, _ := filepath.Glob("testdata/*.js"); m != nil {
		files = append(files, m...)
	}
	if dir := os.Getenv("TEST262_DIR"); dir != "" {
		for _, sub := range []string{"language/module-code", "language/expressions/class", "built-ins/RegExp", "language/eval-code"} {
			filepath.WalkDir(filepath.Join(dir, "test", sub), func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() && strings.HasSuffix(p, ".js") && !strings.Contains(p, "_FIXTURE") {
					files = append(files, p)
				}
				return nil
			})
		}
	}
	var n, skipped, unsupported, failed int
	for _, p := range files {
		b, err := os.ReadFile(p)
		if err != nil || len(b) > 1<<20 {
			continue
		}
		src := string(b)
		ResetModuleCache()
		cm, err := CompileModuleBytes("<c>", src, false)
		if err != nil {
			if errors.Is(err, ErrCompiledModule) {
				unsupported++
			} else {
				skipped++ // does not parse as a module
			}
			continue
		}
		mc, err := decodeModule("<c>", src, false, true, cm.Bytes())
		if err != nil {
			failed++
			t.Errorf("%s: decode: %v", p, err)
			continue
		}
		again, err := encodeModule("<c>", src, false, mc)
		if err != nil || !bytes.Equal(again, cm.Bytes()) {
			failed++
			t.Errorf("%s: re-encode differs (%v)", p, err)
			continue
		}
		n++
	}
	t.Logf("corpus: %d files round-tripped, %d not modules, %d unsupported, %d failed", n, skipped, unsupported, failed)
}

type memStore struct {
	m          map[string][]byte
	gets, puts int
}

func (s *memStore) Get(k string) ([]byte, bool) { s.gets++; b, ok := s.m[k]; return b, ok }
func (s *memStore) Put(k string, b []byte)      { s.puts++; s.m[k] = b }

func TestCodeStore(t *testing.T) {
	// Serial: installs a process-wide code store and resets the module cache.
	st := &memStore{m: map[string][]byte{}}
	SetCodeStore(st)
	defer SetCodeStore(nil)
	src := codecModules[0]
	ResetModuleCache()
	rt := New()
	if _, err := rt.EvalModule("<s>", src); err != nil {
		t.Fatal(err)
	}
	rt.Close()
	if st.puts != 1 || len(st.m) != 1 {
		t.Fatalf("puts %d entries %d", st.puts, len(st.m))
	}
	// a new process: the memory cache is empty; the store serves it
	ResetModuleCache()
	st.puts = 0
	rt = New()
	defer rt.Close()
	if _, err := rt.EvalModule("<s>", src); err != nil {
		t.Fatal(err)
	}
	if st.puts != 0 {
		t.Fatalf("a store hit wrote again")
	}
	v, _ := rt.Eval("JSON.stringify(globalThis.__out)")
	if v.String() != "[1,\"x\",9]" {
		t.Fatalf("got %s", v.String())
	}
	// a damaged entry is ignored: the module compiles and the entry is rewritten
	for k := range st.m {
		st.m[k] = st.m[k][:60]
	}
	ResetModuleCache()
	rt2 := New()
	defer rt2.Close()
	if _, err := rt2.EvalModule("<s>", src); err != nil || st.puts != 1 {
		t.Fatalf("damaged entry: %v puts %d", err, st.puts)
	}
}
