package compiler

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/lhaig/intent/internal/backend"
	"github.com/lhaig/intent/internal/checker"
	"github.com/lhaig/intent/internal/ir"
	"github.com/lhaig/intent/internal/parser"
)

// WASITarget is the command ABI for building WebAssembly executables.
const WASITarget = "wasm-wasi"

// getBackend returns the appropriate backend for the given target
func getBackend(target string) (backend.Backend, error) {
	switch target {
	case "rust", WASITarget:
		return &backend.RustBackend{}, nil
	case "js":
		return &backend.JSBackend{}, nil
	default:
		return nil, fmt.Errorf("unknown target: %s", target)
	}
}

// getBinaryBackend returns a binary backend for targets that produce binary output
func getBinaryBackend(target string) (backend.BinaryBackend, error) {
	switch target {
	case "wasm":
		return &backend.WasmBackend{}, nil
	default:
		return nil, fmt.Errorf("unknown binary target: %s", target)
	}
}

// asyncFunctionNames returns the names of any async functions in the program.
// Used to reject async code when targeting WASM (which has no runtime).
func asyncFunctionNames(prog *ir.Program) []string {
	var names []string
	for _, mod := range prog.Modules {
		for _, f := range mod.Functions {
			if f.IsAsync {
				names = append(names, f.Name)
			}
		}
	}
	return names
}

// externFunctionNames returns the names of any extern (FFI) function
// declarations across the program. Used to reject FFI on non-Rust targets.
// Phase 15 / ADR 0028.
func externFunctionNames(prog *ir.Program) []string {
	var names []string
	for _, mod := range prog.Modules {
		for _, ext := range mod.ExternFunctions {
			names = append(names, ext.Name)
		}
	}
	return names
}

// testNames returns the names of any in-language tests across the program.
// Used to reject test declarations on the wasm target (phase 16 / ADR 0029):
// WASM has no exception model, no async runtime, and limited surface for an
// assertion-message channel — implementing a real test runner for WASM is
// deferred to a future phase. Tests should target rust or js.
func testNames(prog *ir.Program) []string {
	var names []string
	for _, mod := range prog.Modules {
		for _, t := range mod.Tests {
			names = append(names, t.Name)
		}
	}
	return names
}

// getFileExtension returns the file extension for the given target
func getFileExtension(target string) string {
	switch target {
	case "rust":
		return ".rs"
	case "js":
		return ".js"
	case "wasm":
		return ".wasm"
	default:
		return ""
	}
}

// EmitToTarget compiles source to the given target and writes output file.
// Phase 22 / ADR 0033: opts carries --release and --strip-contracts.
// Zero-value opts preserves pre-Phase-22 behaviour.
func EmitToTarget(source, target, baseName string, opts backend.BuildOptions) error {
	// Parse
	p := parser.New(source)
	prog := p.Parse()
	if p.Diagnostics().HasErrors() {
		return fmt.Errorf("compilation errors:\n%s", p.Diagnostics().Format("input"))
	}

	// Type check
	checkResult := checker.CheckWithResult(prog)
	if checkResult.Diagnostics.HasErrors() {
		return fmt.Errorf("compilation errors:\n%s", checkResult.Diagnostics.Format("input"))
	}

	mod := ir.Lower(prog, checkResult)
	return emitToTarget(&ir.Program{Modules: []*ir.Module{mod}}, target, baseName, opts, false)
}

// EmitProjectToTarget compiles a multi-file project to the given target and writes output file
func EmitProjectToTarget(entryPath, target, baseName string, opts backend.BuildOptions) error {
	// Create module registry
	registry, err := NewModuleRegistry(entryPath)
	if err != nil {
		return fmt.Errorf("failed to initialize module registry: %w", err)
	}

	// Discover all dependencies
	diag, err := registry.DiscoverDependencies()
	if err != nil {
		return fmt.Errorf("failed to discover dependencies: %w", err)
	}
	if diag.HasErrors() {
		return fmt.Errorf("discovery errors:\n%s", diag.Format(entryPath))
	}

	// Topological sort
	sortedPaths, err := registry.TopologicalSort()
	if err != nil {
		return fmt.Errorf("failed to sort dependencies: %w", err)
	}

	// Cross-file type checking
	allModules := registry.AllModules()
	checkResult := checker.CheckAll(allModules, sortedPaths, registry.PackageDirs())
	if checkResult.Diagnostics.HasErrors() {
		return fmt.Errorf("compilation errors:\n%s", checkResult.Diagnostics.Format(entryPath))
	}

	prog := ir.LowerAll(allModules, sortedPaths, checkResult, registry.PackageDirs())
	return emitToTarget(prog, target, baseName, opts, true)
}

func emitToTarget(prog *ir.Program, target, baseName string, opts backend.BuildOptions, multi bool) error {
	switch target {
	case "wasm", WASITarget:
		if names := asyncFunctionNames(prog); len(names) > 0 {
			return fmt.Errorf("async functions are not supported on the wasm target (found: %v); use --target rust or --target js", names)
		}
		if names := externFunctionNames(prog); len(names) > 0 {
			return fmt.Errorf("extern (Rust FFI) declarations are not supported on the wasm target (found: %v); use --target rust", names)
		}
	case "js":
		if names := externFunctionNames(prog); len(names) > 0 {
			return fmt.Errorf("extern (Rust FFI) declarations are not supported on the js target (found: %v); use --target rust", names)
		}
	}

	outPath := baseName + getFileExtension(target)
	if target == "wasm" {
		if names := testNames(prog); len(names) > 0 {
			return fmt.Errorf("test declarations are not supported on the wasm target (found: %v); use --target rust or --target js (phase 16 / ADR 0029)", names)
		}
		backend, err := getBinaryBackend(target)
		if err != nil {
			return err
		}
		return writeTargetOutput(outPath, backend.GenerateAllBytes(prog, opts), multi)
	}

	backend, err := getBackend(target)
	if err != nil {
		return err
	}
	var source string
	if multi {
		source = backend.GenerateAll(prog, opts)
	} else {
		source = backend.Generate(prog.Modules[0], opts)
	}
	if target == WASITarget {
		return BuildWASIFromRust(source, baseName)
	}
	return writeTargetOutput(outPath, []byte(source), multi)
}

func writeTargetOutput(path string, data []byte, multi bool) error {
	if err := os.WriteFile(path, data, 0644); err != nil {
		return fmt.Errorf("failed to write output file: %w", err)
	}
	if multi {
		fmt.Printf("Wrote %s (multi-file)\n", path)
	} else {
		fmt.Printf("Wrote %s\n", path)
	}
	return nil
}

// WriteSelfHostedWasm decodes the Intent emitter's stdout into a bare module.
// Codepoints 0–255 represent bytes. A float token holds its original decimal
// spelling so it gets the same correctly rounded encoding on any host.
func WriteSelfHostedWasm(encoded, baseName string) error {
	result := make([]byte, 0, len(encoded))
	for encoded != "" {
		character, width := utf8.DecodeRuneInString(encoded)
		encoded = encoded[width:]
		switch {
		case character <= 255:
			result = append(result, byte(character))
		case character == 256:
			literal, rest, ok := strings.Cut(encoded, "\u0101")
			if !ok {
				return fmt.Errorf("unterminated float literal in self-hosted WebAssembly output")
			}
			value, err := strconv.ParseFloat(literal, 64)
			if err != nil {
				return fmt.Errorf("invalid float literal in self-hosted WebAssembly output: %w", err)
			}
			result = binary.LittleEndian.AppendUint64(result, math.Float64bits(value))
			encoded = rest
		default:
			return fmt.Errorf("unexpected codepoint %U in self-hosted WebAssembly output", character)
		}
	}
	if !bytes.HasPrefix(result, []byte("\x00asm\x01\x00\x00\x00")) {
		return fmt.Errorf("invalid self-hosted WebAssembly module header")
	}
	return writeTargetOutput(baseName+".wasm", result, false)
}

// BuildToTarget compiles source to the given target and produces a binary.
// Phase 22 / ADR 0033: opts carries --release and --strip-contracts.
func BuildToTarget(source, target, baseName string, opts backend.BuildOptions) error {
	switch target {
	case "rust":
		return Build(source, baseName, opts)
	case "js", "wasm", WASITarget:
		return EmitToTarget(source, target, baseName, opts)
	default:
		return fmt.Errorf("unknown target: %s", target)
	}
}

// BuildProjectToTarget compiles a multi-file project to the given target and produces a binary
func BuildProjectToTarget(entryPath, target, baseName string, opts backend.BuildOptions) error {
	switch target {
	case "rust":
		return BuildProject(entryPath, baseName, opts)
	case "js", "wasm", WASITarget:
		return EmitProjectToTarget(entryPath, target, baseName, opts)
	default:
		return fmt.Errorf("unknown target: %s", target)
	}
}

// BuildWASIFromRust links the generated Rust with the WASI preview 1 runtime.
// Use the same crate and relative source names in both bootstrap stages so
// source locations embedded by rustc are independent of the temporary path.
func BuildWASIFromRust(rustSource, baseName string) error {
	tmpDir, err := os.MkdirTemp("", "intent-wasi-build-*")
	if err != nil {
		return fmt.Errorf("failed to create WASI build directory: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	if err := os.WriteFile(filepath.Join(tmpDir, "main.rs"), []byte(rustSource), 0644); err != nil {
		return fmt.Errorf("failed to write WASI build input: %w", err)
	}
	rustc := os.Getenv("RUSTC")
	if rustc == "" {
		rustc = "rustc"
	}
	cmd := exec.Command(rustc, "--target", "wasm32-wasip1", "--edition", "2021",
		"--crate-name", "intent_output", "-C", "opt-level=3", "-C", "strip=debuginfo",
		"main.rs", "-o", "intent_output.wasm")
	cmd.Dir = tmpDir
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("WASI build failed: %w (Rust target required: rustup target add wasm32-wasip1)\n%s", err, output)
	}

	wasmBytes, err := os.ReadFile(filepath.Join(tmpDir, "intent_output.wasm"))
	if err != nil {
		return fmt.Errorf("failed to read WASI executable: %w", err)
	}
	return writeTargetOutput(baseName+".wasm", wasmBytes, false)
}
