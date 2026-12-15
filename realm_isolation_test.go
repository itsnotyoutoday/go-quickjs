package quickjs_test

import (
	"testing"

	quickjs "github.com/go-quickjs/go-quickjs"
)

// Runtimes built one after another share no builtin state: a change to the
// builtins of one is not seen by another, and property order is the same.
func TestRuntimeBuiltinsIsolated(t *testing.T) {
	t.Parallel()
	a, b := quickjs.New(), quickjs.New()
	defer a.Close()
	defer b.Close()
	const keys = `Object.getOwnPropertyNames(Array.prototype).join() + "|" + Object.getOwnPropertyNames(Math).join() + "|" + Object.getOwnPropertyNames(globalThis).join()`
	before, err := b.Eval(keys)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Eval(`delete Array.prototype.map; Math.abs = 1; Object.defineProperty(Math, "extra", {value: 1}); globalThis.zz = 1; String.prototype.trim = null; Object.freeze(Object.prototype)`); err != nil {
		t.Fatal(err)
	}
	after, err := b.Eval(keys)
	if err != nil {
		t.Fatal(err)
	}
	if before.String() != after.String() {
		t.Fatal("another runtime's builtins changed the key list")
	}
	v, err := b.Eval(`typeof [].map + typeof Math.abs + typeof "x".trim + Object.isFrozen(Object.prototype) + ("zz" in globalThis) + ("extra" in Math)`)
	if err != nil {
		t.Fatal(err)
	}
	if v.String() != "functionfunctionfunctionfalsefalsefalse" {
		t.Fatalf("got %v", v)
	}
	c := quickjs.New()
	defer c.Close()
	if got, _ := c.Eval(keys); got.String() != before.String() {
		t.Fatal("a runtime made later differs")
	}
}
