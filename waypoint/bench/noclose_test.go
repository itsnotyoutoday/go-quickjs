package waypointbench

import (
	"testing"

	quickjs "github.com/go-quickjs/go-quickjs"
)

// BenchmarkNewRuntimeNoClose is runtime creation by a host that never closes:
// each runtime takes a fresh stack instead of one the pool gives back.
func BenchmarkNewRuntimeNoClose(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = quickjs.New()
	}
}
