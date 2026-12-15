package quickjs

import "github.com/go-quickjs/go-quickjs/internal/bytecode"

// ResetModuleCache empties the compiled-module cache, for tests that count
// what a fresh compile builds.
func ResetModuleCache() { resetModuleCache() }

func fixChecksum(d []byte) { bytecode.FixChecksum(d) }
