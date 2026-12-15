package quickjs_test

import (
	"errors"
	"strings"
	"testing"

	quickjs "github.com/go-quickjs/go-quickjs"
)

// Named function types take the reflective path, plain ones the typed fast
// path: both must behave alike for every argument.
type (
	rS2S   func(string) string
	rS2SE  func(string) (string, error)
	rS     func(string)
	rS2B   func(string) bool
	rSS2S  func(string, string) string
	rSS2SE func(string, string) (string, error)
	rI2I   func(int) int
	rF2F   func(float64) float64
	r2S    func() string
	r2A    func() any
	r2AE   func() (any, error)
	r0     func()
	rV2S   func(...string) string
	rV     func(...string)
)

func TestHostTypedFuncsMatchReflective(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	s2s := func(a string) string { return "<" + a + ">" }
	s2se := func(a string) (string, error) {
		if a == "bad" {
			return "", boom
		}
		return a + a, nil
	}
	var sink []string
	s := func(a string) { sink = append(sink, a) }
	s2b := func(a string) bool { return len(a) > 2 }
	ss2s := func(a, b string) string { return a + "|" + b }
	ss2se := func(a, b string) (string, error) {
		if b == "bad" {
			return "", boom
		}
		return a + "|" + b, nil
	}
	i2i := func(i int) int { return i * 2 }
	f2f := func(f float64) float64 { return f / 2 }
	v2s := func(a ...string) string { return strings.Join(a, ",") + "#" }
	v := func(a ...string) { sink = append(sink, a...) }
	z2s := func() string { return "z" }
	z2a := func() any { return map[string]any{"k": []any{1.0, "x"}} }
	z2ae := func() (any, error) { return nil, boom }
	z := func() { sink = append(sink, "z") }

	fast, slow := quickjs.New(), quickjs.New()
	defer fast.Close()
	defer slow.Close()
	set := func(name string, plain, named any) {
		if err := fast.Set(name, plain); err != nil {
			t.Fatal(err)
		}
		if err := slow.Set(name, named); err != nil {
			t.Fatal(err)
		}
	}
	set("s2s", s2s, rS2S(s2s))
	set("s2se", s2se, rS2SE(s2se))
	set("s", s, rS(s))
	set("s2b", s2b, rS2B(s2b))
	set("ss2s", ss2s, rSS2S(ss2s))
	set("ss2se", ss2se, rSS2SE(ss2se))
	set("i2i", i2i, rI2I(i2i))
	set("f2f", f2f, rF2F(f2f))
	set("v2s", v2s, rV2S(v2s))
	set("v", v, rV(v))
	set("z2s", z2s, r2S(z2s))
	set("z2a", z2a, r2A(z2a))
	set("z2ae", z2ae, r2AE(z2ae))
	set("z", z, r0(z))

	cases := []string{
		`s2s("a")`, `s2s()`, `s2s(12.5)`, `s2s(null)`, `s2s({toString(){return "o"}})`, `s2s(Symbol())`, `s2s(1n)`,
		`s2se("a")`, `s2se("bad")`, `s2se()`,
		`s("q")`, `s()`, `s2b("abc")`, `s2b("a")`,
		`ss2s("a","b")`, `ss2s("a")`, `ss2s()`, `ss2s("a","b","c")`,
		`ss2se("a","b")`, `ss2se("a","bad")`,
		`i2i(4)`, `i2i("7")`, `i2i()`, `i2i(NaN)`, `i2i(Infinity)`, `i2i(2.9)`, `i2i(-2.9)`, `i2i(Symbol())`,
		`f2f(5)`, `f2f()`, `f2f("3")`, `f2f(NaN)`,
		`v2s()`, `v2s("a")`, `v2s("a",2,null)`, `v()`, `v("x","y")`,
		`z2s()`, `z2s(1,2)`, `JSON.stringify(z2a())`, `z2ae()`, `z()`,
		`s2s.length + "," + ss2s.length + "," + v2s.length + "," + z2s.length + "," + i2i.length`,
		`typeof s2s + typeof s2s.name`,
	}
	for _, c := range cases {
		script := `(function(){ try { var r = ` + c + `; return "ok:" + (typeof r) + ":" + (typeof r == "object" ? JSON.stringify(r) : String(r)); } catch (e) { return "err:" + e.name + ":" + e.message; } })()`
		a, aerr := fast.Eval(script)
		sink = nil
		b, berr := slow.Eval(script)
		if (aerr != nil) != (berr != nil) {
			t.Fatalf("%s: errors differ: %v / %v", c, aerr, berr)
		}
		if aerr == nil && a.String() != b.String() {
			t.Fatalf("%s: fast %q, reflective %q", c, a.String(), b.String())
		}
	}
}

func benchHost(b *testing.B, fn any) {
	rt := quickjs.New()
	defer rt.Close()
	_ = rt.Set("h", fn)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := rt.Eval(`for (var i = 0; i < 1000; i++) h("some text")`); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkHostStringFast(b *testing.B) {
	benchHost(b, func(s string) string { return s })
}

func BenchmarkHostStringReflect(b *testing.B) {
	benchHost(b, rS2S(func(s string) string { return s }))
}
