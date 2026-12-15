# WaypointMU fork of go-quickjs

Private tuning fork of github.com/go-quickjs/go-quickjs (MIT; LICENSE and NOTICE are unchanged).
Upstream base commit: `b22b75c9`. Work lives on branch `waypoint`. Purpose: make the engine fast for
WaypointMU's use, in this order: package load (runtime creation, prelude, ES module parse/compile,
module loader), trigger/handler calls from Go, JS-to-Go host calls, runtime startup, and the js/wasm build.
Speed is the priority; size is secondary and never traded for speed. JIT stays off (no `quickjs_jit` tag).

Benchmarks: `waypoint/bench/` (README there; `run.sh native|wasm|core`). Numbers below are medians of
5 runs (wasm: 3) on an Apple M4 whose load was shared (load average 5-11), so single numbers move
10-30%; only large effects are trusted. Raw files are in `waypoint/bench/results/`.

## Change log

| commit | change | measured effect (native, median) |
|---|---|---|
| base harness | benchmark set + baselines | - |
| `marshal.go` | host functions of shape `func(...any) (any, error)` skip reflection (`wrapAnyFunc`) | 100k host calls 64.7 ms -> 8.4 ms (-87%; 1.0M -> 0.3M allocs, 24 MB -> 5.6 MB); with a string result of JSON text 50 -> 17 ms; trigger fire (Go -> JS -> Go) 1125 -> 616 ns, 16 -> 8 allocs; WaypointMU `BenchmarkTriggerLine` 13.4 -> 12.7 us (-6%, 136 -> 122 allocs). wasm: 100k host calls 306 ms -> 69 ms (-78%), trigger 8.8 -> 4.8 us |

Guard after the change: `go vet ./...` clean, `gofmt -l` clean, `go test ./... -short` passes (one repo
convention test asked for `t.Parallel`, fixed), new differential test `hostanyfunc_test.go`.
test262: no local checkout exists (searched under the home and temp areas), nothing downloaded, so
`conformance` skips; the change touches only the Go-to-JS call boundary, covered by the repo's own tests.

## Ranked hotspots (CPU and allocation profiles, pure-fork benches)

Package load (`BenchmarkLoadPackage`, 5 ms, 5.1 MB, 36.8k allocs; runtime creation alone is 0.15-0.2 ms, 311 KB, 2118 allocs):
1. GC and heap growth: `runtime.madvise` via `mheap.allocSpan`/`sysUsed` ~23% of CPU and GC mark workers ~16%. Each load allocates ~5 MB and the heap is re-grown and returned each time. Worth fixing with GOGC (below) or a runtime pool.
2. Parse + compile of the module, ~20% (`internal/parser.parseStatement`/`parseClass`, `internal/compiler.CompileModule`, `Runtime.compileAndRegisterModule`).
3. Allocation by bytes during load: `regcomp.NewRecord` 8%, `compiler.newCompiler` 6%, `vm.(*Runtime).prepareIn` 5.4%, `vm.NewString` 4.9%, parser AST slabs (`parser.slab.alloc`) ~8% across node kinds, `vm.newScriptFuncObject` 2.8%, `vm.newPropCaches` 2.6%.
Runtime creation (`vm.New`), by bytes: `newSlabFuncObject` 35% (every builtin function object), `newUniqueShape` 23% (and 33% of all objects), `Object.reserveProps` 7%, `slotTable.init` 6%, `Object.shapeAdded` 13% of objects, `initDateBuiltins` 7.6%, `newRealm` 2.6%.
Host calls (before the fix): `reflect.Value.call` 48% of CPU, `reflect.New`/`unsafe_New` 42% of allocations, `naturalAt` 16%, `reflect.MakeSlice` 21%: all in `marshal.go:wrapGoFunc`. Now ~3 allocs per call.
Handler/trigger calls: 270 ns and 3 allocs per Go -> JS call (`Value.Call` -> `vm.Runtime.Call`); the core's 12.7 us per trigger line is mostly the host layer (122 allocs), not the engine.

## GC guidance (measured, `BenchmarkLoadPackage`/`NewRuntime`, GOMEMLIMIT=1GiB)

| GOGC | LoadPackage | NewRuntime |
|---|---|---|
| 100 (default) | 4.96 ms | 151 us |
| 200 | 4.69 ms (-5%) | 138 us (-9%) |
| 400 | 4.61 ms (-7%) | 133 us (-12%) |
| off | 4.52 ms (-9%) | 157 us |

Recommendation: GOGC=200-400 with a GOMEMLIMIT matching the host's budget (a load allocates ~5 MB, so the
default heap target of 2x live is hit constantly in a small process).

## Tried, not adopted

- PGO (`default.pgo` merged from load, trigger, host, handler and suite profiles, built with `-pgo=<file>`): A/B of two test binaries, 4 interleaved runs each, on a machine at load average 11: LoadPackage +3%, TriggerFire -21%, handlers -17%, json2000 -8%, others within noise (+-4%), noise up to +-100%. Not proven beyond noise, so no profile is committed; re-test on a quiet machine. A consumer enables it with `default.pgo` in its main package directory.

## Final table (native, medians; before -> after)

See `waypoint/bench/results/00-baseline-*.txt` and `10-after-hostcall-*.txt`. Summary: host calls -87%, trigger
fire -45%, everything else within noise (suite: fib27 17.0 -> 17.1 ms, loop5m 44 -> 44, strings 21 -> 21,
regex 3.6 -> 3.7, json 52 -> 45 (noisy), closures 16.9 -> 17.0, triggers 20.4 -> 20.6; LoadLCARS 14.4 -> 14.6 ms).
wasm (3 runs): NewRuntime 1.17 ms, handler call 1.9 us, host calls 306 -> 69 ms, trigger 8.8 -> 4.8 us; wasm is
5-9x slower than native across the board, and package load is 36-50 ms (very noisy).

## Next stage (bigger changes)

1. Runtime creation: build builtin shapes and function objects once per process and share them across runtimes (copy-on-write), or create function objects/properties lazily on first access (Date, TypedArray, Intl, Temporal tables). Creation is 2118 allocs and a third of load-time garbage.
2. Module load: pool parser slabs, compiler state and regexp records (`sync.Pool`); intern atoms; a bytecode cache keyed by source hash removes parse+compile (~25% of load) entirely.
3. wasm: host calls and package load are the worst gaps; profile the wasm build (portable dispatch table, bounds checks, GC) with `GOOS=js GOARCH=wasm` under node.
4. Host call boundary beyond `func(...any)`: typed fast paths (`func(string) string`, `func(string) (string, error)`), which still go through reflection.

## Stage 2 (branch `waypoint-runtime`): runtime creation and call boundary

| change | measured (native unless noted) |
|---|---|
| realm build cuts unique shapes from a slab, key arrays sized up front (`vm_shape.go`) | NewRuntime allocs 2118 -> 1288 (-39%); min time -23%, median -9% (noisy); wasm NewRuntime median 1.44 -> 1.10 ms (-24%); LoadLCARS allocs 49450 -> 48620 |
| typed host fast paths (`marshal.go wrapTypedFunc`) | 1000 calls of func(string) string: 465 -> 126 us (-73%), allocs per call 4 -> 1 |

Tried, not adopted: a stack array for `Value.Call` args (the slice escapes through `Runtime.Call`, so no gain).
Not done: sharing shapes/functions between runtimes (atoms and shape trees are per-runtime; needs a global atom table first), lazy Intl/Temporal/Date.
Timings on a machine at load average 8-11 are noisy: trust allocation counts and minimums.

## Stage 2: package load (branch `waypoint-load`)

| change | measured (native medians of 5; machine shared, noise +-20%) |
|---|---|
| `modcache.go`: process-wide cache of compiled modules (key name+source+quirks), `PrecompileModule`, `CheckModuleSyntax` reuses it; per-runtime host-compiler symbol (fixes a data race between runtimes loading modules concurrently) | `BenchmarkLoadPackage` 5.06 ms, 5.07 MB, 36.8k allocs -> 0.93 ms, 1.87 MB, 16.8k; core `BenchmarkLoadLCARS` 9.8 ms, 8.4 MB, 49.4k -> 7.3 ms, 4.2 MB, 27.9k |
| long scripts (>= 512 B) evaluated by `Eval`/`EvalFile` share compiled code the same way (the host prelude) | `BenchmarkLoadPackage` 0.54 ms, 1.59 MB, 15.3k allocs; core `BenchmarkLoadLCARS` 2.4 ms, 3.2 MB, 23.4k allocs (-76% time, -62% bytes, -53% allocs); wasm `LoadPackage` 36-50 ms -> 3.7 ms |

A cold load (first time a source is seen) is unchanged: the cache removes parse+compile for every later load in the process.
The cache is bounded (256 entries, 64 MiB of source); `BenchmarkLoadModuleOnly` uses a new module name per iteration, so it measures cold compiles.
Core adapter: `Compile` calls `CheckModuleSyntax(src)` and `RunModule` compiles again under another name, so the first load of a package compiles twice. Suggested: call `rt.PrecompileModule(name, src)` in `Compile` (same name that `RunModule` uses) so the second compile is a cache hit.
Tests: `modcache_test.go` (two runtimes concurrently under `-race`, name and error behaviour); `quickjs.ResetModuleCache` (test-only) keeps the tree-count tests honest.

## Stage 3b (branch `waypoint-pool`): cold package load, allocation volume

Cold = first time a (name, source) pair is seen in a process (`BenchmarkLoadModuleOnly` uses a new module name per
iteration). Fixed-iteration runs (`-benchtime 400x`), base and new binaries interleaved, 5 runs each, machine shared.

| change | measured (native) |
|---|---|
| ASCII fast path for the namespace name sort (`namespaceNames` built two `*String` per comparison), lazy `Record.Funcs` map, presized module declaration maps | LoadModuleOnly allocs 32.4k -> 26.4k (-19%), B/op 4.01 -> 3.67 MB (-8.5%), median 2.87 -> 2.67 ms (min 2.62 -> 2.55) |
| closure template and its shared code in one allocation (`prepareIn`) | allocs 26.4k -> 25.5k; time within noise |
| cold LoadLCARS (core mode, fresh process, 1 iteration, 6 runs) | allocs 22.65k -> 21.70k (-4%), B/op 3.28 MB unchanged (one-time stack 4 MB and runtime creation dominate), 2.7 -> 2.7 ms median (noise +-20%) |
| js/wasm LoadModuleOnly (3 runs, very noisy) | allocs 33.1k -> 26.2k, B/op 4.17 -> 3.83 MB, median 34.5 -> 25.1 ms (noise +-40%) |

Findings that bound what is left:
- The parser already builds its AST in geometric slabs, the compiler already pools its scratch state, so "pool the slabs" has
  little left to give. The AST and each function's `regcomp.Record` are kept alive on purpose: register code is compiled at the
  function's first call (`regcomp.Later(fn, compiled, rec)`), so they cannot be reused or released after the load. `Record` is 208
  bytes plus 24 bytes per identifier occurrence (`slots`), about 9% of cold-load bytes; shrinking it needs a redesign of `identSlot`.
- `bytecode.Function` (7-8% of bytes) and the per-runtime templates (`prepareIn`, `newPropCaches`, `newScriptFuncObject`) are retained
  structures; the first is off limits to this stage, the second could allocate `ic` lazily at a template's first call (touches the
  interpreter's hot path, not done).
- Lazy function parsing was not attempted: a closure's upvalue capture and the register `Record` need the body's identifier
  resolution, so skipping a body means a preparse that tracks free variables and every early error (V8's preparser is thousands of
  lines); with the one-hour limit it was judged not safe to promise identical syntax errors, so every function stays eager.
- GC mark and heap growth (madvise) are about 50% of cold-load CPU on background threads and follow bytes allocated and retained.

## Stage 3a: compiled-code serializer (branch `waypoint-il`)

A compiled module saved as bytes (`CompileModuleBytes`) and loaded without parsing or compiling
(`ParseCompiledModule`, `Runtime.EvalCompiledModule`, `CompiledModule.Prepare`), plus a process-wide
`CodeStore{Get,Put}` hook (`SetCodeStore`) consulted after the in-memory cache and before compiling. Format:
`docs/compiled-format.md`. Code: `internal/bytecode/codec*.go`, `compiled.go`; hook in `modcache.go`.

Package module of waypoint/bench (86.5 KB source, ~450 functions), medians of 5 (native) / 3 (wasm):

| path | native | wasm |
|---|---|---|
| cold parse + compile (lazy: only top-level register code) | 1.81 ms, 2.8 MB, 19.4k allocs | 15.4 ms |
| decode, everything eager (`Verify`) | 0.59 ms (3.1x faster), 1.77 MB, 10.0k allocs | 2.7 ms (5.7x) |
| decode, lazy per-function register code (the load path) | 0.25 ms (7.3x), 0.83 MB, 3.5k allocs | 1.25 ms (12x) |
| in-memory cache hit | 2.4 us | 23 us |

File size: 234 KB raw (2.7x the source), 31 KB deflated. Writing the file compiles every function (the
register code is lazy otherwise), which costs about as much as the cold compile again: done once per package
version, when the store has no entry.

Safety: header (magic, version, engine fingerprint of the layouts and op tables, source hash, options hash,
length, CRC-32C); bounds-checked decoder, counts capped by the input size, no `unsafe`; all bytes of a small file
flipped three ways and truncated at every 7th length: always an error, never a panic or hang; the same flips
with the checksum repaired reach the decoder without panics; `FuzzDecodeCompiledModule` ran 150 s (about 4M
execs, 64 interesting inputs, no failure). Equivalence: 12 feature modules (classes with private members,
generators, async, tagged templates, regexps with named groups, unicode sets, BigInt, direct eval, top-level
await, import/export/star, destructuring, labels) give identical results compiled and decoded, and
decode(encode(x)) re-encodes to identical bytes for those and for 5780 test262 and testdata files
(language/module-code, language/expressions/class, built-ins/RegExp, language/eval-code, as modules; 1198 do not
parse as modules).

Not done: scripts and eval code (only modules), typed/asm.js code and debugger code (fall back to compiling), a
lazily decoded line table, test262 run-and-compare through the conformance runner (only the round-trip corpus
and the feature modules were compared by running), the core's `BenchmarkLoadLCARS` with a store (needs the
adapter change below). The first decode of a damaged blob whose checksum was repaired fails when the function
first runs, not at load.

## Stage 4 (branch `waypoint-rt`): runtime creation and persisted scripts

Native, Apple M4, machine quiet (load 2), medians of 3-5.

| change | measured |
|---|---|
| a realm build cuts property tables (`reserveProps`) and grown key tables (`shapeAdded`) from per-tree slabs (`vm_object.go cutVals`, `vm_shape.go cutKeys`; cleared when the build ends) | `NewRuntime` 108 -> 85 us (-21%), 1288 -> 996 allocs (-23%); wasm `NewRuntime` about 0.69 ms (1.10 ms in stage 2) |
| compiled scripts: `CompileScriptBytes`, `ParseCompiledScript`, `CompiledScript.Prepare/Verify`, `ScriptCodeStoreKey`; `Eval`/`EvalFile` of a script of 512 bytes or more consult the `CodeStore` after the memory cache and write it after compiling | 64 KB prelude realm start in a fresh process (`BenchmarkScriptRealmStart`): compile 2.65 ms, 4.3 MB, 28.2k allocs -> filled store 0.46 ms (-83%), 1.7 MB, 6.3k allocs |

Container: same header as a module's; the options hash has kind `script`, so a module file is no script's (tests both ways).
Tests: `compiledscript_test.go` (equivalence on 5 feature scripts, header rejects, every byte flipped three ways and truncation,
store hit/miss/damaged entry, short script never stored), `FuzzDecodeCompiledScript` ran 65 s (2.07M execs, no failure).

Not done, and why:
- Growing the interpreter stack on demand: the 4 MB initial stack (256K slots) costs a host that never closes its runtimes 400 us and 4.5 MB per
  runtime (`BenchmarkNewRuntimeNoClose`; with `Close`, `ReleaseClosed` pools it and the cost is 85 us). The interpreter, the register
  frames and the native paths hold 70+ interior pointers and slices into `Runtime.stack` across nested calls, so moving it on growth is
  unsafe without a redesign of the frame addressing; left alone.
- Lazy Date, DataView, TypedArray tables: not attempted (they are intrinsics many internal paths read directly: `proto.date`, serialize,
  `registerIntrinsics`); each saves 120-145 allocs but needs an `ensure` at every internal reader.
- A process-wide atom table already exists as a published base (`atoms.publish`); a shared immutable builtin-shape snapshot was not attempted.

## Stage 4c (branch `waypoint-interp`): interpreter, regexp, string and JSON hot paths

Result: profiled first; no change cleared the bar (more than 3% on a target workload beyond noise, behaviour identical), so no
code changed. The hot paths were already tuned to the point where what is left is GC and the dispatch loop itself.

Medians of 3 (native, arm64) and 2 (wasm under node), `waypoint/bench` suite cases:

| case | native | wasm | native allocs/op |
|---|---|---|---|
| HandlerCall (Go to JS) | 139 ns | 1.2 us | 3 |
| TriggerFire | 335 ns | 3.2 us | 8 |
| triggers (41 patterns x 20,000 lines) | 10.9 ms | 217 ms | 40.1k |
| regex | 1.98 ms | 13.1 ms | 153 |
| handlers (20,000) | 2.49 ms | 22.9 ms | 60k |
| strings | 13.3 ms | 110 ms | 200k |
| json2000 | 1.10 ms | 8.4 ms | 17.2k |
| json | 24.5 ms | not run | 131k |

Profiling: native with `-cpuprofile` / `-memprofile`; wasm with `NODE_OPTIONS="--cpu-prof --cpu-prof-dir=<dir>"` on
`go_js_wasm_exec ./bench.wasm -test.bench ...` (Go function names survive in the wasm name section; sum self time per function
from the `.cpuprofile` JSON). Ranked hotspots:

1. wasm `triggers`: `vm.(*Runtime).runReg` 13.5%, `regIterNext` 10.9%, `regexpLeaf.matchOf` 10.6%, `regNative` 9.5%,
   `regexpLeaf.check` 8.3%, `regexpLeaf.match` 7.7%, `rhCallW` 6.7%, `rhGetMethodW` 5.4%, `execIsBuiltin` 3.4%,
   `regexp.MissesASCII` 2.7%, `propsIntact` 2.4%. About 260 ns per `p.test(line)` iteration; the regexp match itself (prefilter
   `MissesASCII`) is under 5%: the cost is dispatch and the call/check chain around it. Native runs the same loop in the
   arm64 assembly handlers (`regNativeHandlers`, 70% flat), 13 ns per iteration.
2. wasm `strings`, `json2000`, `handlers`: Go GC (`typePointers.next`, `scanObject`, `tryDeferToSpanScan`) 25-40%; then
   `runReg` 7-14%, `joinShort` 3%, `jsonEncoder.writeLayout` 4%, `jsonParser.parseObject` 3%. Native: `runtime.madvise` and
   scheduler waits dominate the strings and JSON profiles (GC background work), the engine's own share is `writeLayout`,
   `parseObject`, `stringSplit`, `joinShort`.
3. Allocation volume (alloc_space): strings: `strings.Builder.WriteString` 27%, `stringSplit` 23%, `newStringBytes` 20%,
   `growElems` 14%, `String.Substring` 12%; handlers: `newStringBytes` 41%, `newLiteralPair` 33%, `Substring` 25%; json:
   `MakeNoZero` 27%, `newArrayStorage` 22%, `newShapedLiteral` 14%, `jsonParser.newString` 9%. Each is one allocation per
   produced value (string header with inline bytes, literal with inline slots): no redundant allocation was found.
4. wasm `regex` (global match and replace over a 28 KB subject): `matcherASCII.run` 36%, `skipUnitsASCII` 24%.

Tried and dropped: a 128-entry byte table in `firstUnits` for `skipUnitsASCII`'s generic loop (one byte load instead of the bit
test): no change on wasm `regex` in 4 interleaved pairs (12.6/13.0, 18.2/19.3, 19.1/17.2, 17.5/17.2 ms), reverted.

Not done, and why: dropping the second validation of `regexpLeaf.matchOf` after `check` passed in `regNative` (about 10 loads
of a 260 ns wasm iteration, under the 3% bar and not measurable on a shared machine); tuning GC (`GOGC`, a host choice, not
the engine's).
