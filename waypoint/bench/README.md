# WaypointMU benchmark set

Workloads in WaypointMU's order of importance: package load (runtime creation, prelude,
ES module parse/compile with imports), trigger/handler calls from Go, JS-to-Go host calls,
runtime startup, plus the pure-JS suite (fib, loops, strings, regex, JSON, arrays, closures, triggers).

    waypoint/bench/run.sh native out.txt   # pure-fork set, COUNT=5 BENCHTIME=300ms by default
    waypoint/bench/run.sh wasm   out.txt   # same, GOOS=js GOARCH=wasm under node (go_js_wasm_exec)
    waypoint/bench/run.sh core   out.txt   # WaypointMU's BenchmarkLoadLCARS/TriggerLine against this fork

`core` writes a scratch go.work outside this repo (WORK=...) that uses the core module and this
fork together; no go.mod anywhere gets a replace. Set `GOWORK=off` for plain fork work (the script does).
Compare runs with `benchstat old.txt new.txt`. `results/` has the committed numbers (see FORK.md).
The machine may be shared: use COUNT>=5 and read medians. The JIT is off (no quickjs_jit tag).
