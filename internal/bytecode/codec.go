package bytecode

// A serializer for compiled functions: the register code (RegCode) of every
// function of a compile unit, its constants, names, bindings and positions.
// The format is specified in docs/compiled-format.md. This file holds the
// container (header, string table, checksum) and the encoder; codec_dec.go
// the decoder.
//
// What is read back is only ever trusted if our own compiler wrote it: the
// header carries a fingerprint of the engine's layout (so a file of another
// engine version is refused), a hash of the source (so a file cannot stand in
// for other text), and a checksum of the payload (which guards corruption,
// not forgery: the file is not authenticated).

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"math"
	"reflect"
	"sync"
)

// CodecVersion is bumped by hand when the format or the meaning of a field
// changes in a way the layout fingerprint cannot see.
const CodecVersion = 1

const (
	codecMagic   = "WQJC"
	headerSize   = 4 + 2 + 2 + 8 + 16 + 8 + 4 + 4 // 48
	maxUnitFuncs = 1 << 20
)

// ErrUnsupported is returned by EncodeUnit for code the format does not
// carry (typed asm.js code, code compiled for a debugger): the caller falls
// back to compiling.
var ErrUnsupported = errors.New("bytecode: code not serializable")

// ErrCorrupt wraps every decode failure.
var ErrCorrupt = errors.New("bytecode: corrupt or mismatched compiled code")

func corrupt(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrCorrupt, fmt.Sprintf(format, a...))
}

var (
	fpOnce sync.Once
	fpVal  uint64
)

// Fingerprint identifies this engine's compiled layout: CodecVersion, the
// layout of every struct the format carries, and the operation tables. A file
// written under another fingerprint is refused, so no change to the compiler
// or to the instruction set can load stale code.
func Fingerprint() uint64 {
	fpOnce.Do(func() {
		h := sha256.New()
		fmt.Fprintf(h, "v%d ropcount=%d opcount=%d\n", CodecVersion, ROpCount, opCount)
		for i := range ROpCount {
			fmt.Fprintf(h, "%s,", ROp(i).String())
		}
		seen := map[reflect.Type]bool{}
		var walk func(t reflect.Type)
		walk = func(t reflect.Type) {
			if seen[t] {
				return
			}
			seen[t] = true
			switch t.Kind() {
			case reflect.Pointer, reflect.Slice, reflect.Array:
				fmt.Fprintf(h, "[%s]", t.Kind())
				walk(t.Elem())
			case reflect.Struct:
				fmt.Fprintf(h, "struct %s{", t.Name())
				for i := range t.NumField() {
					f := t.Field(i)
					fmt.Fprintf(h, "%s %s;", f.Name, f.Type.String())
					walk(f.Type)
				}
				h.Write([]byte("}"))
			}
		}
		for _, v := range []any{Function{}, RegCode{}, Constant{}, UpvalueDesc{}, EvalScope{}, EvalPrivateName{},
			EvalBinding{}, TemplateStrings{}, LocalDesc{}, SourceLoc{}, SwitchCase{}, LitElem{}, RHandler{},
			ThisStore{}, ForwardPlan{}, ForwardArg{}, Script{}} {
			walk(reflect.TypeOf(v))
		}
		sum := h.Sum(nil)
		fpVal = binary.LittleEndian.Uint64(sum)
	})
	return fpVal
}

var crcTable = crc32.MakeTable(crc32.Castagnoli)

// SourceHash is the hash a header holds of the source text.
func SourceHash(src string) [16]byte {
	h := sha256.New()
	var chunk [4096]byte
	for len(src) > 0 {
		n := copy(chunk[:], src)
		h.Write(chunk[:n])
		src = src[n:]
	}
	var out [16]byte
	copy(out[:], h.Sum(nil))
	return out
}

type encoder struct {
	buf     []byte // the body
	strs    map[string]uint32
	strList []string
	fnIdx   map[*Function]uint32
	scripts map[*Script]uint32
	scrList []*Script
	source  string
	err     error
}

func (e *encoder) fail(err error) {
	if e.err == nil {
		e.err = err
	}
}

func (e *encoder) u8(v uint8)   { e.buf = append(e.buf, v) }
func (e *encoder) uv(v uint64)  { e.buf = binary.AppendUvarint(e.buf, v) }
func (e *encoder) sv(v int64)   { e.buf = binary.AppendVarint(e.buf, v) }
func (e *encoder) u64(v uint64) { e.buf = binary.LittleEndian.AppendUint64(e.buf, v) }
func (e *encoder) f64(v float64) {
	e.u64(math.Float64bits(v))
}
func (e *encoder) bool8(bs ...bool) {
	var m uint64
	for i, b := range bs {
		if b {
			m |= 1 << i
		}
	}
	e.uv(m)
}

func (e *encoder) str(s string) {
	i, ok := e.strs[s]
	if !ok {
		i = uint32(len(e.strList))
		e.strs[s] = i
		e.strList = append(e.strList, s)
	}
	e.uv(uint64(i))
}

// ln writes a slice's length, 0 for nil and length+1 otherwise: the VM tells
// a nil list from an empty one in places.
func (e *encoder) ln(n int, isNil bool) {
	if isNil {
		e.uv(0)
	} else {
		e.uv(uint64(n) + 1)
	}
}

func strs[T ~string](e *encoder, a []T) {
	e.ln(len(a), a == nil)
	for _, s := range a {
		e.str(string(s))
	}
}

func uvs[T ~uint8 | ~uint16 | ~uint32](e *encoder, a []T) {
	e.uv(uint64(len(a)))
	for _, v := range a {
		e.uv(uint64(v))
	}
}

// EncodeUnit serializes roots (and the functions they reach) with meta, an
// opaque block the caller reads back, as one file for source. opts is a hash
// of the compile options the decoder must present again.
func EncodeUnit(roots []*Function, meta []byte, source string, opts uint64) ([]byte, error) {
	e := &encoder{strs: map[string]uint32{}, fnIdx: map[*Function]uint32{}, scripts: map[*Script]uint32{}, source: source}
	// Functions in post-order: a function's constants refer only to smaller
	// indices, so the decoder never sees a cycle.
	var fns []*Function
	var visit func(f *Function)
	visit = func(f *Function) {
		if f == nil {
			e.fail(fmt.Errorf("%w: nil function", ErrUnsupported))
			return
		}
		if _, ok := e.fnIdx[f]; ok {
			return
		}
		e.fnIdx[f] = ^uint32(0) // being visited
		for _, c := range f.Constants {
			if c.Kind == ConstFunction {
				if c.Fn == nil {
					e.fail(fmt.Errorf("%w: nil nested function", ErrUnsupported))
				} else if e.fnIdx[c.Fn] == ^uint32(0) {
					e.fail(fmt.Errorf("%w: cyclic functions", ErrUnsupported))
				} else {
					visit(c.Fn)
				}
			}
		}
		rc := f.regOrFail(e)
		if rc != nil {
			for _, c := range rc.Constants {
				if c.Kind == ConstFunction && c.Fn != nil && e.fnIdx[c.Fn] != ^uint32(0) {
					visit(c.Fn)
				}
			}
		}
		e.fnIdx[f] = uint32(len(fns))
		fns = append(fns, f)
	}
	for _, r := range roots {
		visit(r)
	}
	if e.err != nil {
		return nil, e.err
	}
	if len(fns) > maxUnitFuncs {
		return nil, fmt.Errorf("%w: too many functions", ErrUnsupported)
	}
	// scripts
	for _, f := range fns {
		if f.Script != nil {
			if _, ok := e.scripts[f.Script]; !ok {
				if f.Script.text != source {
					return nil, fmt.Errorf("%w: script text is not the source", ErrUnsupported)
				}
				e.scripts[f.Script] = uint32(len(e.scrList))
				e.scrList = append(e.scrList, f.Script)
			}
		}
	}
	// body
	e.uv(uint64(len(e.scrList)))
	for _, s := range e.scrList {
		e.str(s.Name)
		e.str(s.EvalOrigin)
		e.str(s.Referrer)
		if s.Comments != nil {
			e.u8(1)
			e.str(s.Comments.SourceURL)
			e.str(s.Comments.SourceMapURL)
		} else {
			e.u8(0)
		}
		e.sv(int64(s.lineOffset))
		e.sv(int64(s.columnOffset))
	}
	e.uv(uint64(len(fns)))
	for _, f := range fns {
		e.function(f)
	}
	e.uv(uint64(len(roots)))
	for _, r := range roots {
		e.uv(uint64(e.fnIdx[r]))
	}
	e.uv(uint64(len(meta)))
	e.buf = append(e.buf, meta...)
	if e.err != nil {
		return nil, e.err
	}

	// payload = string table + body
	var tab []byte
	tab = binary.AppendUvarint(tab, uint64(len(e.strList)))
	for _, s := range e.strList {
		tab = binary.AppendUvarint(tab, uint64(len(s)))
	}
	for _, s := range e.strList {
		tab = append(tab, s...)
	}
	payload := make([]byte, 0, len(tab)+len(e.buf))
	payload = append(payload, tab...)
	payload = append(payload, e.buf...)
	out := make([]byte, headerSize, headerSize+len(payload))
	copy(out, codecMagic)
	binary.LittleEndian.PutUint16(out[4:], CodecVersion)
	binary.LittleEndian.PutUint64(out[8:], Fingerprint())
	h := SourceHash(source)
	copy(out[16:32], h[:])
	binary.LittleEndian.PutUint64(out[32:], opts)
	binary.LittleEndian.PutUint32(out[40:], uint32(len(payload)))
	binary.LittleEndian.PutUint32(out[44:], crc32.Checksum(payload, crcTable))
	return append(out, payload...), nil
}

// regOrFail is f's register code, compiling it if it is lazy; it records an
// error for code the format cannot carry.
func (f *Function) regOrFail(e *encoder) *RegCode {
	if f.Debug != nil {
		e.fail(fmt.Errorf("%w: debugger code", ErrUnsupported))
		return nil
	}
	if f.HasRegTyped() {
		e.fail(fmt.Errorf("%w: typed code", ErrUnsupported))
		return nil
	}
	rc := f.RegCode()
	if rc != nil && (rc.Typed || len(rc.Kinds) > 0 || len(rc.Floats) > 0 || len(rc.Asm) > 0) {
		e.fail(fmt.Errorf("%w: typed code", ErrUnsupported))
		return nil
	}
	return rc
}

func (e *encoder) constants(cs []Constant) {
	e.ln(len(cs), cs == nil)
	for _, c := range cs {
		e.u8(uint8(c.Kind))
		switch c.Kind {
		case ConstNumber:
			e.f64(c.Num)
		case ConstString, ConstBigInt:
			e.str(c.Str)
		case ConstFunction:
			e.uv(uint64(e.fnIdx[c.Fn]))
		case ConstRegExp:
			e.str(c.Str)
			e.str(c.Flags)
		default:
			e.fail(fmt.Errorf("%w: constant kind %d", ErrUnsupported, c.Kind))
		}
	}
}

func (e *encoder) function(f *Function) {
	e.str(f.Name)
	e.uv(uint64(f.ParamCount))
	e.uv(uint64(f.Length))
	e.uv(uint64(f.LocalCount))
	e.bool8(f.Strict, f.Async, f.Generator, f.HasRest, f.HasSimpleParams, f.UsesArguments,
		f.MappedArguments, f.ForwardsArguments, f.ParamsAreLexical, f.CapturesByValue, f.UsesThis,
		f.UsesNewTarget, f.CoerceThis, f.DirectCall, f.ReturnsReceiver, f.HasTailCall, f.IsExprBody,
		f.IsModule, f.TopLevel, f.HasDirectEval, f.Anonymous, f.AssignsParams, f.MakesArguments,
		f.SuperForwards, f.ArrowThisValue, f.FrameCallee, f.ReadsMaker, f.HasYieldStar)
	e.u8(uint8(f.Kind))
	e.u8(f.ThisProps)
	e.uv(uint64(f.PropSites))
	e.str(f.Source)
	e.sv(int64(f.Start))
	e.str(f.TraceName)
	if f.Script == nil {
		e.uv(0)
	} else {
		e.uv(uint64(e.scripts[f.Script]) + 1)
	}
	// Text is, nearly always, the source at Start.
	switch {
	case f.Text == "":
		e.u8(0)
	case f.Script != nil && int(f.Start) >= 0 && int(f.Start) <= len(e.source) &&
		len(f.Text) <= len(e.source)-int(f.Start) && e.source[f.Start:int(f.Start)+len(f.Text)] == f.Text:
		e.u8(1)
		e.uv(uint64(len(f.Text)))
	default:
		e.u8(2)
		e.str(f.Text)
	}
	e.constants(f.Constants)
	strs(e, f.Names)
	e.ln(len(f.Locals), f.Locals == nil)
	for _, l := range f.Locals {
		e.str(l.Name)
		e.bool8(l.Mutable, l.TDZ, l.Captured)
	}
	e.ln(len(f.Upvalues), f.Upvalues == nil)
	for _, u := range f.Upvalues {
		e.bool8(u.FromParent, u.Mutable, u.TDZ, u.FuncSelf, u.ByValue, u.Assigned)
		e.uv(uint64(u.Index))
		e.str(u.Name)
		e.uv(uint64(u.WithDepth))
	}
	e.ln(len(f.EvalScopes), f.EvalScopes == nil)
	for i := range f.EvalScopes {
		s := &f.EvalScopes[i]
		e.uv(uint64(len(s.Bindings)))
		for _, b := range s.Bindings {
			e.str(b.Name)
			e.bool8(b.FromLocal, b.Mutable, b.TDZ, b.FuncSelf, b.VarScoped, b.Lexical)
			e.uv(uint64(b.Index))
			e.uv(uint64(b.WithDepth))
		}
		e.uv(uint64(s.WithDepth))
		e.bool8(s.Strict, s.AllowSuperProp, s.AllowSuperCall, s.AllowNewTarget, s.VarScopeIsGlobal,
			s.InFieldInit, s.InClassBody)
		e.uv(uint64(len(s.PrivateNames)))
		for _, p := range s.PrivateNames {
			e.str(p.Name)
			e.str(p.Hidden)
		}
		strs(e, s.ArgumentNames)
	}
	e.ln(len(f.Templates), f.Templates == nil)
	for _, t := range f.Templates {
		strs(e, t.Cooked)
		e.uv(uint64(len(t.CookedValid)))
		for _, b := range t.CookedValid {
			if b {
				e.u8(1)
			} else {
				e.u8(0)
			}
		}
		strs(e, t.Raw)
	}
	switch {
	case f.Reg == nil:
		e.u8(0)
	default:
		rc := f.RegCode()
		if rc == nil {
			e.u8(1)
		} else {
			e.u8(2)
			// length-prefixed, so that a decoder may skip it and read it
			// when the function first runs
			outer := e.buf
			e.buf = nil
			e.regcode(rc)
			blob := e.buf
			e.buf = outer
			e.uv(uint64(len(blob)))
			e.buf = append(e.buf, blob...)
		}
	}
}

func (e *encoder) regcode(rc *RegCode) {
	e.bool8(rc.Wide, rc.UsesArguments, rc.ForwardsArguments, rc.KeepsArgs, rc.ThisRef, rc.PureCalls, rc.StepsUpvalue)
	e.uv(uint64(len(rc.Code)))
	for _, w := range rc.Code {
		e.u64(uint64(w))
	}
	e.uv(uint64(rc.NumRegs))
	e.uv(uint64(len(rc.Lines)))
	prevPC := uint32(0)
	prevPos := int32(0)
	for _, l := range rc.Lines {
		e.sv(int64(int32(l.PC - prevPC)))
		e.sv(int64(l.Pos - prevPos))
		prevPC, prevPos = l.PC, l.Pos
	}
	uvs(e, rc.SiteName)
	e.sv(int64(rc.This))
	e.uv(uint64(rc.Params))
	e.uv(uint64(rc.Inits))
	e.uv(uint64(len(rc.Caps)))
	for _, c := range rc.Caps {
		// nil marks a constant that is no function: kept apart from an empty list
		if c == nil {
			e.uv(0)
			continue
		}
		e.uv(uint64(len(c)) + 1)
		for _, v := range c {
			e.uv(uint64(v))
		}
	}
	e.uv(uint64(rc.CallSites))
	uvs(e, rc.Aux)
	uvs(e, rc.Marks)
	e.uv(uint64(len(rc.Switches)))
	for _, sw := range rc.Switches {
		e.uv(uint64(len(sw)))
		for _, c := range sw {
			e.u8(c.Kind)
			e.f64(c.Num)
			e.str(c.Str)
			e.uv(uint64(c.K))
			e.uv(uint64(c.To))
		}
	}
	e.uv(uint64(len(rc.Literals)))
	for _, lit := range rc.Literals {
		e.uv(uint64(len(lit)))
		for _, el := range lit {
			e.u8(el.Kind)
			e.uv(uint64(el.K))
		}
	}
	e.uv(uint64(len(rc.ObjKeys)))
	for _, k := range rc.ObjKeys {
		uvs(e, k)
	}
	e.uv(uint64(len(rc.ObjKeysHash)))
	for _, h := range rc.ObjKeysHash {
		e.u64(h)
	}
	uvs(e, rc.FarNames)
	e.uv(uint64(len(rc.LocalReg)))
	e.bool8(rc.LocalReg != nil)
	for _, r := range rc.LocalReg {
		e.sv(int64(r))
	}
	e.uv(uint64(len(rc.Handlers)))
	for _, h := range rc.Handlers {
		uvs(e, h.Ranges)
		e.uv(uint64(h.To))
		e.uv(uint64(h.Reg))
		e.bool8(h.Catches)
	}
	uvs(e, rc.BackLive)
	e.u8(uint8(rc.Leaf))
	e.sv(int64(rc.PureTail))
	e.uv(uint64(len(rc.Stores)))
	for _, s := range rc.Stores {
		e.uv(uint64(s.Site))
		e.uv(uint64(s.Param))
		e.bool8(s.Zero)
	}
	if rc.Forward == nil {
		e.u8(0)
	} else {
		e.u8(1)
		fp := rc.Forward
		e.uv(uint64(fp.Method))
		e.uv(uint64(fp.Fn))
		e.bool8(fp.Call)
		e.uv(uint64(len(fp.Args)))
		for _, a := range fp.Args {
			e.sv(int64(a.Param))
			e.u64(uint64(a.Load))
		}
	}
	strs(e, rc.Names)
	e.constants(rc.Constants)
	e.uv(uint64(rc.PropSites))
	e.u8(rc.SkipInit)
}
