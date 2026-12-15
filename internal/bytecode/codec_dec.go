package bytecode

import (
	"encoding/binary"
	"hash/crc32"
	"math"
)

// reader is a bounds-checked cursor over the payload. The first failure is
// sticky: every later read returns zero, so a decode runs to the end of its
// function and is checked once.
type reader struct {
	s    string
	p    int
	err  error
	strs []string
	// eager decodes register code at load; u is what lazy decoders share.
	eager bool
	u     *unit
}

// unit is a decode's functions, read by the lazy decoders of its register
// code: a function's code refers only to functions before it.
type unit struct {
	fns  []*Function
	slab []Function // the functions, in one allocation
	lazy []RegLater // their lazy register code, ditto
}

func (r *reader) fail(msg string) {
	if r.err == nil {
		r.err = corrupt("%s at offset %d", msg, r.p)
	}
}

func (r *reader) remaining() int { return len(r.s) - r.p }

func (r *reader) u8() uint8 {
	if r.p >= len(r.s) {
		r.fail("truncated")
		return 0
	}
	v := r.s[r.p]
	r.p++
	return v
}

func (r *reader) uv() uint64 {
	var v uint64
	for shift := uint(0); shift < 70; shift += 7 {
		if r.p >= len(r.s) {
			r.fail("truncated varint")
			return 0
		}
		b := r.s[r.p]
		r.p++
		if shift == 63 && b > 1 {
			r.fail("varint overflow")
			return 0
		}
		v |= uint64(b&0x7f) << shift
		if b < 0x80 {
			return v
		}
	}
	r.fail("varint too long")
	return 0
}

func (r *reader) sv() int64 {
	u := r.uv()
	return int64(u>>1) ^ -int64(u&1)
}

// small reads an unsigned value that must fit the given maximum.
func (r *reader) small(max uint64) uint64 {
	v := r.uv()
	if v > max {
		r.fail("value out of range")
		return 0
	}
	return v
}

func (r *reader) i32() int32 {
	v := r.sv()
	if v < math.MinInt32 || v > math.MaxInt32 {
		r.fail("int32 out of range")
		return 0
	}
	return int32(v)
}

func (r *reader) u32() uint32 { return uint32(r.small(math.MaxUint32)) }
func (r *reader) u16() uint16 { return uint16(r.small(math.MaxUint16)) }

func (r *reader) u64() uint64 {
	if r.remaining() < 8 {
		r.fail("truncated")
		return 0
	}
	s := r.s[r.p : r.p+8]
	r.p += 8
	return uint64(s[0]) | uint64(s[1])<<8 | uint64(s[2])<<16 | uint64(s[3])<<24 |
		uint64(s[4])<<32 | uint64(s[5])<<40 | uint64(s[6])<<48 | uint64(s[7])<<56
}

func (r *reader) f64() float64 { return math.Float64frombits(r.u64()) }

// count reads an element count where each element takes at least min bytes
// of what is left, so that no allocation can be larger than the input.
func (r *reader) count(min int) int {
	n := r.uv()
	if r.err != nil {
		return 0
	}
	if n > uint64(r.remaining()/min) {
		r.fail("count exceeds input")
		return 0
	}
	return int(n)
}

func (r *reader) flags() uint64 { return r.uv() }

func (r *reader) str() string {
	i := r.uv()
	if r.err != nil {
		return ""
	}
	if i >= uint64(len(r.strs)) {
		r.fail("string index")
		return ""
	}
	return r.strs[i]
}

// ln reads a length written by the encoder's ln: ok is false for nil.
func (r *reader) ln(min int) (n int, ok bool) {
	v := r.uv()
	if r.err != nil || v == 0 {
		return 0, false
	}
	v--
	if v > uint64(r.remaining()/min) {
		r.fail("count exceeds input")
		return 0, false
	}
	return int(v), true
}

func rdStrs(r *reader) []string {
	n, ok := r.ln(1)
	if !ok {
		return nil
	}
	out := make([]string, n)
	for i := range out {
		out[i] = r.str()
	}
	return out
}

func rdUvs[T ~uint8 | ~uint16 | ~uint32](r *reader, max uint64) []T {
	n := r.count(1)
	if n == 0 {
		return nil
	}
	out := make([]T, n)
	for i := range out {
		out[i] = T(r.small(max))
	}
	return out
}

// DecodeUnit reads a file EncodeUnit wrote for the same source and opts. It
// returns the root functions in the order they were given, and the meta
// block. Every failure wraps ErrCorrupt; it never panics on any input.
//
// With eager false, each function's register code stays undecoded until the
// function first runs (a lazy RegLater, as the compiler's own); its bytes are
// covered by the checksum but not parsed, so a file whose checksum was
// recomputed after tampering can fail then, as an internal error of the
// function, not at load. Eager decodes all of it now.
func DecodeUnit(data []byte, source string, opts uint64, eager bool) (roots []*Function, meta []byte, err error) {
	if err := CheckHeader(data, source, opts); err != nil {
		return nil, nil, err
	}
	payload := string(data[headerSize:]) // one copy: every string below is a substring of it
	r := &reader{s: payload, eager: eager, u: &unit{}}
	defer func() {
		// A last resort: a decoder bug must not take the host down. The
		// fuzz target keeps this from firing.
		if x := recover(); x != nil {
			roots, meta, err = nil, nil, corrupt("decoder panic: %v", x)
		}
	}()
	// string table
	n := r.count(1)
	lens := make([]int, n)
	total := 0
	for i := range lens {
		l := r.uv()
		if r.err != nil {
			break
		}
		if l > uint64(len(payload)) {
			r.fail("string length")
			break
		}
		lens[i] = int(l)
		total += int(l)
		if total > len(payload) {
			r.fail("string table size")
			break
		}
	}
	if r.err != nil {
		return nil, nil, r.err
	}
	r.strs = make([]string, n)
	for i, l := range lens {
		if r.remaining() < l {
			return nil, nil, corrupt("string table truncated")
		}
		r.strs[i] = payload[r.p : r.p+l]
		r.p += l
	}
	// scripts
	ns := r.count(5)
	scripts := make([]*Script, ns)
	for i := range scripts {
		s := NewScript(r.str(), source)
		s.EvalOrigin = r.str()
		s.Referrer = r.str()
		if r.u8() == 1 {
			s.Comments = &SourceComments{SourceURL: r.str(), SourceMapURL: r.str()}
		}
		lo, co := r.i32(), r.i32()
		s.SetOffset(lo, co)
		scripts[i] = s
	}
	nf := r.count(8)
	if nf > maxUnitFuncs {
		r.fail("too many functions")
	}
	r.u.fns = make([]*Function, 0, nf)
	r.u.slab = make([]Function, nf)
	r.u.lazy = make([]RegLater, nf)
	for i := 0; i < nf && r.err == nil; i++ {
		r.u.fns = append(r.u.fns, r.function(source, scripts, r.u.fns))
	}
	fns := r.u.fns
	nr := r.count(1)
	roots = make([]*Function, 0, nr)
	for i := 0; i < nr && r.err == nil; i++ {
		x := r.uv()
		if x >= uint64(len(fns)) {
			r.fail("root index")
			break
		}
		roots = append(roots, fns[x])
	}
	ml := r.count(1)
	if r.err == nil {
		meta = []byte(r.s[r.p : r.p+ml])
		r.p += ml
	}
	if r.err == nil && r.remaining() != 0 {
		r.fail("trailing bytes")
	}
	if r.err != nil {
		return nil, nil, r.err
	}
	return roots, meta, nil
}

// CheckHeader verifies a file's header against the source and options, and
// its payload's checksum, without decoding it.
func CheckHeader(data []byte, source string, opts uint64) error {
	if len(data) < headerSize || string(data[:4]) != codecMagic {
		return corrupt("not a compiled-code file")
	}
	if binary.LittleEndian.Uint16(data[4:]) != CodecVersion || data[6] != 0 || data[7] != 0 {
		return corrupt("format version")
	}
	if binary.LittleEndian.Uint64(data[8:]) != Fingerprint() {
		return corrupt("engine fingerprint (file is from another engine version)")
	}
	if h := SourceHash(source); string(data[16:32]) != string(h[:]) {
		return corrupt("source hash")
	}
	if binary.LittleEndian.Uint64(data[32:]) != opts {
		return corrupt("options")
	}
	if uint64(binary.LittleEndian.Uint32(data[40:])) != uint64(len(data)-headerSize) {
		return corrupt("payload length")
	}
	if crc32.Checksum(data[headerSize:], crcTable) != binary.LittleEndian.Uint32(data[44:]) {
		return corrupt("checksum")
	}
	return nil
}

// FixChecksum recomputes a file's checksum after its payload was edited; the
// fuzz tests use it so that mutations reach the decoder.
func FixChecksum(data []byte) {
	if len(data) >= headerSize {
		binary.LittleEndian.PutUint32(data[40:], uint32(len(data)-headerSize))
		binary.LittleEndian.PutUint32(data[44:], crc32.Checksum(data[headerSize:], crcTable))
	}
}

func (r *reader) constants(fns []*Function) []Constant {
	n, ok := r.ln(2)
	if !ok {
		return nil
	}
	out := make([]Constant, n)
	for i := range out {
		c := &out[i]
		c.Kind = ConstKind(r.u8())
		switch c.Kind {
		case ConstNumber:
			c.Num = r.f64()
		case ConstString, ConstBigInt:
			c.Str = r.str()
		case ConstFunction:
			x := r.uv()
			if x >= uint64(len(fns)) {
				r.fail("function index")
				return out
			}
			c.Fn = fns[x]
		case ConstRegExp:
			c.Str = r.str()
			c.Flags = r.str()
		default:
			r.fail("constant kind")
			return out
		}
	}
	return out
}

func (r *reader) function(source string, scripts []*Script, fns []*Function) *Function {
	f := &r.u.slab[len(fns)]
	f.Name = r.str()
	f.ParamCount = int(r.small(1 << 30))
	f.Length = int(r.small(1 << 30))
	f.LocalCount = int(r.small(1 << 30))
	b := r.flags()
	bit := func() bool { v := b&1 != 0; b >>= 1; return v }
	f.Strict, f.Async, f.Generator, f.HasRest, f.HasSimpleParams, f.UsesArguments = bit(), bit(), bit(), bit(), bit(), bit()
	f.MappedArguments, f.ForwardsArguments, f.ParamsAreLexical, f.CapturesByValue, f.UsesThis = bit(), bit(), bit(), bit(), bit()
	f.UsesNewTarget, f.CoerceThis, f.DirectCall, f.ReturnsReceiver, f.HasTailCall, f.IsExprBody = bit(), bit(), bit(), bit(), bit(), bit()
	f.IsModule, f.TopLevel, f.HasDirectEval, f.Anonymous, f.AssignsParams, f.MakesArguments = bit(), bit(), bit(), bit(), bit(), bit()
	f.SuperForwards, f.ArrowThisValue, f.FrameCallee, f.ReadsMaker, f.HasYieldStar = bit(), bit(), bit(), bit(), bit()
	f.Kind = FuncKind(r.u8())
	f.ThisProps = r.u8()
	f.PropSites = r.u32()
	f.Source = r.str()
	f.Start = r.i32()
	f.TraceName = r.str()
	if si := r.uv(); si != 0 {
		if si > uint64(len(scripts)) {
			r.fail("script index")
			return f
		}
		f.Script = scripts[si-1]
	}
	switch r.u8() {
	case 0:
	case 1:
		l := r.uv()
		if r.err == nil {
			if f.Start < 0 || l > uint64(len(source)) || int(f.Start) > len(source)-int(l) {
				r.fail("text range")
				return f
			}
			f.Text = source[f.Start : int(f.Start)+int(l)]
		}
	case 2:
		f.Text = r.str()
	default:
		r.fail("text kind")
	}
	f.Constants = r.constants(fns)
	f.Names = rdStrs(r)
	if n, ok := r.ln(2); ok {
		f.Locals = make([]LocalDesc, n)
		for i := range f.Locals {
			l := &f.Locals[i]
			l.Name = r.str()
			b := r.flags()
			l.Mutable, l.TDZ, l.Captured = b&1 != 0, b&2 != 0, b&4 != 0
		}
	}
	if n, ok := r.ln(4); ok {
		f.Upvalues = make([]UpvalueDesc, n)
		for i := range f.Upvalues {
			u := &f.Upvalues[i]
			b := r.flags()
			u.FromParent, u.Mutable, u.TDZ, u.FuncSelf, u.ByValue, u.Assigned = b&1 != 0, b&2 != 0, b&4 != 0, b&8 != 0, b&16 != 0, b&32 != 0
			u.Index = r.u32()
			u.Name = r.str()
			u.WithDepth = int(r.small(1 << 30))
		}
	}
	if n, ok := r.ln(4); ok {
		f.EvalScopes = make([]EvalScope, n)
		for i := range f.EvalScopes {
			s := &f.EvalScopes[i]
			if nb := r.count(4); nb > 0 {
				s.Bindings = make([]EvalBinding, nb)
				for j := range s.Bindings {
					bd := &s.Bindings[j]
					bd.Name = r.str()
					b := r.flags()
					bd.FromLocal, bd.Mutable, bd.TDZ, bd.FuncSelf, bd.VarScoped, bd.Lexical = b&1 != 0, b&2 != 0, b&4 != 0, b&8 != 0, b&16 != 0, b&32 != 0
					bd.Index = r.u32()
					bd.WithDepth = int(r.small(1 << 30))
				}
			}
			s.WithDepth = int(r.small(1 << 30))
			b := r.flags()
			s.Strict, s.AllowSuperProp, s.AllowSuperCall, s.AllowNewTarget, s.VarScopeIsGlobal, s.InFieldInit, s.InClassBody =
				b&1 != 0, b&2 != 0, b&4 != 0, b&8 != 0, b&16 != 0, b&32 != 0, b&64 != 0
			if np := r.count(2); np > 0 {
				s.PrivateNames = make([]EvalPrivateName, np)
				for j := range s.PrivateNames {
					s.PrivateNames[j] = EvalPrivateName{Name: r.str(), Hidden: r.str()}
				}
			}
			s.ArgumentNames = rdStrs(r)
		}
	}
	if n, ok := r.ln(3); ok {
		f.Templates = make([]TemplateStrings, n)
		for i := range f.Templates {
			t := &f.Templates[i]
			t.Cooked = rdStrs(r)
			if nv := r.count(1); nv > 0 {
				t.CookedValid = make([]bool, nv)
				for j := range t.CookedValid {
					t.CookedValid[j] = r.u8() == 1
				}
			}
			t.Raw = rdStrs(r)
		}
	}
	switch r.u8() {
	case 0:
	case 1:
		f.Reg = RegNone()
	case 2:
		n := r.count(1)
		if r.err != nil {
			return f
		}
		blob := r.s[r.p : r.p+n]
		r.p += n
		sub := func() (*RegCode, error) {
			rr := &reader{s: blob, strs: r.strs, u: r.u}
			rc := rr.regcode(rr.u.fns)
			if rr.err == nil && rr.remaining() != 0 {
				rr.fail("trailing bytes in register code")
			}
			return rc, rr.err
		}
		if r.eager {
			rc, err := sub()
			if err != nil {
				r.err = err
				return f
			}
			f.Reg = RegReady(rc)
		} else {
			l := &r.u.lazy[len(fns)]
			f.Reg = l
			l.make = (func() (rc *RegCode) {
				defer func() {
					if recover() != nil {
						rc = nil
					}
				}()
				rc, err := sub()
				if err != nil {
					return nil
				}
				return rc
			})
		}
	default:
		r.fail("register code kind")
	}
	return f
}

func (r *reader) regcode(fns []*Function) *RegCode {
	rc := &RegCode{}
	b := r.flags()
	rc.Wide, rc.UsesArguments, rc.ForwardsArguments, rc.KeepsArgs, rc.ThisRef, rc.PureCalls, rc.StepsUpvalue =
		b&1 != 0, b&2 != 0, b&4 != 0, b&8 != 0, b&16 != 0, b&32 != 0, b&64 != 0
	if n := r.count(8); n > 0 {
		rc.Code = make([]RInstr, n)
		for i := range rc.Code {
			rc.Code[i] = RInstr(r.u64())
		}
	}
	rc.NumRegs = int(r.small(1 << 30))
	if n := r.count(2); n > 0 {
		rc.Lines = make([]SourceLoc, n)
		pc, pos := uint32(0), int32(0)
		for i := range rc.Lines {
			pc += uint32(int32(r.sv()))
			pos += int32(r.sv())
			rc.Lines[i] = SourceLoc{PC: pc, Pos: pos}
		}
	}
	rc.SiteName = rdUvs[uint32](r, math.MaxUint32)
	rc.This = int(r.sv())
	rc.Params = int(r.small(1 << 30))
	rc.Inits = int(r.small(1 << 30))
	if n := r.count(1); n > 0 {
		rc.Caps = make([][]uint16, n)
		for i := range rc.Caps {
			m := r.uv()
			if m == 0 || r.err != nil {
				continue
			}
			m--
			if m > uint64(r.remaining()) {
				r.fail("count exceeds input")
				break
			}
			c := make([]uint16, m)
			for j := range c {
				c[j] = r.u16()
			}
			rc.Caps[i] = c
		}
	}
	rc.CallSites = int(r.small(1 << 30))
	rc.Aux = rdUvs[uint32](r, math.MaxUint32)
	rc.Marks = rdUvs[uint8](r, math.MaxUint8)
	if n := r.count(1); n > 0 {
		rc.Switches = make([][]SwitchCase, n)
		for i := range rc.Switches {
			m := r.count(12)
			if m > 0 {
				sw := make([]SwitchCase, m)
				for j := range sw {
					sw[j] = SwitchCase{Kind: r.u8(), Num: r.f64(), Str: r.str(), K: r.u32(), To: r.u32()}
				}
				rc.Switches[i] = sw
			}
		}
	}
	if n := r.count(1); n > 0 {
		rc.Literals = make([][]LitElem, n)
		for i := range rc.Literals {
			m := r.count(2)
			if m > 0 {
				l := make([]LitElem, m)
				for j := range l {
					l[j] = LitElem{Kind: r.u8(), K: r.u32()}
				}
				rc.Literals[i] = l
			}
		}
	}
	if n := r.count(1); n > 0 {
		rc.ObjKeys = make([][]uint32, n)
		for i := range rc.ObjKeys {
			rc.ObjKeys[i] = rdUvs[uint32](r, math.MaxUint32)
		}
	}
	if n := r.count(8); n > 0 {
		rc.ObjKeysHash = make([]uint64, n)
		for i := range rc.ObjKeysHash {
			rc.ObjKeysHash[i] = r.u64()
		}
	}
	rc.FarNames = rdUvs[uint32](r, math.MaxUint32)
	n := r.count(1)
	if r.flags() != 0 {
		rc.LocalReg = make([]int32, n)
		for i := range rc.LocalReg {
			rc.LocalReg[i] = r.i32()
		}
	} else if n != 0 {
		r.fail("local registers")
	}
	if n := r.count(4); n > 0 {
		rc.Handlers = make([]RHandler, n)
		for i := range rc.Handlers {
			h := &rc.Handlers[i]
			h.Ranges = rdUvs[uint32](r, math.MaxUint32)
			h.To = r.u32()
			h.Reg = r.u16()
			h.Catches = r.flags()&1 != 0
		}
	}
	rc.BackLive = rdUvs[uint32](r, math.MaxUint32)
	rc.Leaf = LeafKind(r.u8())
	rc.PureTail = r.i32()
	if n := r.count(3); n > 0 {
		rc.Stores = make([]ThisStore, n)
		for i := range rc.Stores {
			rc.Stores[i] = ThisStore{Site: r.u16(), Param: r.u16(), Zero: r.flags()&1 != 0}
		}
	}
	switch r.u8() {
	case 0:
	case 1:
		fp := &ForwardPlan{Method: r.u16(), Fn: r.u16(), Call: r.flags()&1 != 0}
		if n := r.count(9); n > 0 {
			fp.Args = make([]ForwardArg, n)
			for i := range fp.Args {
				fp.Args[i] = ForwardArg{Param: r.i32(), Load: RInstr(r.u64())}
			}
		}
		rc.Forward = fp
	default:
		r.fail("forward plan")
	}
	rc.Names = rdStrs(r)
	rc.Constants = r.constants(fns)
	rc.PropSites = r.u32()
	rc.SkipInit = r.u8()
	return rc
}
