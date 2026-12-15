package quickjs

// ResetModuleCache empties the compiled-module cache, for tests that count
// what a fresh compile builds.
func ResetModuleCache() { resetModuleCache() }
