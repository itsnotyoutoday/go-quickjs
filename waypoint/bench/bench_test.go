package waypointbench

import (
	"fmt"
	"strings"
	"testing"

	quickjs "github.com/go-quickjs/go-quickjs"
)

// prelude stands in for the host's prelude: a few hundred lines of helpers and
// classes that every runtime evaluates before a package loads.
func prelude() string {
	var b strings.Builder
	b.WriteString("var wpmu = {};\n")
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, `wpmu.api%[1]d = function api%[1]d(a, b) { const o = { a: a, b: b, n: %[1]d }; return JSON.stringify(o).length + (a | 0); };
`, i)
	}
	b.WriteString(`class Emitter { constructor() { this.h = new Map(); }
  on(n, f) { let l = this.h.get(n); if (!l) this.h.set(n, l = []); l.push(f); return () => { l.splice(l.indexOf(f), 1); }; }
  emit(n, ...a) { const l = this.h.get(n); if (l) for (const f of l.slice()) f(...a); } }
wpmu.events = new Emitter();
wpmu.triggers = { list: [], add(t) { t.re = new RegExp(t.pattern); this.list.push(t); } };
globalThis.__wpmu_fire = function (i, s) { const t = wpmu.triggers.list[i]; const m = t.re.exec(s); if (m) t.fn(m); return !!m; };
`)
	return b.String()
}

// pkgModule is a ~1500-line ES module with imports and exports, like a package.
func pkgModule() string {
	var b strings.Builder
	b.WriteString("import { cairn, version } from \"cairn\";\nimport { helper, K } from \"./util.js\";\n")
	b.WriteString("export const state = { count: 0, names: [] };\n")
	for i := 0; i < 150; i++ {
		fmt.Fprintf(&b, `// section %[1]d
export function handler%[1]d(line, ctx = {}) {
  const parts = line.split(" ");
  let total = %[1]d;
  for (let i = 0; i < parts.length; i++) {
    if (parts[i].startsWith("x")) total += parts[i].length * K;
    else total += helper(parts[i], i);
  }
  state.count++;
  return { id: %[1]d, total, text: "item" + total, tags: [parts[0], ctx.tag ?? "none"] };
}
class Widget%[1]d { #v = %[1]d; constructor(n) { this.n = n; }
  get value() { return this.#v + this.n; }
  render() { return ` + "`<w%[1]d ${this.n}>${this.value}</w%[1]d>`" + `; } }
export const make%[1]d = (n) => new Widget%[1]d(n);
`, i)
	}
	b.WriteString("export function start() { cairn.log(\"started \" + version); return state.count; }\n")
	return b.String()
}

const utilModule = `export const K = 3;
export function helper(s, i) { return s.length + i; }
`
const cairnModule = `export const version = "1.0";
export const cairn = { log(s) { return s; } };
`

func loader(specifier, referrer string) (string, string, error) {
	switch specifier {
	case "cairn":
		return cairnModule, "cairn", nil
	case "./util.js":
		return utilModule, "util.js", nil
	}
	return "", "", fmt.Errorf("no module %q", specifier)
}

// BenchmarkNewRuntime is runtime creation and close alone.
func BenchmarkNewRuntime(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		quickjs.New().Close()
	}
}

// BenchmarkLoadPackage is the whole per-package load: a new runtime, the
// prelude, host functions, and the module with its imports parsed and run.
func BenchmarkLoadPackage(b *testing.B) {
	pre, mod := prelude(), pkgModule()
	b.ReportAllocs()
	for b.Loop() {
		rt := quickjs.New()
		rt.SetModuleLoader(loader)
		_ = rt.Set("hostLog", func(args ...any) (any, error) { return nil, nil })
		if _, err := rt.Eval(pre); err != nil {
			b.Fatal(err)
		}
		if _, err := rt.EvalModule("<pkg>", mod); err != nil {
			b.Fatal(err)
		}
		rt.Close()
	}
}

// BenchmarkLoadModuleOnly is the module's parse, compile and run in a runtime
// created outside the loop (isolates compiler cost from runtime creation).
func BenchmarkLoadModuleOnly(b *testing.B) {
	mod := pkgModule()
	rt := quickjs.New()
	defer rt.Close()
	rt.SetModuleLoader(loader)
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		if _, err := rt.EvalModule(fmt.Sprintf("<pkg%d>", i), mod); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkHandlerCall is a small call from Go into a JS handler per line,
// with a string argument and a string result (JSON-ish text).
func BenchmarkHandlerCall(b *testing.B) {
	rt := quickjs.New()
	defer rt.Close()
	if _, err := rt.Eval(`function onLine(line) { const i = line.indexOf(":"); return i < 0 ? "" : line.slice(0, i) + "|" + line.length; }`); err != nil {
		b.Fatal(err)
	}
	f, err := rt.Get("onLine")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := f.Call("Alice pages you: hello there"); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkTriggerFire is the host's trigger path: Go calls a JS dispatcher with
// a line, a regex matches, a closure runs and calls a Go host function.
func BenchmarkTriggerFire(b *testing.B) {
	rt := quickjs.New()
	defer rt.Close()
	n := 0
	_ = rt.Set("hostRaise", func(args ...any) (any, error) { n++; return nil, nil })
	if _, err := rt.Eval(prelude() + `wpmu.triggers.add({ pattern: "^You hit (?<who>\\w+) for (\\d+)", fn: (m) => { hostRaise("hit", m.groups.who, m[2]); } });`); err != nil {
		b.Fatal(err)
	}
	fire, err := rt.Get("__wpmu_fire")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := fire.Call(0, "You hit orc for 12 damage"); err != nil {
			b.Fatal(err)
		}
	}
	if n == 0 {
		b.Fatal("never fired")
	}
}

// BenchmarkHostCalls100k is 100,000 calls from JS into a Go function with simple
// values, one op = all 100,000.
func BenchmarkHostCalls100k(b *testing.B) {
	rt := quickjs.New()
	defer rt.Close()
	_ = rt.Set("hostAdd", func(args ...any) (any, error) { return args[0], nil })
	_ = rt.Set("hostJSON", func(args ...any) (any, error) { return args[0], nil })
	if _, err := rt.Eval(`function run() { let s = 0; for (let i = 0; i < 100000; i++) s += hostAdd(i, "x"); return s; }
function runJSON() { let s = 0; for (let i = 0; i < 100000; i++) s += hostJSON('{"a":' + i + '}').length; return s; }`); err != nil {
		b.Fatal(err)
	}
	for _, name := range []string{"run", "runJSON"} {
		f, _ := rt.Get(name)
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := f.Call(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// suite is the pure-JS side: the same cases as the engine comparison suite.
var suite = map[string]string{
	"fib27":    `function fib(n) { return n < 2 ? n : fib(n - 1) + fib(n - 2); } return fib(27);`,
	"loop5m":   `let s = 0; for (let i = 0; i < 5000000; i++) s += i % 7; return s;`,
	"strings":  `let a = []; for (let i = 0; i < 100000; i++) a.push('line ' + i + ' of text'); const j = a.join('\n'); return j.split('\n').length + j.length;`,
	"regex":    `const t = 'You paged Bob with: hello there 12345 and Alice pages you: yo. '.repeat(400); let n = 0; for (let i = 0; i < 30; i++) { n += (t.match(/\b[A-Z][a-z]+ pages you: \w+/g) || []).length; n += t.replace(/\d+/g, '#').length; } return n;`,
	"json":     `const o = {}; for (let i = 0; i < 2000; i++) o['k' + i] = { a: i, b: 'x' + i, c: [i, i + 1, i + 2] }; let n = 0; for (let i = 0; i < 30; i++) n += JSON.parse(JSON.stringify(o)).k7.a + JSON.stringify(o).length; return n;`,
	"arrays":   `const a = Array.from({ length: 200000 }, (_, i) => i); let n = 0; for (let k = 0; k < 5; k++) n += a.map((x) => x * 2).filter((x) => x % 3 == 0).reduce((s, x) => s + x, 0); return n;`,
	"closures": `const make = (k) => (x) => x + k; const f = make(3); let s = 0; for (let i = 0; i < 1000000; i++) s = f(s) & 0xffff; return s;`,
	"triggers": `const pats = []; for (let i = 0; i < 40; i++) pats.push(new RegExp('^You (?:hit|miss) the ' + 'monster' + i + ' for (\\d+) damage')); pats.push(/pages you: (.*)$/);
    let hits = 0; for (let i = 0; i < 20000; i++) { const line = (i % 50 == 0) ? 'Alice pages you: hi ' + i : 'The room is quiet number ' + i; for (const p of pats) if (p.test(line)) hits++; } return hits;`,
	// 2,000 objects through JSON, plus a handler per line over 20,000 lines
	"json2000": `const arr = []; for (let i = 0; i < 2000; i++) arr.push({ id: i, name: 'n' + i, tags: ['a', 'b'], pos: { x: i, y: -i } }); const s = JSON.stringify(arr); return JSON.parse(s).length + s.length;`,
	"handlers": `function h(l) { const i = l.indexOf(' '); return { w: l.slice(0, i), n: l.length }; } let t = 0; for (let i = 0; i < 20000; i++) t += h('word ' + i + ' of a line').n; return t;`,
}

func BenchmarkSuite(b *testing.B) {
	for name, body := range suite {
		b.Run(name, func(b *testing.B) {
			rt := quickjs.New()
			defer rt.Close()
			if _, err := rt.Eval("function f() {" + body + "}"); err != nil {
				b.Fatal(err)
			}
			f, _ := rt.Get("f")
			b.ReportAllocs()
			for b.Loop() {
				if _, err := f.Call(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
