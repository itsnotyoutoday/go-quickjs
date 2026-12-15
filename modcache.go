package quickjs

import (
	"sync"

	"github.com/go-quickjs/go-quickjs/internal/bytecode"
	"github.com/go-quickjs/go-quickjs/internal/compiler"
	"github.com/go-quickjs/go-quickjs/internal/parser"
	"github.com/go-quickjs/go-quickjs/internal/vm"
)

// A process-wide cache of compiled modules.
//
// A host that loads the same package into many runtimes (a runtime per world,
// a restart, a reload) would otherwise parse and compile the same source every
// time. What the compiler makes -- the bytecode functions and the module's
// shape -- holds nothing of any runtime's: the interpreter keeps its inline
// caches, atoms and constants on the closures it prepares per runtime, and the
// functions' lazily built register code is made once under a lock and shared,
// as a Program's is. So a module compiled once is registered into any number
// of runtimes, concurrently.
//
// The key is the module's name, its source and the compile flavour: the name is
// part of the code (it is what stack traces and import() referrers say).
// Only successful compiles are cached; a syntax error is produced afresh.
// The cache is bounded and drops entries at random when it is full. A runtime
// compiling for a debugger never uses it.

const (
	moduleCacheMaxEntries = 256
	moduleCacheMaxBytes   = 64 << 20 // source bytes of all entries
)

type moduleCodeKey struct {
	name, source string
	quirks       bool
}

// moduleCode is a compiled module, immutable once cached.
type moduleCode struct {
	shape vm.ModuleShape
}

var moduleCache struct {
	sync.RWMutex
	m     map[moduleCodeKey]*moduleCode
	bytes int
}

// compiledModule returns the compiled module for name and source, from the
// cache or made now.
func compiledModule(name, errName, source string, quirks, debug bool) (*moduleCode, error) {
	key := moduleCodeKey{name, source, quirks}
	if !debug {
		moduleCache.RLock()
		mc := moduleCache.m[key]
		moduleCache.RUnlock()
		if mc != nil {
			return mc, nil
		}
	}
	prog, err := parser.Parse(source, parser.Options{Module: true, NodeQuirks: quirks})
	if err != nil {
		return nil, newSyntaxError(err, errName, 0, 0)
	}
	fn, info, err := compiler.CompileModule(prog, compiler.Options{
		Source: name, Text: source, NodeQuirks: quirks, Debug: debug,
	})
	if err != nil {
		return nil, newSyntaxError(err, errName, 0, 0)
	}
	mc := &moduleCode{shape: moduleShape(fn, info)}
	if !debug {
		moduleCache.Lock()
		if old := moduleCache.m[key]; old != nil {
			mc = old
		} else {
			if moduleCache.m == nil {
				moduleCache.m = make(map[moduleCodeKey]*moduleCode)
			}
			for k := range moduleCache.m {
				if len(moduleCache.m) < moduleCacheMaxEntries && moduleCache.bytes+len(source) <= moduleCacheMaxBytes {
					break
				}
				moduleCache.bytes -= len(k.source)
				delete(moduleCache.m, k)
			}
			moduleCache.m[key] = mc
			moduleCache.bytes += len(source)
		}
		moduleCache.Unlock()
	}
	return mc, nil
}

func moduleShape(fn *bytecode.Function, info compiler.ModuleInfo) vm.ModuleShape {
	reqs := make([]vm.ModuleImportRequest, len(info.Imports))
	for i, imp := range info.Imports {
		reqs[i] = vm.ModuleImportRequest{
			Specifier: imp.Specifier,
			Local:     imp.Local,
			Imported:  imp.Imported,
			Namespace: imp.Namespace,
			IsDefault: imp.IsDefault,
		}
	}
	return vm.ModuleShape{
		Body:        fn,
		Init:        info.Init,
		Imports:     reqs,
		Exports:     info.Exports,
		StarExports: info.StarExports,
		Requests:    info.Requests,
	}
}

// PrecompileModule checks module source as EvalModule would compile it under
// the name specifier, and keeps the result, so that a later EvalModule of the
// same name and source, in this runtime or any other, skips parsing and
// compiling. A host that checks a package's syntax when it is installed and
// loads it later calls this in place of CheckModuleSyntax. Source that fails to
// parse is a *SyntaxError.
func (r *Runtime) PrecompileModule(specifier, source string) error {
	_, err := compiledModule(specifier, specifier, source, r.nodeQuirks, r.debug)
	return err
}

func resetModuleCache() {
	moduleCache.Lock()
	moduleCache.m, moduleCache.bytes = nil, 0
	moduleCache.Unlock()
}
