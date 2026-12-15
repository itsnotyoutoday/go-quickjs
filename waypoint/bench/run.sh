#!/bin/sh
# Usage: waypoint/bench/run.sh [native|wasm|core] [outfile]   (env: COUNT=5 BENCHTIME=300ms BENCH=. EXTRA="-pgo=off")
# native: the pure-fork set. wasm: same set built GOOS=js GOARCH=wasm and run under node.
# core:   WaypointMU's own BenchmarkLoadLCARS / BenchmarkTriggerLine against this fork, via a scratch
#         go.work (CORE=<core checkout>, WORK=<scratch dir>); nothing in the core repo is edited.
set -e
cd "$(dirname "$0")/../.."
export GOWORK=off
MODE=${1:-native}; OUT=${2:-/dev/stdout}
COUNT=${COUNT:-5}; BENCHTIME=${BENCHTIME:-300ms}; BENCH=${BENCH:-.}
case $MODE in
native) go test ./waypoint/bench -run '^$' -bench "$BENCH" -benchtime "$BENCHTIME" -count "$COUNT" -timeout 280s $EXTRA >"$OUT" ;;
wasm)
  export PATH="$PATH:$(go env GOROOT)/lib/wasm"
  GOOS=js GOARCH=wasm go test ./waypoint/bench -run '^$' -bench "$BENCH" -benchtime "$BENCHTIME" -count "$COUNT" -timeout 280s $EXTRA >"$OUT" ;;
core)
  CORE=${CORE:?set CORE to the WaypointMU core checkout}; WORK=${WORK:-${TMPDIR:-/tmp}/qjsfork-work}
  mkdir -p "$WORK"; FORK=$(pwd)
  printf 'go 1.27.4\n\nuse (\n\t%s\n\t%s\n)\n' "$CORE" "$FORK" >"$WORK/go.work"
  (cd "$CORE" && GOWORK="$WORK/go.work" go test ./lang/js -run '^$' -bench 'LoadLCARS|TriggerLine' -benchtime "$BENCHTIME" -count "$COUNT" -timeout 280s $EXTRA) >"$OUT" ;;
esac
