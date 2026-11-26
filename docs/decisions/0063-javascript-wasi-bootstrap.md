# 0063: JavaScript and WebAssembly toolchain bootstraps

**Date:** 2026-11-26

**Status:** accepted

**Phase:** Milestone 9 follow-up

## Context

The Intent-written emitter bootstrapped the toolchain on Rust. The JavaScript
backend already had the execution support needed by the four tools. The bare
WebAssembly backend exposes functions and memory for embedding. The command-line
tools additionally need arguments, file reads, stdout, and exit status.

## Decision

The Intent compiler generates JavaScript from the shared IR. Its JavaScript
JSDoc uses source type names when lowering has assigned a mangled symbol. Generic
specializations have one canonical symbol across modules. The parser, formatter,
and emitters preserve integer literal digits separately from the host's numeric
representation.

The Intent compiler also emits bare WebAssembly binaries from the same IR for
embedding. This keeps the functions-and-memory ABI, with compatible scalar
signatures, structured control flow, and UTF-8 string data. The CLI decodes the
emitter's stdout and converts decimal float literals to IEEE 754 bytes with the
same conversion as the Go emitter. Both compilers resolve calls after assigning
function indices, so forward references work. The bare Intent emitter reports
unsupported constructs, including collections and in-language tests.

Use the WASI preview 1 command ABI for WebAssembly toolchain executables.
`intentc build --target wasm --wasi` selects it for an Intent entry program.
The Go or Intent compiler emits Rust and the common linker step invokes Rust's
`wasm32-wasip1` target. The linker uses a fixed crate name and relative source
path so the artifacts can be compared byte-for-byte. This mode covers
synchronous programs that use the Rust standard library.

`make bootstrap-stage3-js` and `make bootstrap-stage3-wasm` execute each stage's
compiler on the selected target. Stage2 builds stage3, then stage3 builds the
formatter, checker, linter, and compiler. Both gates compare the target files
with the Go stage1 builds, run the reproduced tools on an example, and exercise
an embedding module compiled by stage3. Node.js provides the JavaScript runtime
and the WASI preview 1 host for these gates.
