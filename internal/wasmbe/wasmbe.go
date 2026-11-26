// Package wasmbe generates WASM binary format directly from IR,
// without going through an intermediate Rust representation.
package wasmbe

import (
	"maps"
	"strconv"

	"github.com/lhaig/intent/internal/checker"
	"github.com/lhaig/intent/internal/ir"
	"github.com/lhaig/intent/internal/lexer"
)

// Generate produces a WASM binary module from a single IR module.
func Generate(mod *ir.Module) []byte {
	return GenerateAll(&ir.Program{Modules: []*ir.Module{mod}})
}

// GenerateAll produces a WASM binary module from a multi-module program.
func GenerateAll(prog *ir.Program) []byte {
	g := newGenerator()
	for _, mod := range prog.Modules {
		g.addModule(mod)
	}
	for _, declaration := range g.declarations {
		g.compileFunction(declaration)
	}
	return g.emit()
}

// funcSig represents a WASM function type signature.
type funcSig struct {
	params  []byte // value types
	results []byte // value types
}

type functionDeclaration struct {
	function *ir.Function
	prefix   string
}

// generator builds a WASM binary module.
type generator struct {
	types        []funcSig      // type section entries
	typeCache    map[string]int // sig string -> type index
	funcs        []int          // function section: type index per function
	exports      []wasmExport   // export section entries
	codes        [][]byte       // code section: encoded function bodies
	funcIndex    map[string]int // exported function name -> function index
	funcOrigins  map[string]int // unqualified imported function name -> function index
	declarations []functionDeclaration
	dataSegs     []dataSeg // data section entries
	dataOff      int       // next free offset in linear memory
}

type wasmExport struct {
	name  string
	kind  byte
	index int
}

type dataSeg struct {
	offset int
	data   []byte
}

func newGenerator() *generator {
	return &generator{
		typeCache:   make(map[string]int),
		funcIndex:   make(map[string]int),
		funcOrigins: make(map[string]int),
		dataOff:     1024, // start data after a 1KB stack area
	}
}

// typeIndex returns the type section index for a given signature, adding it if new.
func (g *generator) typeIndex(params, results []byte) int {
	key := sigKey(params, results)
	if idx, ok := g.typeCache[key]; ok {
		return idx
	}
	idx := len(g.types)
	g.types = append(g.types, funcSig{params: params, results: results})
	g.typeCache[key] = idx
	return idx
}

func sigKey(params, results []byte) string {
	return string(params) + "|" + string(results)
}

// typeForIR maps an IR type to a WASM value type.
func typeForIR(t *checker.Type) byte {
	if t == nil {
		return valI64
	}
	switch t.Name {
	case "Int":
		return valI64
	case "Float":
		return valF64
	case "Bool":
		return valI32
	case "Char":
		// Phase 31 / ADR 0041: Char is represented as i32 (codepoint).
		return valI32
	case "String":
		// Strings are represented as i32 pointers into linear memory
		return valI32
	default:
		// Entities, enums, arrays -> i32 pointer
		return valI32
	}
}

// addModule adds all functions from a module to the generator.
func (g *generator) addModule(mod *ir.Module) {
	prefix := ""
	if !mod.IsEntry {
		prefix = mod.Name + "_"
	}

	for _, fn := range mod.Functions {
		name := prefix + fn.Name
		if fn.IsEntry || fn.IsSpecialization {
			name = fn.Name
		}
		if _, exists := g.funcIndex[name]; fn.IsSpecialization && exists {
			continue
		}
		if _, exists := g.funcOrigins[fn.Name]; prefix != "" && !exists {
			g.funcOrigins[fn.Name] = len(g.funcs)
		}
		g.addFunction(name, prefix, fn)
	}

	// Trait declarations are pure interface definitions; nothing to emit.

	// Emit impl block methods as mangled standalone functions.
	// Each method becomes a function named "EntityName_MethodName" (with the
	// module prefix applied when the module is not the entry module).
	for _, impl := range mod.ImplBlocks {
		for _, method := range impl.Methods {
			// Convert the Method to a synthetic Function so we can reuse
			// addFunction without duplicating the entire compilation path.
			fn := &ir.Function{
				Name:       method.Name,
				IsEntry:    false,
				IsPublic:   true,
				Params:     method.Params,
				ReturnType: method.ReturnType,
				Requires:   method.Requires,
				Ensures:    method.Ensures,
				Body:       method.Body,
			}
			// Mangle: EntityName_MethodName, with the optional module prefix.
			mangledName := prefix + impl.EntityName + "_" + method.Name
			g.addFunction(mangledName, prefix, fn)
		}
	}
}

// addFunction registers a function's index before any bodies are emitted.
func (g *generator) addFunction(name, prefix string, fn *ir.Function) {
	// Build parameter types
	var paramTypes []byte
	for _, p := range fn.Params {
		paramTypes = append(paramTypes, typeForIR(p.Type))
	}

	// Build result types
	var resultTypes []byte
	if fn.ReturnType != nil && fn.ReturnType.Name != "Void" {
		resultTypes = append(resultTypes, typeForIR(fn.ReturnType))
	}

	// Get or create type index
	tidx := g.typeIndex(paramTypes, resultTypes)

	// Record function index
	fidx := len(g.funcs)
	g.funcIndex[name] = fidx
	g.funcs = append(g.funcs, tidx)

	// Export the function
	g.exports = append(g.exports, wasmExport{name: name, kind: exportFunc, index: fidx})
	g.declarations = append(g.declarations, functionDeclaration{function: fn, prefix: prefix})
}

func (g *generator) compileFunction(declaration functionDeclaration) {
	fn := declaration.function
	fc := &funcCompiler{
		gen:        g,
		fn:         fn,
		prefix:     declaration.prefix,
		localCount: len(fn.Params),
		localMap:   make(map[string]int),
		blockDepth: 0,
	}

	// Map parameters to local indices
	for i, p := range fn.Params {
		fc.localMap[p.Name] = i
	}

	body := fc.compileBody()
	g.codes = append(g.codes, body)
}

// emit produces the complete WASM binary.
func (g *generator) emit() []byte {
	var wasm []byte
	wasm = append(wasm, wasmMagic...)
	wasm = append(wasm, wasmVersion...)

	// Type section
	wasm = append(wasm, g.emitTypeSection()...)

	// Function section
	wasm = append(wasm, g.emitFunctionSection()...)

	// Memory section (1 page = 64KB)
	wasm = append(wasm, g.emitMemorySection()...)

	// Export section
	wasm = append(wasm, g.emitExportSection()...)

	// Code section
	wasm = append(wasm, g.emitCodeSection()...)

	// Data section (string literals etc.)
	if len(g.dataSegs) > 0 {
		wasm = append(wasm, g.emitDataSection()...)
	}

	return wasm
}

func (g *generator) emitTypeSection() []byte {
	var contents []byte
	for _, sig := range g.types {
		// Function type tag
		contents = append(contents, 0x60)
		// Parameter types
		contents = append(contents, encodeLEB128U(uint64(len(sig.params)))...)
		contents = append(contents, sig.params...)
		// Result types
		contents = append(contents, encodeLEB128U(uint64(len(sig.results)))...)
		contents = append(contents, sig.results...)
	}
	body := encodeVector(len(g.types), contents)
	return encodeSection(sectionType, body)
}

func (g *generator) emitFunctionSection() []byte {
	var contents []byte
	for _, tidx := range g.funcs {
		contents = append(contents, encodeLEB128U(uint64(tidx))...)
	}
	body := encodeVector(len(g.funcs), contents)
	return encodeSection(sectionFunction, body)
}

func (g *generator) emitMemorySection() []byte {
	// One memory with enough 64 KiB pages for the static data, no max.
	var contents []byte
	// limits: flags=0 (no max), followed by the minimum page count
	contents = append(contents, 0x00) // no max flag
	contents = append(contents, encodeLEB128U(uint64((g.dataOff+65535)/65536))...)
	body := encodeVector(1, contents)
	return encodeSection(sectionMemory, body)
}

func (g *generator) emitExportSection() []byte {
	var contents []byte
	for _, exp := range g.exports {
		contents = append(contents, encodeString(exp.name)...)
		contents = append(contents, exp.kind)
		contents = append(contents, encodeLEB128U(uint64(exp.index))...)
	}

	// Also export memory
	contents = append(contents, encodeString("memory")...)
	contents = append(contents, exportMemory)
	contents = append(contents, encodeLEB128U(0)...) // memory index 0

	body := encodeVector(len(g.exports)+1, contents)
	return encodeSection(sectionExport, body)
}

func (g *generator) emitCodeSection() []byte {
	var contents []byte
	for _, code := range g.codes {
		// Each function body is prefixed with its byte length
		contents = append(contents, encodeLEB128U(uint64(len(code)))...)
		contents = append(contents, code...)
	}
	body := encodeVector(len(g.codes), contents)
	return encodeSection(sectionCode, body)
}

func (g *generator) emitDataSection() []byte {
	var contents []byte
	for _, seg := range g.dataSegs {
		contents = append(contents, 0x00) // active segment, memory 0
		// offset expression: i32.const <offset>
		contents = append(contents, opI32Const)
		contents = append(contents, encodeLEB128S(int64(seg.offset))...)
		contents = append(contents, opEnd)
		// data bytes
		contents = append(contents, encodeLEB128U(uint64(len(seg.data)))...)
		contents = append(contents, seg.data...)
	}
	body := encodeVector(len(g.dataSegs), contents)
	return encodeSection(sectionData, body)
}

// addStringData stores a string in linear memory and returns its (offset, length).
func (g *generator) addStringData(s string) (int, int) {
	offset := g.dataOff
	data := []byte(s)
	g.dataSegs = append(g.dataSegs, dataSeg{offset: offset, data: data})
	g.dataOff += len(data)
	return offset, len(data)
}

// --- Function compiler ---

type funcCompiler struct {
	gen        *generator
	fn         *ir.Function
	prefix     string
	localCount int
	localMap   map[string]int
	extraTypes []byte // additional local types beyond parameters
	body       []byte
	blockDepth int
	// Track break/continue labels (block depth at loop entry)
	loopBreakDepth    int
	loopContinueDepth int
}

// allocAnon allocates an anonymous local variable.
func (fc *funcCompiler) allocAnon(vtype byte) int {
	idx := fc.localCount
	fc.localCount++
	fc.extraTypes = append(fc.extraTypes, vtype)
	return idx
}

// compileBody compiles the function body and returns the encoded function body bytes.
func (fc *funcCompiler) compileBody() []byte {
	// Compile statements
	fc.compileStmts(fc.fn.Body)
	if fc.fn.ReturnType != nil && fc.fn.ReturnType.Name != "Void" {
		body := fc.fn.Body
		var tailReturns bool
		if len(body) > 0 {
			_, tailReturns = body[len(body)-1].(*ir.ReturnStmt)
		}
		if !tailReturns {
			// A void-typed control block supplies no value at the function's
			// end, even when every branch returns. Mark that edge as unreachable.
			fc.body = append(fc.body, opUnreachable)
		}
	}

	// Ensure body ends with end opcode
	fc.body = append(fc.body, opEnd)

	// Encode locals declaration
	var locals []byte
	if len(fc.extraTypes) > 0 {
		// Group consecutive same-type locals for compact encoding
		groups := compactLocals(fc.extraTypes)
		locals = encodeLEB128U(uint64(len(groups)))
		for _, g := range groups {
			locals = append(locals, encodeLEB128U(uint64(g.count))...)
			locals = append(locals, g.vtype)
		}
	} else {
		locals = encodeLEB128U(0)
	}

	var result []byte
	result = append(result, locals...)
	result = append(result, fc.body...)
	return result
}

type localGroup struct {
	count int
	vtype byte
}

func compactLocals(types []byte) []localGroup {
	if len(types) == 0 {
		return nil
	}
	var groups []localGroup
	current := localGroup{count: 1, vtype: types[0]}
	for i := 1; i < len(types); i++ {
		if types[i] == current.vtype {
			current.count++
		} else {
			groups = append(groups, current)
			current = localGroup{count: 1, vtype: types[i]}
		}
	}
	groups = append(groups, current)
	return groups
}

// --- Statement compilation ---

func (fc *funcCompiler) compileStmts(statements []ir.Stmt) {
	savedLocals := maps.Clone(fc.localMap)
	for _, statement := range statements {
		fc.compileStmt(statement)
	}
	fc.localMap = savedLocals
}

func (fc *funcCompiler) compileStmt(stmt ir.Stmt) {
	switch s := stmt.(type) {
	case *ir.LetStmt:
		fc.compileLetStmt(s)
	case *ir.AssignStmt:
		fc.compileAssignStmt(s)
	case *ir.ReturnStmt:
		fc.compileReturnStmt(s)
	case *ir.IfStmt:
		fc.compileIfStmt(s)
	case *ir.WhileStmt:
		fc.compileWhileStmt(s)
	case *ir.ForInStmt:
		fc.compileForInStmt(s)
	case *ir.ExprStmt:
		fc.compileExpr(s.Expr)
		// Drop the result if the expression produces one
		if s.Expr.ExprType() != nil && s.Expr.ExprType().Name != "Void" {
			fc.body = append(fc.body, opDrop)
		}
	case *ir.BreakStmt:
		// Branch to break label (outer block)
		depth := fc.blockDepth - fc.loopBreakDepth
		fc.body = append(fc.body, opBr)
		fc.body = append(fc.body, encodeLEB128U(uint64(depth))...)
	case *ir.ContinueStmt:
		// Branch to continue label (loop start)
		depth := fc.blockDepth - fc.loopContinueDepth
		fc.body = append(fc.body, opBr)
		fc.body = append(fc.body, encodeLEB128U(uint64(depth))...)
	}
}

func (fc *funcCompiler) compileLetStmt(s *ir.LetStmt) {
	vtype := typeForIR(s.Type)
	idx := fc.allocAnon(vtype)
	fc.compileExpr(s.Value)
	fc.localMap[s.Name] = idx
	fc.body = append(fc.body, opLocalSet)
	fc.body = append(fc.body, encodeLEB128U(uint64(idx))...)
}

func (fc *funcCompiler) compileAssignStmt(s *ir.AssignStmt) {
	switch target := s.Target.(type) {
	case *ir.VarRef:
		fc.compileExpr(s.Value)
		if idx, ok := fc.localMap[target.Name]; ok {
			fc.body = append(fc.body, opLocalSet)
			fc.body = append(fc.body, encodeLEB128U(uint64(idx))...)
		}
	case *ir.FieldAccessExpr:
		// For entity field assignment via memory store
		// Simplified: just compile target and value for now
		fc.compileExpr(s.Value)
		fc.body = append(fc.body, opDrop)
	case *ir.IndexExpr:
		// Array index assignment
		fc.compileExpr(s.Value)
		fc.body = append(fc.body, opDrop)
	}
}

func (fc *funcCompiler) compileReturnStmt(s *ir.ReturnStmt) {
	if s.Value != nil {
		fc.compileExpr(s.Value)
	}
	fc.body = append(fc.body, opReturn)
}

func (fc *funcCompiler) compileIfStmt(s *ir.IfStmt) {
	fc.compileExpr(s.Condition)
	// Ensure condition is i32 (WASM if expects i32)
	fc.ensureI32(s.Condition)

	fc.body = append(fc.body, opIf)
	fc.body = append(fc.body, blockVoid)
	fc.blockDepth++

	fc.compileStmts(s.Then)

	if len(s.Else) > 0 {
		fc.body = append(fc.body, opElse)
		fc.compileStmts(s.Else)
	}

	fc.body = append(fc.body, opEnd)
	fc.blockDepth--
}

func (fc *funcCompiler) compileWhileStmt(s *ir.WhileStmt) {
	// WASM pattern for while:
	//   block $break
	//     loop $continue
	//       br_if (not condition) $break
	//       ...body...
	//       br $continue
	//     end
	//   end

	savedBreak := fc.loopBreakDepth
	savedContinue := fc.loopContinueDepth

	fc.body = append(fc.body, opBlock)
	fc.body = append(fc.body, blockVoid)
	fc.blockDepth++
	fc.loopBreakDepth = fc.blockDepth

	fc.body = append(fc.body, opLoop)
	fc.body = append(fc.body, blockVoid)
	fc.blockDepth++
	fc.loopContinueDepth = fc.blockDepth

	// Check condition, branch to break block if false
	fc.compileExpr(s.Condition)
	fc.ensureI32(s.Condition)
	fc.body = append(fc.body, opI32Eqz) // negate condition
	fc.body = append(fc.body, opBrIf)
	// break label is 1 level up (the block)
	fc.body = append(fc.body, encodeLEB128U(1)...)

	// Body
	fc.compileStmts(s.Body)

	// Branch back to loop start
	fc.body = append(fc.body, opBr)
	fc.body = append(fc.body, encodeLEB128U(0)...) // continue = loop label

	fc.body = append(fc.body, opEnd) // end loop
	fc.blockDepth--
	fc.body = append(fc.body, opEnd) // end block
	fc.blockDepth--

	fc.loopBreakDepth = savedBreak
	fc.loopContinueDepth = savedContinue
}

func (fc *funcCompiler) compileForInStmt(s *ir.ForInStmt) {
	// For-in over a range: for x in start..end { body }
	if rangeExpr, ok := s.Iterable.(*ir.RangeExpr); ok {
		fc.compileForRange(s.Variable, rangeExpr, s.Body)
		return
	}
	// For-in over array: not yet implemented in WASM backend
}

func (fc *funcCompiler) compileForRange(varName string, r *ir.RangeExpr, body []ir.Stmt) {
	// Allocate loop variable
	iterIdx := fc.allocAnon(valI64)

	// Initialize: iter = start
	fc.compileExpr(r.Start)
	fc.body = append(fc.body, opLocalSet)
	fc.body = append(fc.body, encodeLEB128U(uint64(iterIdx))...)

	// Compile end value and store in temp
	endIdx := fc.allocAnon(valI64)
	fc.compileExpr(r.End)
	fc.body = append(fc.body, opLocalSet)
	fc.body = append(fc.body, encodeLEB128U(uint64(endIdx))...)
	savedLocals := maps.Clone(fc.localMap)
	fc.localMap[varName] = iterIdx

	savedBreak := fc.loopBreakDepth
	savedContinue := fc.loopContinueDepth

	// block $break
	fc.body = append(fc.body, opBlock)
	fc.body = append(fc.body, blockVoid)
	fc.blockDepth++
	fc.loopBreakDepth = fc.blockDepth

	// loop $continue
	fc.body = append(fc.body, opLoop)
	fc.body = append(fc.body, blockVoid)
	fc.blockDepth++

	// Check: iter < end
	fc.body = append(fc.body, opLocalGet)
	fc.body = append(fc.body, encodeLEB128U(uint64(iterIdx))...)
	fc.body = append(fc.body, opLocalGet)
	fc.body = append(fc.body, encodeLEB128U(uint64(endIdx))...)
	fc.body = append(fc.body, opI64GeS) // iter >= end => exit
	fc.body = append(fc.body, opBrIf)
	fc.body = append(fc.body, encodeLEB128U(1)...) // break

	// Continue branches to the increment, immediately after the body block.
	fc.body = append(fc.body, opBlock, blockVoid)
	fc.blockDepth++
	fc.loopContinueDepth = fc.blockDepth
	fc.compileStmts(body)
	fc.body = append(fc.body, opEnd)
	fc.blockDepth--

	// Increment: iter = iter + 1
	fc.body = append(fc.body, opLocalGet)
	fc.body = append(fc.body, encodeLEB128U(uint64(iterIdx))...)
	fc.body = append(fc.body, opI64Const)
	fc.body = append(fc.body, encodeLEB128S(1)...)
	fc.body = append(fc.body, opI64Add)
	fc.body = append(fc.body, opLocalSet)
	fc.body = append(fc.body, encodeLEB128U(uint64(iterIdx))...)

	// Branch back to loop
	fc.body = append(fc.body, opBr)
	fc.body = append(fc.body, encodeLEB128U(0)...)

	fc.body = append(fc.body, opEnd) // end loop
	fc.blockDepth--
	fc.body = append(fc.body, opEnd) // end block
	fc.blockDepth--

	fc.loopBreakDepth = savedBreak
	fc.loopContinueDepth = savedContinue
	fc.localMap = savedLocals
}

// --- Expression compilation ---

func (fc *funcCompiler) compileExpr(expr ir.Expr) {
	switch e := expr.(type) {
	case *ir.IntLit:
		fc.body = append(fc.body, opI64Const)
		fc.body = append(fc.body, encodeLEB128S(e.Value)...)

	case *ir.FloatLit:
		val, err := strconv.ParseFloat(e.Value, 64)
		if err != nil {
			val = 0.0
		}
		fc.body = append(fc.body, opF64Const)
		fc.body = append(fc.body, encodeF64(val)...)

	case *ir.BoolLit:
		fc.body = append(fc.body, opI32Const)
		if e.Value {
			fc.body = append(fc.body, encodeLEB128S(1)...)
		} else {
			fc.body = append(fc.body, encodeLEB128S(0)...)
		}

	case *ir.CharLit:
		// Phase 31 / ADR 0041: Char is i32 (codepoint).
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(int64(e.Value))...)

	case *ir.StringLit:
		// Store string in data segment, push pointer as i32
		s := e.Value
		// Strip quotes if present
		if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
			s = s[1 : len(s)-1]
		}
		offset, _ := fc.gen.addStringData(s)
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(int64(offset))...)

	case *ir.VarRef:
		if idx, ok := fc.localMap[e.Name]; ok {
			fc.body = append(fc.body, opLocalGet)
			fc.body = append(fc.body, encodeLEB128U(uint64(idx))...)
		} else {
			// Unknown variable - push 0
			fc.body = append(fc.body, opI64Const)
			fc.body = append(fc.body, encodeLEB128S(0)...)
		}

	case *ir.BinaryExpr:
		fc.compileBinaryExpr(e)

	case *ir.UnaryExpr:
		fc.compileUnaryExpr(e)

	case *ir.CallExpr:
		fc.compileCallExpr(e)

	case *ir.MethodCallExpr:
		fc.compileMethodCallExpr(e)

	case *ir.FieldAccessExpr:
		// Simplified: just push 0 for now
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)

	case *ir.IndexExpr:
		// Simplified: just push 0 for now
		fc.body = append(fc.body, opI64Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)

	case *ir.ArrayLit:
		// Simplified: push 0 (null pointer)
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)

	case *ir.RangeExpr:
		// Not directly compiled; used by ForInStmt
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)

	case *ir.MatchExpr:
		// Simplified match: evaluate scrutinee and push default
		fc.compileExpr(e.Scrutinee)
		fc.body = append(fc.body, opDrop)
		fc.body = append(fc.body, opI64Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)

	case *ir.SelfRef:
		// In WASM, self would be a pointer to entity memory
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)

	case *ir.ResultRef:
		// Result reference in ensures (not compiled to WASM)
		fc.body = append(fc.body, opI64Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)

	case *ir.OldRef:
		if idx, ok := fc.localMap[e.Name]; ok {
			fc.body = append(fc.body, opLocalGet)
			fc.body = append(fc.body, encodeLEB128U(uint64(idx))...)
		}

	case *ir.StringInterp:
		// Simplified: store concatenated static parts
		var s string
		for _, part := range e.Parts {
			if !part.IsExpr {
				s += part.Static
			}
		}
		offset, _ := fc.gen.addStringData(s)
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(int64(offset))...)

	case *ir.StringConcat:
		// Simplified: compile left side only
		fc.compileExpr(e.Left)

	case *ir.TryExpr:
		fc.compileExpr(e.Expr)

	case *ir.ForallExpr, *ir.ExistsExpr:
		// Quantifiers are verification-only, push true
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(1)...)

	default:
		// Unknown expression type, push 0
		fc.body = append(fc.body, opI64Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)
	}
}

func (fc *funcCompiler) compileBinaryExpr(e *ir.BinaryExpr) {
	fc.compileExpr(e.Left)
	if e.Op == lexer.AND || e.Op == lexer.OR {
		fc.body = append(fc.body, opIf, valI32)
		if e.Op == lexer.AND {
			fc.compileExpr(e.Right)
			fc.body = append(fc.body, opElse, opI32Const, 0)
		} else {
			fc.body = append(fc.body, opI32Const, 1, opElse)
			fc.compileExpr(e.Right)
		}
		fc.body = append(fc.body, opEnd)
		return
	}
	fc.compileExpr(e.Right)

	ops, known := binaryOpcodes[e.Op]
	if !known {
		return
	}
	opcode := ops.i64
	if ty := e.Left.ExprType(); ty != nil {
		switch ty.Name {
		case "Float":
			if ops.f64 != 0 {
				opcode = ops.f64
			}
		case "Bool", "Char":
			if ops.i32 != 0 {
				opcode = ops.i32
			}
		}
	}
	fc.body = append(fc.body, opcode)
}

var binaryOpcodes = map[lexer.TokenType]struct{ i64, f64, i32 byte }{
	lexer.PLUS:    {i64: opI64Add, f64: opF64Add},
	lexer.MINUS:   {i64: opI64Sub, f64: opF64Sub},
	lexer.STAR:    {i64: opI64Mul, f64: opF64Mul},
	lexer.SLASH:   {i64: opI64DivS, f64: opF64Div},
	lexer.PERCENT: {i64: opI64RemS},
	lexer.EQ:      {i64: opI64Eq, f64: opF64Eq, i32: opI32Eq},
	lexer.NEQ:     {i64: opI64Ne, f64: opF64Ne, i32: opI32Ne},
	lexer.LT:      {i64: opI64LtS, f64: opF64Lt, i32: opI32LtS},
	lexer.GT:      {i64: opI64GtS, f64: opF64Gt, i32: opI32GtS},
	lexer.LEQ:     {i64: opI64LeS, f64: opF64Le, i32: opI32LeS},
	lexer.GEQ:     {i64: opI64GeS, f64: opF64Ge, i32: opI32GeS},
}

func (fc *funcCompiler) compileUnaryExpr(e *ir.UnaryExpr) {
	fc.compileExpr(e.Operand)
	switch e.Op {
	case lexer.MINUS:
		if e.Operand.ExprType() != nil && e.Operand.ExprType().Name == "Float" {
			// f64.neg doesn't exist as single opcode; use 0.0 - x
			// Actually: reorder -> push 0, push operand, sub
			// We already pushed operand, so store it, push 0, get it back, sub
			tmp := fc.allocAnon(valF64)
			fc.body = append(fc.body, opLocalSet)
			fc.body = append(fc.body, encodeLEB128U(uint64(tmp))...)
			fc.body = append(fc.body, opF64Const)
			fc.body = append(fc.body, encodeF64(0.0)...)
			fc.body = append(fc.body, opLocalGet)
			fc.body = append(fc.body, encodeLEB128U(uint64(tmp))...)
			fc.body = append(fc.body, opF64Sub)
		} else {
			// 0 - x
			tmp := fc.allocAnon(valI64)
			fc.body = append(fc.body, opLocalSet)
			fc.body = append(fc.body, encodeLEB128U(uint64(tmp))...)
			fc.body = append(fc.body, opI64Const)
			fc.body = append(fc.body, encodeLEB128S(0)...)
			fc.body = append(fc.body, opLocalGet)
			fc.body = append(fc.body, encodeLEB128U(uint64(tmp))...)
			fc.body = append(fc.body, opI64Sub)
		}
	case lexer.NOT:
		fc.body = append(fc.body, opI32Eqz)
	}
}

func (fc *funcCompiler) compileCallExpr(e *ir.CallExpr) {
	switch e.Kind {
	case ir.CallBuiltin:
		fc.compileBuiltinCall(e)
	case ir.CallFunction:
		// Compile arguments
		for _, arg := range e.Args {
			fc.compileExpr(arg)
		}
		index, ok := fc.lookupFunction(e.Function)
		fc.emitCall(index, ok)
	case ir.CallConstructor:
		// Simplified: push 0 pointer
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)
	case ir.CallVariant:
		// Simplified: push tag value
		fc.body = append(fc.body, opI32Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)
	}
}

func (fc *funcCompiler) lookupFunction(name string) (int, bool) {
	if index, exists := fc.gen.funcIndex[fc.prefix+name]; exists {
		return index, true
	}
	if index, exists := fc.gen.funcIndex[name]; exists && fc.gen.declarations[index].function.IsSpecialization {
		return index, true
	}
	index, exists := fc.gen.funcOrigins[name]
	return index, exists
}

func (fc *funcCompiler) compileBuiltinCall(e *ir.CallExpr) {
	switch e.Function {
	case "print":
		// In pure WASM there's no stdout. We compile the arg but can't print.
		// The host environment would provide an imported print function.
		if len(e.Args) > 0 {
			fc.compileExpr(e.Args[0])
			fc.body = append(fc.body, opDrop)
		}
	case "len":
		// Simplified: push 0
		fc.body = append(fc.body, opI64Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)
	case "push", "pop":
		// Array operations - simplified
		fc.body = append(fc.body, opI64Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)
	case "args":
		// WASM has no process argv; push 0 as a stub value.
		fc.body = append(fc.body, opI64Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)
	default:
		// Unknown builtin
		fc.body = append(fc.body, opI64Const)
		fc.body = append(fc.body, encodeLEB128S(0)...)
	}
}

func (fc *funcCompiler) compileMethodCallExpr(e *ir.MethodCallExpr) {
	if e.IsModuleCall {
		// Cross-module function call: look up mangled name
		mangledName := e.ModuleName + "_" + e.Method
		for _, arg := range e.Args {
			fc.compileExpr(arg)
		}
		index, ok := fc.gen.funcIndex[mangledName]
		if !ok {
			index, ok = fc.gen.funcIndex[e.Method]
		}
		fc.emitCall(index, ok)
		return
	}

	// String methods - stub (return zero/default)
	// len -> 0, to_lowercase/trim -> stub, starts_with/contains -> false, split -> stub
	// Regular method call - simplified
	fc.body = append(fc.body, opI64Const)
	fc.body = append(fc.body, encodeLEB128S(0)...)
}

func (fc *funcCompiler) emitCall(index int, found bool) {
	if found {
		fc.body = append(fc.body, opCall)
		fc.body = append(fc.body, encodeLEB128U(uint64(index))...)
	} else {
		fc.body = append(fc.body, opI64Const, 0)
	}
}

// ensureI32 adds a conversion to i32 if the expression type is not already i32-compatible.
func (fc *funcCompiler) ensureI32(expr ir.Expr) {
	t := expr.ExprType()
	if t == nil {
		return
	}
	switch t.Name {
	case "Int":
		fc.body = append(fc.body, opI32WrapI64)
	case "Bool":
		// Already i32
	}
}
