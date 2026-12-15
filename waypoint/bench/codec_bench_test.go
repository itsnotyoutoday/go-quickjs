package waypointbench

import (
	"bytes"
	"compress/flate"
	"fmt"
	"testing"

	quickjs "github.com/go-quickjs/go-quickjs"
)

// The compiled-code serializer against what it replaces (stage 3a).

func BenchmarkCodecColdCompile(b *testing.B) {
	mod := pkgModule()
	rt := quickjs.New()
	defer rt.Close()
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		i++
		if err := rt.PrecompileModule(fmt.Sprintf("<cold%d>", i), mod); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCodecDecode(b *testing.B) {
	mod := pkgModule()
	cm, err := quickjs.CompileModuleBytes("<pkg>", mod, false)
	if err != nil {
		b.Fatal(err)
	}
	var z bytes.Buffer
	w, _ := flate.NewWriter(&z, flate.DefaultCompression)
	w.Write(cm.Bytes())
	w.Close()
	b.Logf("source %d bytes, compiled %d bytes, deflate %d bytes", len(mod), len(cm.Bytes()), z.Len())
	b.ReportAllocs()
	for b.Loop() {
		if err := cm.Verify(mod); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkCodecDecodeLazy is the load path: functions' code is decoded when first run.
func BenchmarkCodecDecodeLazy(b *testing.B) {
	mod := pkgModule()
	cm, err := quickjs.CompileModuleBytes("<pkg>", mod, false)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := cm.Prepare(mod); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCodecMemoryHit(b *testing.B) {
	mod := pkgModule()
	rt := quickjs.New()
	defer rt.Close()
	if err := rt.PrecompileModule("<hit>", mod); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if err := rt.PrecompileModule("<hit>", mod); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkCodecEncode is the cost of writing the file (compiling every
// function's register code, then serializing).
func BenchmarkCodecEncode(b *testing.B) {
	mod := pkgModule()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := quickjs.CompileModuleBytes("<enc>", mod, false); err != nil {
			b.Fatal(err)
		}
	}
}
