package quickjs_test

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	quickjs "github.com/go-quickjs/go-quickjs"
)

const cachedModSrc = `import { k } from "dep";
export let count = 0;
export const cell = { hits: 0 };
export function bump(n) { count += n; cell.hits++; return count * k; }
class Box { #v = 1; get v() { return this.#v; } static make() { return new Box(); } }
export function boxed() { return Box.make().v + k; }
export function fail() { throw new Error("boom"); }
for (let i = 0; i < 50; i++) bump(1);
`

func newCachedModRuntime(t testing.TB, k int) *quickjs.Runtime {
	rt := quickjs.New()
	rt.SetModuleLoader(func(spec, ref string) (string, string, error) {
		return fmt.Sprintf("export const k = %d;", k), "dep", nil
	})
	return rt
}

// One compiled module runs in many runtimes at once, each with its own state
// and its own imports, as if each had compiled the source itself.
func TestModuleCacheSharedAcrossRuntimes(t *testing.T) {
	t.Parallel()
	quickjs.ResetModuleCache()
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := 0; round < 20; round++ {
				k := g + 2
				rt := newCachedModRuntime(t, k)
				ns, err := rt.EvalModule("pkg", cachedModSrc)
				if err != nil {
					t.Errorf("EvalModule: %v", err)
					rt.Close()
					return
				}
				bump, _ := ns.Get("bump")
				v, err := bump.Call(2)
				if err != nil {
					t.Errorf("bump: %v", err)
				}
				if got, want := int(v.Float()), 52*k; got != want {
					t.Errorf("bump = %d, want %d (state leaked between runtimes?)", got, want)
				}
				boxed, _ := ns.Get("boxed")
				if v, err := boxed.Call(); err != nil || int(v.Float()) != 1+k {
					t.Errorf("boxed = %v, %v", v, err)
				}
				cell, _ := ns.Get("cell")
				if h, _ := cell.Get("hits"); int(h.Float()) != 51 {
					t.Errorf("hits = %v, want 51", h)
				}
				fail, _ := ns.Get("fail")
				if _, err := fail.Call(); !stackHas(err, "pkg") {
					t.Errorf("stack of a cached module lost its name: %v", err)
				}
				rt.Close()
			}
		}()
	}
	wg.Wait()
}

// The name is part of the compiled code, so another name is another compile,
// and a syntax error is reported every time, never cached.
func TestModuleCacheNamesAndErrors(t *testing.T) {
	t.Parallel()
	quickjs.ResetModuleCache()
	for _, name := range []string{"a", "b", "a"} {
		rt := newCachedModRuntime(t, 1)
		ns, err := rt.EvalModule(name, cachedModSrc)
		if err != nil {
			t.Fatal(err)
		}
		fail, _ := ns.Get("fail")
		if _, err := fail.Call(); !stackHas(err, name+":") {
			t.Errorf("module %s: error %v does not name it", name, err)
		}
		rt.Close()
	}
	var first string
	for i := 0; i < 2; i++ {
		rt := quickjs.New()
		_, err := rt.EvalModule("bad", "export const = ;")
		if err == nil {
			t.Fatal("no syntax error")
		}
		if i == 0 {
			first = err.Error()
		} else if err.Error() != first {
			t.Errorf("second error %q != first %q", err, first)
		}
		if err := rt.CheckModuleSyntax("export const = ;"); err == nil {
			t.Error("CheckModuleSyntax accepted bad source")
		}
		rt.Close()
	}
	rt := quickjs.New()
	defer rt.Close()
	if err := rt.PrecompileModule("pre", "export const x = 1;"); err != nil {
		t.Fatal(err)
	}
	if err := rt.PrecompileModule("pre", "export const = 1;"); err == nil {
		t.Fatal("PrecompileModule accepted bad source")
	}
	if _, err := rt.EvalModule("pre", "export const x = 1;"); err != nil {
		t.Fatal(err)
	}
}

func stackHas(err error, s string) bool {
	var e *quickjs.Error
	return errors.As(err, &e) && strings.Contains(e.Stack(), s)
}

// A long script evaluated in many runtimes is compiled once; each runtime
// keeps its own globals, and an error still names the script.
func TestScriptCacheSharedAcrossRuntimes(t *testing.T) {
	t.Parallel()
	quickjs.ResetModuleCache()
	src := "var counter = 0; var table = {}; function tick(n) { counter += n; table[n] = counter; return counter; }\n" +
		strings.Repeat("// padding to pass the cache's size floor\n", 20) +
		"function boom() { throw new RangeError('x'); }\ntick(1);\n"
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := 0; round < 20; round++ {
				rt := quickjs.New()
				if _, err := rt.EvalFile("prelude.js", src); err != nil {
					t.Error(err)
				}
				v, err := rt.Eval("tick(" + fmt.Sprint(g+1) + ")")
				if err != nil || int(v.Float()) != 1+g+1 {
					t.Errorf("tick = %v, %v (globals shared between runtimes?)", v, err)
				}
				_, err = rt.Eval("boom()")
				if !stackHas(err, "prelude.js") {
					t.Errorf("stack lost the script's name: %v", err)
				}
				rt.Close()
			}
		}()
	}
	wg.Wait()
}
