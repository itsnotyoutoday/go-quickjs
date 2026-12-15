package quickjs

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"sync"

	"github.com/go-quickjs/go-quickjs/internal/bytecode"
	"github.com/go-quickjs/go-quickjs/internal/vm"
)

// Compiled modules: a module's compiled form saved as bytes and loaded later
// without parsing or compiling (docs/compiled-format.md).
//
// A CompiledModule is trusted code: it holds what this engine's compiler made
// of one source text, and running it runs that code without any check of the
// instructions. It is only ever accepted when its header says it was made by
// this very engine version (a layout fingerprint), for exactly the source
// text, module name and options the caller presents again (a hash of the
// source), and its payload is intact (a checksum). The checksum guards
// corruption, not forgery: do not load files an attacker can write; a host
// that persists them keeps them where only it can write.

// ErrCompiledModule wraps every failure to accept a compiled module: damaged,
// from another engine version, or made for other source, name or options.
// The caller falls back to compiling the source.
var ErrCompiledModule = errors.New("quickjs: compiled module not usable")

// CompiledModule is the serialized compiled form of one module.
type CompiledModule struct {
	name   string
	quirks bool
	data   []byte
}

// Bytes is the file form, to be saved and given back to ParseCompiledModule.
func (cm *CompiledModule) Bytes() []byte { return cm.data }

// Name is the module name the code was compiled under.
func (cm *CompiledModule) Name() string { return cm.name }

func moduleOpts(name string, quirks bool) uint64 { return unitOpts(name, quirks, "module") }

func scriptOpts(name string, quirks bool) uint64 { return unitOpts(name, quirks, "script") }

func unitOpts(name string, quirks bool, kind string) uint64 {
	h := fnv.New64a()
	h.Write([]byte(name))
	if quirks {
		h.Write([]byte{0, 1})
	} else {
		h.Write([]byte{0, 0})
	}
	h.Write([]byte(kind))
	return h.Sum64()
}

// CompileModuleBytes compiles module source under the name specifier and
// serializes the result. Source that does not parse is a *SyntaxError.
// Code that cannot be serialized is an error wrapping ErrCompiledModule.
func CompileModuleBytes(specifier, source string, nodeQuirks bool) (*CompiledModule, error) {
	mc, err := compiledModule(specifier, specifier, source, nodeQuirks, false)
	if err != nil {
		return nil, err
	}
	data, err := encodeModule(specifier, source, nodeQuirks, mc)
	if err != nil {
		return nil, err
	}
	return &CompiledModule{name: specifier, quirks: nodeQuirks, data: data}, nil
}

// ParseCompiledModule accepts data as the compiled form of source under the
// name specifier, checking the header and checksum. The module is decoded when
// it is evaluated.
func ParseCompiledModule(specifier, source string, nodeQuirks bool, data []byte) (*CompiledModule, error) {
	if err := bytecode.CheckHeader(data, source, moduleOpts(specifier, nodeQuirks)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCompiledModule, err)
	}
	return &CompiledModule{name: specifier, quirks: nodeQuirks, data: data}, nil
}

// EvalCompiledModule evaluates cm as EvalModule(cm's name, source) would,
// without parsing or compiling source (which the caller keeps for error
// messages and Function.prototype.toString, and which cm was made from).
// An error wrapping ErrCompiledModule means cm cannot be used; nothing has
// run, and the caller may call EvalModule. The runtime's node quirks setting
// must be the one cm was compiled with.
func (r *Runtime) EvalCompiledModule(cm *CompiledModule, source string) (Value, error) {
	if cm.quirks != r.nodeQuirks {
		return Value{}, fmt.Errorf("%w: options", ErrCompiledModule)
	}
	if err := cm.Prepare(source); err != nil {
		return Value{}, err
	}
	return r.EvalModule(cm.name, source)
}

// Prepare decodes cm against source (each function's code stays undecoded
// until it first runs) and puts it in the in-memory module cache, so that a
// later EvalModule of the name and source in any runtime skips parsing and
// compiling.
func (cm *CompiledModule) Prepare(source string) error {
	mc, err := decodeModule(cm.name, source, cm.quirks, false, cm.data)
	if err != nil {
		return err
	}
	storeModuleCode(moduleCodeKey{cm.name, source, cm.quirks, false}, mc)
	return nil
}

// Verify decodes cm completely against source and discards the result: a
// check that cm is usable (and, in benchmarks, the cost of loading it).
func (cm *CompiledModule) Verify(source string) error {
	_, err := decodeModule(cm.name, source, cm.quirks, true, cm.data)
	return err
}

// CodeStore is a persistent store of compiled modules, which a host plugs in
// to make a cold load warm across process restarts: a directory of files, a
// browser file system. Keys are opaque file-name safe strings (hex). Get and
// Put may be called from several goroutines. A store is never trusted more
// than the files it gives back are checked (see CompiledModule), so it must
// be one only the host can write.
type CodeStore interface {
	Get(key string) ([]byte, bool)
	Put(key string, data []byte)
}

var codeStore struct {
	sync.RWMutex
	s CodeStore
}

// SetCodeStore sets the process-wide store the module loader consults after
// the in-memory cache and before compiling, and writes after compiling; nil
// (the default) means none. Writing a module to the store compiles all of its
// functions at once, which a lazy compile would leave until they are first
// called: it happens once per package version.
func SetCodeStore(s CodeStore) {
	codeStore.Lock()
	codeStore.s = s
	codeStore.Unlock()
}

func currentCodeStore() CodeStore {
	codeStore.RLock()
	defer codeStore.RUnlock()
	return codeStore.s
}

// CodeStoreKey is the key a module is stored under: a hash of the engine's
// fingerprint, the module name, the options and the source, so that a changed
// source or a new engine version is simply another key.
func CodeStoreKey(specifier, source string, nodeQuirks bool) string {
	h := sha256.New()
	var fp [8]byte
	binary.LittleEndian.PutUint64(fp[:], bytecode.Fingerprint())
	h.Write(fp[:])
	binary.LittleEndian.PutUint64(fp[:], moduleOpts(specifier, nodeQuirks))
	h.Write(fp[:])
	h.Write([]byte(source))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// ScriptCodeStoreKey is the key a script is stored under, as CodeStoreKey is
// a module's: the script kind is part of the hash, so a script and a module
// of the same name and text never meet.
func ScriptCodeStoreKey(name, source string, nodeQuirks bool) string {
	h := sha256.New()
	var fp [8]byte
	binary.LittleEndian.PutUint64(fp[:], bytecode.Fingerprint())
	h.Write(fp[:])
	binary.LittleEndian.PutUint64(fp[:], scriptOpts(name, nodeQuirks))
	h.Write(fp[:])
	h.Write([]byte(source))
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// CompiledScript is the serialized compiled form of one script, as Eval and
// EvalFile run it (a long script: see scriptCacheMin).
type CompiledScript struct {
	name   string
	quirks bool
	data   []byte
}

// Bytes is the file form, to be saved and given back to ParseCompiledScript.
func (cs *CompiledScript) Bytes() []byte { return cs.data }

// Name is the script name the code was compiled under.
func (cs *CompiledScript) Name() string { return cs.name }

// CompileScriptBytes compiles script source under name and serializes the
// result. Source that does not parse is a *SyntaxError. Code that cannot be
// serialized is an error wrapping ErrCompiledModule.
func CompileScriptBytes(name, source string, nodeQuirks bool) (*CompiledScript, error) {
	fn, err := compileScript(source, name, 0, 0, false, nodeQuirks, false)
	if err != nil {
		return nil, err
	}
	data, err := encodeScript(name, source, nodeQuirks, fn)
	if err != nil {
		return nil, err
	}
	return &CompiledScript{name: name, quirks: nodeQuirks, data: data}, nil
}

// ParseCompiledScript accepts data as the compiled form of source under name,
// checking the header and checksum.
func ParseCompiledScript(name, source string, nodeQuirks bool, data []byte) (*CompiledScript, error) {
	if err := bytecode.CheckHeader(data, source, scriptOpts(name, nodeQuirks)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCompiledModule, err)
	}
	return &CompiledScript{name: name, quirks: nodeQuirks, data: data}, nil
}

// Prepare decodes cs against source and puts it in the in-memory script
// cache, so that a later Eval or EvalFile of the name and source in any
// runtime (with the same node quirks) skips parsing and compiling. Scripts
// shorter than the cache's minimum are not cached: Eval compiles them.
func (cs *CompiledScript) Prepare(source string) error {
	fn, err := decodeScript(cs.name, source, cs.quirks, false, cs.data)
	if err != nil {
		return err
	}
	if len(source) >= scriptCacheMin {
		storeModuleCode(moduleCodeKey{cs.name, source, cs.quirks, true}, &moduleCode{fn: fn})
	}
	return nil
}

// Verify decodes cs completely against source and discards the result.
func (cs *CompiledScript) Verify(source string) error {
	_, err := decodeScript(cs.name, source, cs.quirks, true, cs.data)
	return err
}

func encodeScript(name, source string, quirks bool, fn *bytecode.Function) ([]byte, error) {
	data, err := bytecode.EncodeUnit([]*bytecode.Function{fn}, nil, source, scriptOpts(name, quirks))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCompiledModule, err)
	}
	return data, nil
}

func decodeScript(name, source string, quirks, eager bool, data []byte) (*bytecode.Function, error) {
	roots, meta, err := bytecode.DecodeUnit(data, source, scriptOpts(name, quirks), eager)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCompiledModule, err)
	}
	if len(roots) != 1 || len(meta) != 0 || roots[0] == nil {
		return nil, fmt.Errorf("%w: script shape", ErrCompiledModule)
	}
	return roots[0], nil
}

// storeLoadScript tries the persistent store for a script.
func storeLoadScript(st CodeStore, name, source string, quirks bool) *bytecodeFunc {
	data, ok := st.Get(ScriptCodeStoreKey(name, source, quirks))
	if !ok {
		return nil
	}
	fn, err := decodeScript(name, source, quirks, false, data)
	if err != nil {
		return nil
	}
	return fn
}

func storeSaveScript(st CodeStore, name, source string, quirks bool, fn *bytecodeFunc) {
	if data, err := encodeScript(name, source, quirks, fn); err == nil {
		st.Put(ScriptCodeStoreKey(name, source, quirks), data)
	}
}

// storeLoad tries the persistent store for a module.
func storeLoad(st CodeStore, name, source string, quirks bool) *moduleCode {
	data, ok := st.Get(CodeStoreKey(name, source, quirks))
	if !ok {
		return nil
	}
	mc, err := decodeModule(name, source, quirks, false, data)
	if err != nil {
		return nil
	}
	return mc
}

func storeSave(st CodeStore, name, source string, quirks bool, mc *moduleCode) {
	if data, err := encodeModule(name, source, quirks, mc); err == nil {
		st.Put(CodeStoreKey(name, source, quirks), data)
	}
}

// meta block: the module's linking information.
type metaWriter struct{ b []byte }

func (w *metaWriter) uv(v uint64) { w.b = binary.AppendUvarint(w.b, v) }
func (w *metaWriter) str(s string) {
	w.uv(uint64(len(s)))
	w.b = append(w.b, s...)
}
func (w *metaWriter) bool(v bool) {
	if v {
		w.b = append(w.b, 1)
	} else {
		w.b = append(w.b, 0)
	}
}

type metaReader struct {
	b   []byte
	err error
}

func (r *metaReader) uv() uint64 {
	v, n := binary.Uvarint(r.b)
	if n <= 0 {
		r.err = errors.New("meta: bad varint")
		return 0
	}
	r.b = r.b[n:]
	return v
}
func (r *metaReader) count() int {
	n := r.uv()
	if n > uint64(len(r.b)) {
		r.err = errors.New("meta: count exceeds input")
		return 0
	}
	return int(n)
}
func (r *metaReader) str() string {
	n := r.count()
	if r.err != nil {
		return ""
	}
	s := string(r.b[:n])
	r.b = r.b[n:]
	return s
}
func (r *metaReader) bool() bool {
	if len(r.b) == 0 {
		r.err = errors.New("meta: truncated")
		return false
	}
	v := r.b[0] == 1
	r.b = r.b[1:]
	return v
}

func encodeModule(name, source string, quirks bool, mc *moduleCode) ([]byte, error) {
	sh := mc.shape
	var w metaWriter
	w.bool(sh.Init != nil)
	w.uv(uint64(len(sh.Imports)))
	for _, im := range sh.Imports {
		w.str(im.Specifier)
		w.str(im.Local)
		w.str(im.Imported)
		w.bool(im.Namespace)
		w.bool(im.IsDefault)
	}
	keys := make([]string, 0, len(sh.Exports))
	for k := range sh.Exports {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	w.uv(uint64(len(keys)))
	for _, k := range keys {
		w.str(k)
		w.str(sh.Exports[k])
	}
	w.uv(uint64(len(sh.StarExports)))
	for _, s := range sh.StarExports {
		w.str(s)
	}
	w.uv(uint64(len(sh.Requests)))
	for _, s := range sh.Requests {
		w.str(s)
	}
	roots := []*bytecode.Function{sh.Body}
	if sh.Init != nil {
		roots = append(roots, sh.Init)
	}
	data, err := bytecode.EncodeUnit(roots, w.b, source, moduleOpts(name, quirks))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCompiledModule, err)
	}
	return data, nil
}

func decodeModule(name, source string, quirks, eager bool, data []byte) (*moduleCode, error) {
	roots, meta, err := bytecode.DecodeUnit(data, source, moduleOpts(name, quirks), eager)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCompiledModule, err)
	}
	bad := func(e error) (*moduleCode, error) { return nil, fmt.Errorf("%w: %w", ErrCompiledModule, e) }
	r := &metaReader{b: meta}
	hasInit := r.bool()
	if len(roots) != 1+map[bool]int{true: 1}[hasInit] {
		return bad(errors.New("root count"))
	}
	sh := vm.ModuleShape{Body: roots[0]}
	if hasInit {
		sh.Init = roots[1]
	}
	if n := r.count(); n > 0 && r.err == nil {
		sh.Imports = make([]vm.ModuleImportRequest, n)
		for i := range sh.Imports {
			sh.Imports[i] = vm.ModuleImportRequest{Specifier: r.str(), Local: r.str(), Imported: r.str(), Namespace: r.bool(), IsDefault: r.bool()}
		}
	}
	sh.Exports = make(map[string]string)
	for n := r.count(); n > 0 && r.err == nil; n-- {
		k := r.str()
		sh.Exports[k] = r.str()
	}
	for n := r.count(); n > 0 && r.err == nil; n-- {
		sh.StarExports = append(sh.StarExports, r.str())
	}
	for n := r.count(); n > 0 && r.err == nil; n-- {
		sh.Requests = append(sh.Requests, r.str())
	}
	if r.err != nil {
		return bad(r.err)
	}
	if len(r.b) != 0 {
		return bad(errors.New("trailing meta"))
	}
	return &moduleCode{shape: sh}, nil
}
