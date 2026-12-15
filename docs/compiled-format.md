# Compiled-code container (stage 3a)

A compiled module saved as bytes, loaded without parsing or compiling. Code: `internal/bytecode/codec.go`
(encoder, header), `codec_dec.go` (decoder), `compiled.go` (module API and `CodeStore`).
Modelled on V8's code cache header and Hermes' sectioned file.

## Trust

A file is only ever produced by this engine's compiler from a source text, and the instructions are not
verified when loaded. The header makes a stale or mismatched file unusable; the checksum guards corruption.
It does not authenticate: keep files where only the host can write them.

## Layout (all integers little-endian)

| offset | size | field |
|---|---|---|
| 0 | 4 | magic `WQJC` |
| 4 | 2 | format version (`CodecVersion`) |
| 6 | 2 | reserved, must be 0 |
| 8 | 8 | engine fingerprint: SHA-256 of `CodecVersion`, the register-op count and names, the opcode count, and the layout (field names and types) of every struct the format carries (Function, RegCode, Constant, ...). Any compiler or instruction-set change makes old files unusable. |
| 16 | 16 | first 16 bytes of SHA-256 of the source text |
| 32 | 8 | options hash: FNV-1a of module name, node-quirks flag, kind (module) |
| 40 | 4 | payload length |
| 44 | 4 | CRC-32C of the payload |
| 48 | | payload |

## Payload

All counts are unsigned varints; signed values zig-zag varints; a slice length is written `0` for nil and
`len+1` otherwise (the VM tells nil from empty, e.g. class field initializers).

1. string table: count, each length, then all bytes. Every name and string appears once; later records hold indices.
   The decoder makes one copy of the payload and the strings are substrings of it.
2. script table: name, eval origin, referrer, source-comment urls, line/column offset. The script text is the
   caller's source (hash-verified), never stored.
3. function table, post-order (a function refers only to smaller indices: no cycles). Per function: scalar fields,
   28 flags as a bit set, source name, start, trace name, `Text` (as a length at `Start` in the source in nearly
   all cases), constants (number as 8 bytes; string/bigint; function by index; regexp source and flags: compiled
   regexp programs are rebuilt by the runtime's cache), names, locals, upvalues, eval scopes, tagged template
   strings, then the register code as a length-prefixed blob: instruction words (8 bytes each), line table
   (delta coded: debug info, decoded with the function), site names, register counts, capture lists, switch
   tables, literals, object-literal keys and hashes, handlers, leaf plans, and the constants, names and property
   sites the register compiler added.
4. roots (module body, init function) and the caller's meta block (imports, exports, star exports, requests).

## Decoder safety

Bounds-checked reader with a sticky error; every count is checked against the bytes left (each element takes
at least one byte), so no allocation is sized from an untrusted number beyond the input's own size; indices are
range-checked; no `unsafe`; no recursion (flat function table); a last-resort `recover` turns a decoder bug into
an error. Register code blobs are decoded lazily by default (when the function first runs); the checksum covers
them. `Verify` and the fuzz target decode everything eagerly. A blob that fails lazily (only possible for a
file whose checksum was repaired after tampering) leaves that function without code, which the VM reports as an
internal error.

## Not supported (falls back to compiling)

Code compiled for a debugger; typed (asm.js) register code; a script whose text is not the source. Scripts run by `Eval`/`EvalFile` (long ones) use the same container with options kind `script`, one root and no meta block
(`CompileScriptBytes`); eval code is not covered. `EncodeUnit` returns an error wrapping `ErrUnsupported`, and
the public API wraps it as `ErrCompiledModule`.
