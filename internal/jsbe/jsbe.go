package jsbe

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/lhaig/intent/internal/checker"
	"github.com/lhaig/intent/internal/ir"
	"github.com/lhaig/intent/internal/lexer"
)

// Options carries codegen flags that aren't part of the IR. Phase 22 /
// ADR 0033: StripContracts drops the `if (!(cond)) throw new Error(...)`
// lines for preconditions, postconditions, and invariants. Entity
// `__checkInvariants` methods are emitted as no-ops (kept in place so
// generated call sites still resolve) under strip.
type Options struct {
	StripContracts bool
}

const syncEntryInvocation = "const __exitCode = __intent_main();\nprocess.exitCode = __exitCode;\n"

// These operations only read the codepoint array. Retaining the last long
// string avoids rescanning the entire input on each lexer lookahead.
const codepointRuntime = `let __intent_codepoint_source;
let __intent_codepoint_array;
function __intent_codepoints(text) {
  if (text.length < 1024) return Array.from(text);
  if (text !== __intent_codepoint_source) {
    __intent_codepoint_array = Array.from(text);
    __intent_codepoint_source = text;
  }
  return __intent_codepoint_array;
}

`

// Generate produces JavaScript source code from a single IR Module.
func Generate(mod *ir.Module, opts Options) string {
	g := &generator{
		entities:       make(map[string]*ir.Entity),
		enums:          make(map[string]*ir.Enum),
		functions:      make(map[string]*ir.Function),
		stripContracts: opts.StripContracts,
		// Single-file generation: the sole module is the program entry, so an
		// `entry` function here becomes the program main definition. (The entry
		// *invocation* remains gated on mod.IsEntry below, so GenerateForTest —
		// which clears IsEntry — still suppresses the call.)
		isEntryFile: true,
	}

	for _, e := range mod.Entities {
		g.entities[e.Name] = e
	}
	for _, e := range mod.Enums {
		g.enums[e.Name] = e
	}
	for _, f := range mod.Functions {
		g.functions[f.Name] = f
	}

	for _, e := range mod.Enums {
		g.generateEnumDecl(e)
		g.emitLine("")
	}
	for _, e := range mod.Entities {
		g.generateEntity(e)
		g.emitLine("")
	}
	for _, t := range mod.Traits {
		g.generateTrait(t)
		g.emitLine("")
	}
	for _, ib := range mod.ImplBlocks {
		g.generateImplBlock(ib)
		g.emitLine("")
	}
	for _, f := range mod.Functions {
		g.generateFunction(f)
		g.emitLine("")
	}

	// Phase 16 / ADR 0029: emit per-test functions and a runner-discoverable
	// registry. The registry is `__intent_tests`: an array of objects with
	// `name`, `isAsync`, and `fn` (a thunk that runs the test body).
	for _, t := range mod.Tests {
		g.generateTest(t)
		g.emitLine("")
	}
	if len(mod.Tests) > 0 {
		g.emitLine("const __intent_tests = [")
		g.incIndent()
		for _, t := range mod.Tests {
			fnName := "__test_" + sanitiseTestName(t.Name)
			g.emitLinef("{ name: %q, isAsync: %v, fn: %s },\n", t.Name, t.IsAsync, fnName)
		}
		g.decIndent()
		g.emitLine("];")
		g.emitLine("")
	}

	// Call entry function if present
	if mod.IsEntry {
		for _, f := range mod.Functions {
			if f.IsEntry {
				g.emitLine("// Entry point invocation")
				if f.IsAsync {
					g.emitLine("__intent_main().then(code => process.exit(code)).catch(err => { console.error(err); process.exit(1); });")
				} else {
					g.emit(syncEntryInvocation)
				}
			}
		}
	}

	return assembleSource("// Generated JavaScript code from Intent\n\n", g.usesCodepoints, g.sb.String())
}

func assembleSource(header string, usesCodepoints bool, body string) string {
	if usesCodepoints {
		return header + codepointRuntime + body
	}
	return header + body
}

// GenerateForTest produces JS for `intentc test` consumption: identical to
// Generate except the trailing `__intent_main()` call is omitted, so the
// runner can append a test driver that invokes entries from `__intent_tests`.
// See ADR 0029 / phase 16 task 16.7.
func GenerateForTest(mod *ir.Module) string {
	// Build a shallow copy of the module with IsEntry=false on the module to
	// suppress the entry-call emission, then defer to Generate.
	modCopy := *mod
	modCopy.IsEntry = false
	return Generate(&modCopy, Options{})
}

func emitSpecialization(seen map[string]bool, name string, specialized bool) bool {
	if !specialized {
		return true
	}
	if seen[name] {
		return false
	}
	seen[name] = true
	return true
}

// GenerateAll produces JavaScript from a multi-file IR Program.
func GenerateAll(prog *ir.Program, opts Options) string {
	if len(prog.Modules) == 0 {
		return ""
	}

	// Build module manglings map.
	// Keys are the qualifier names users write in source (module name, decl name,
	// or package name from intent.toml). Module-name entries are authoritative;
	// decl-name and package-name entries are only added when they don't collide
	// with an existing entry.
	moduleManglings := make(map[string]string)
	for _, mod := range prog.Modules {
		if !mod.IsEntry {
			moduleManglings[mod.Name] = mod.Name + "_"
		}
	}
	for _, mod := range prog.Modules {
		if !mod.IsEntry {
			if mod.DeclName != "" && mod.DeclName != mod.Name {
				if _, exists := moduleManglings[mod.DeclName]; !exists {
					moduleManglings[mod.DeclName] = mod.Name + "_"
				}
			}
			if mod.PackageName != "" && mod.PackageName != mod.Name {
				if _, exists := moduleManglings[mod.PackageName]; !exists {
					moduleManglings[mod.PackageName] = mod.Name + "_"
				}
			}
		}
	}

	// Build type origins map: entity/enum name -> defining module's class prefix
	typeOrigins := make(map[string]string)
	for _, mod := range prog.Modules {
		if !mod.IsEntry {
			prefix := strings.ToUpper(mod.Name[:1]) + mod.Name[1:]
			for _, e := range mod.Entities {
				if e.IsSpecialization {
					typeOrigins[e.Name] = ""
				} else {
					typeOrigins[e.Name] = prefix
				}
			}
			for _, e := range mod.Enums {
				typeOrigins[e.Name] = prefix
			}
		}
	}

	// Build function-origins map: function name -> defining module's name prefix,
	// for non-entry modules. An unqualified call to an imported function is
	// emitted with the current module's prefix by default (empty in the entry
	// module), so it must be mangled to the defining module's prefix instead.
	funcOrigins := make(map[string]string)
	for _, mod := range prog.Modules {
		for _, f := range mod.Functions {
			if f.IsSpecialization {
				funcOrigins[f.Name] = ""
			} else if !mod.IsEntry {
				funcOrigins[f.Name] = mod.Name + "_"
			}
		}
	}

	var sb strings.Builder
	var usesCodepoints bool
	seenEntities := make(map[string]bool)
	seenFunctions := make(map[string]bool)

	for _, mod := range prog.Modules {
		g := &generator{
			entities:        make(map[string]*ir.Entity),
			enums:           make(map[string]*ir.Enum),
			functions:       make(map[string]*ir.Function),
			isEntryFile:     mod.IsEntry,
			moduleManglings: moduleManglings,
			typeOrigins:     typeOrigins,
			funcOrigins:     funcOrigins,
			stripContracts:  opts.StripContracts,
		}

		if !mod.IsEntry {
			g.namePrefix = mod.Name + "_"
			g.classPrefix = strings.ToUpper(mod.Name[:1]) + mod.Name[1:]
		}

		for _, e := range mod.Entities {
			g.entities[e.Name] = e
		}
		for _, e := range mod.Enums {
			g.enums[e.Name] = e
		}
		for _, f := range mod.Functions {
			g.functions[f.Name] = f
		}

		for _, e := range mod.Enums {
			g.generateEnumDecl(e)
			g.emitLine("")
		}
		for _, e := range mod.Entities {
			if !emitSpecialization(seenEntities, e.Name, e.IsSpecialization) {
				continue
			}
			g.generateEntity(e)
			g.emitLine("")
		}
		for _, t := range mod.Traits {
			g.generateTrait(t)
			g.emitLine("")
		}
		for _, ib := range mod.ImplBlocks {
			g.generateImplBlock(ib)
			g.emitLine("")
		}
		for _, f := range mod.Functions {
			if !emitSpecialization(seenFunctions, f.Name, f.IsSpecialization) {
				continue
			}
			g.generateFunction(f)
			g.emitLine("")
		}
		for _, t := range mod.Tests {
			g.generateTest(t)
			g.emitLine("")
		}
		if len(mod.Tests) > 0 {
			g.emitLine("const __intent_tests_" + mod.Name + " = [")
			g.incIndent()
			for _, t := range mod.Tests {
				fnName := "__test_" + sanitiseTestName(t.Name)
				g.emitLinef("{ name: %q, isAsync: %v, fn: %s },\n", t.Name, t.IsAsync, fnName)
			}
			g.decIndent()
			g.emitLine("];")
			g.emitLine("")
		}

		sb.WriteString(g.sb.String())
		usesCodepoints = usesCodepoints || g.usesCodepoints
	}

	// Phase 17 / ADR 0030: emit a unified __intent_tests array concatenating
	// every per-module registry so the runner driver can find tests from
	// imported modules in addition to the entry module.
	var moduleTestRegistries []string
	for _, mod := range prog.Modules {
		if len(mod.Tests) > 0 {
			moduleTestRegistries = append(moduleTestRegistries, "__intent_tests_"+mod.Name)
		}
	}
	if len(moduleTestRegistries) > 0 {
		sb.WriteString("\n// Phase 17: cross-module test registry (ADR 0030)\n")
		sb.WriteString("const __intent_tests = [].concat(" + strings.Join(moduleTestRegistries, ", ") + ");\n")
	}

	// Call entry function if present
	for _, mod := range prog.Modules {
		if mod.IsEntry {
			for _, f := range mod.Functions {
				if f.IsEntry {
					sb.WriteString("\n// Entry point invocation\n")
					if f.IsAsync {
						sb.WriteString("__intent_main().then(code => process.exit(code)).catch(err => { console.error(err); process.exit(1); });\n")
					} else {
						sb.WriteString(syncEntryInvocation)
					}
				}
			}
		}
	}

	return assembleSource("// Generated JavaScript code from Intent (multi-file)\n\n", usesCodepoints, sb.String())
}

type generator struct {
	sb             strings.Builder
	usesCodepoints bool
	indent         int
	entities       map[string]*ir.Entity
	enums          map[string]*ir.Enum
	functions      map[string]*ir.Function
	inConstructor  bool
	ensuresContext bool
	inResultBlock  bool // inside the labeled body block of an ensures-bearing function/method; ReturnStmt should assign __result and break __body

	// Multi-file fields
	namePrefix      string
	classPrefix     string
	isEntryFile     bool
	moduleManglings map[string]string
	typeOrigins     map[string]string // entity/enum name -> defining module's class prefix
	funcOrigins     map[string]string // function name -> defining module's name prefix (unqualified imported calls)

	// Phase 22 / ADR 0033: when true, drop runtime contract checks.
	// Preconditions, postconditions, and invariant-bearing __checkInvariants
	// emission are gated on this flag.
	stripContracts bool
}

func (g *generator) codepoints(text string) string {
	g.usesCodepoints = true
	return "__intent_codepoints(" + text + ")"
}

// emitContractCheck emits a single `if (!(cond)) throw new Error("...")`
// line for a contract clause. Phase 22 / ADR 0033: when --strip-contracts
// is on, the emission is skipped entirely and the caller emits nothing
// in its place.
func (g *generator) emitContractCheck(kind, cond, msg string) {
	if g.stripContracts {
		return
	}
	g.emitLinef("if (!(%s)) throw new Error(\"%s failed: %s\");\n", cond, kind, msg)
}

func (g *generator) mangledClassName(name string) string {
	if g.typeOrigins != nil {
		if prefix, ok := g.typeOrigins[name]; ok {
			return prefix + name
		}
	}
	if g.classPrefix != "" {
		return g.classPrefix + name
	}
	return name
}

func (g *generator) emit(s string) {
	g.sb.WriteString(s)
}

func (g *generator) emitf(format string, args ...any) {
	g.sb.WriteString(fmt.Sprintf(format, args...))
}

func (g *generator) emitLinef(format string, args ...any) {
	g.sb.WriteString(g.indentStr())
	g.sb.WriteString(fmt.Sprintf(format, args...))
}

func (g *generator) emitLine(s string) {
	if s == "" {
		g.sb.WriteString("\n")
	} else {
		g.sb.WriteString(g.indentStr())
		g.sb.WriteString(s)
		g.sb.WriteString("\n")
	}
}

func (g *generator) incIndent() { g.indent++ }
func (g *generator) decIndent() { g.indent-- }

func (g *generator) indentStr() string {
	return strings.Repeat("  ", g.indent)
}

// --- Type mapping ---

func (g *generator) mapType(t *checker.Type) string {
	if t == nil {
		return "void"
	}
	switch t.Name {
	case "Int":
		return "number"
	case "Float":
		return "number"
	case "String":
		return "string"
	case "Bool":
		return "boolean"
	case "Void":
		return "void"
	case "Array":
		if t.IsGeneric && len(t.TypeParams) == 1 {
			return "Array<" + g.mapType(t.TypeParams[0]) + ">"
		}
		return "Array<any>"
	case "Result":
		if t.IsGeneric && len(t.TypeParams) == 2 {
			return "Result<" + g.mapType(t.TypeParams[0]) + ", " + g.mapType(t.TypeParams[1]) + ">"
		}
		return "Result<any, any>"
	case "Option":
		if t.IsGeneric && len(t.TypeParams) == 1 {
			return "Option<" + g.mapType(t.TypeParams[0]) + ">"
		}
		return "Option<any>"
	case "Map":
		if t.IsGeneric && len(t.TypeParams) == 2 {
			return "Map<" + g.mapType(t.TypeParams[0]) + ", " + g.mapType(t.TypeParams[1]) + ">"
		}
		return "Map<any, any>"
	case "Fn":
		return "Function"
	default:
		return t.Name
	}
}

func (g *generator) defaultValue(t *checker.Type) string {
	if t == nil {
		return "undefined"
	}
	switch t.Name {
	case "Int", "Float":
		return "0"
	case "String":
		return "\"\""
	case "Bool":
		return "false"
	case "Array":
		return "[]"
	case "Map":
		return "new Map()"
	default:
		return "null"
	}
}

func (g *generator) mangledEntityName(name string) string {
	if e := g.entities[name]; e != nil && e.IsSpecialization {
		return name
	}
	if g.classPrefix != "" {
		return g.classPrefix + name
	}
	return name
}

func (g *generator) mangledEnumName(name string) string {
	// Consult typeOrigins first (like mangledClassName) so an imported enum
	// resolves to its defining module's prefix even from a consumer generator,
	// whose own classPrefix is empty. Without this, cross-module construction
	// emitted the bare name (e.g. `Shape.Rect(...)` for a `const LibShape` object).
	if g.typeOrigins != nil {
		if prefix, ok := g.typeOrigins[name]; ok {
			return prefix + name
		}
	}
	if g.classPrefix != "" {
		return g.classPrefix + name
	}
	return name
}

// --- Function generation ---

// sanitiseTestName converts a human-readable test name to a JS-legal
// identifier (matches the Rust backend's rules; see ADR 0029).
func sanitiseTestName(name string) string {
	var b strings.Builder
	prevUnderscore := true
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z':
			b.WriteRune(r)
			prevUnderscore = false
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r - 'A' + 'a')
			prevUnderscore = false
		case r >= '0' && r <= '9':
			if b.Len() == 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r)
			prevUnderscore = false
		default:
			if !prevUnderscore {
				b.WriteByte('_')
				prevUnderscore = true
			}
		}
	}
	s := strings.TrimRight(b.String(), "_")
	if s == "" {
		return "unnamed"
	}
	return s
}

// generateTest emits a JS function for an ir.Test plus a registry entry so
// the runner can enumerate and invoke tests by name.
// See ADR 0029 / phase 16 task 16.5.
func (g *generator) generateTest(t *ir.Test) {
	fnName := "__test_" + sanitiseTestName(t.Name)
	if t.IsAsync {
		g.emitLinef("async function %s() {\n", fnName)
	} else {
		g.emitLinef("function %s() {\n", fnName)
	}
	g.incIndent()
	g.generateStmts(t.Body)
	g.decIndent()
	g.emitLine("}")
}

func (g *generator) generateFunction(f *ir.Function) {
	// An `entry` function only becomes the program entry point (__intent_main)
	// in the entry module. When an imported (non-entry) module declares an entry
	// function, emit it as an ordinary prefixed function so multi-file builds
	// don't produce a duplicate __intent_main.
	if f.IsEntry && g.isEntryFile {
		g.emitLine("/**")
		g.emitLine(" * Entry function")
		g.emitLine(" * @returns {number}")
		g.emitLine(" */")
		if f.IsAsync {
			g.emitLine("async function __intent_main() {")
		} else {
			g.emitLine("function __intent_main() {")
		}
		g.incIndent()
		g.generateStmts(f.Body)
		g.decIndent()
		g.emitLine("}")
	} else {
		fnName := f.Name
		if g.namePrefix != "" && !f.IsSpecialization {
			fnName = g.namePrefix + f.Name
		}

		g.emitLine("/**")
		for _, p := range f.Params {
			g.emitLinef(" * @param {%s} %s\n", g.mapType(p.Type), p.Name)
		}
		g.emitLinef(" * @returns {%s}\n", g.mapType(f.ReturnType))
		g.emitLine(" */")
		if f.IsAsync {
			g.emitLinef("async function %s(", fnName)
		} else {
			g.emitLinef("function %s(", fnName)
		}
		for i, p := range f.Params {
			if i > 0 {
				g.emit(", ")
			}
			g.emitf("%s", p.Name)
		}
		g.emit(") {\n")
		g.incIndent()

		// Requires
		for _, req := range f.Requires {
			g.emitContractCheck("Precondition", g.generateExpr(req.Expr), escapeJSString(req.RawText))
		}

		// Ensures with result capture
		needsResultCapture := len(f.Ensures) > 0 && f.ReturnType != nil && f.ReturnType.Name != "Void"

		if needsResultCapture {
			g.emitLine("let __result;")
			g.emitLine("__body: {")
			g.incIndent()
			g.inResultBlock = true
			g.generateStmts(f.Body)
			g.inResultBlock = false
			g.decIndent()
			g.emitLine("}")

			g.ensuresContext = true
			for _, ens := range f.Ensures {
				g.emitContractCheck("Postcondition", g.generateExpr(ens.Expr), escapeJSString(ens.RawText))
			}
			g.ensuresContext = false
			g.emitLine("return __result;")
		} else {
			g.generateStmts(f.Body)

			if len(f.Ensures) > 0 {
				g.ensuresContext = true
				for _, ens := range f.Ensures {
					g.emitContractCheck("Postcondition", g.generateExpr(ens.Expr), escapeJSString(ens.RawText))
				}
				g.ensuresContext = false
			}
		}

		g.decIndent()
		g.emitLine("}")
	}
}

// --- Entity generation ---

func (g *generator) generateEntity(e *ir.Entity) {
	mangledName := g.mangledEntityName(e.Name)

	g.emitLine("/**")
	g.emitLinef(" * Entity: %s\n", e.Name)
	g.emitLine(" */")
	g.emitLinef("class %s {\n", mangledName)
	g.incIndent()

	// Constructor
	if e.Constructor != nil {
		g.generateConstructor(e)
		g.emitLine("")
	}

	// Invariant check method
	if len(e.Invariants) > 0 {
		g.emitLine("/**")
		g.emitLine(" * Check invariants")
		g.emitLine(" */")
		g.emitLine("__checkInvariants() {")
		g.incIndent()
		for _, inv := range e.Invariants {
			g.emitContractCheck("Invariant", g.generateExpr(inv.Expr), escapeJSString(inv.RawText))
		}
		g.decIndent()
		g.emitLine("}")
		g.emitLine("")
	}

	// Methods
	for _, m := range e.Methods {
		g.generateMethod(e, m)
		g.emitLine("")
	}

	g.decIndent()
	g.emitLine("}")
}

func (g *generator) generateConstructor(e *ir.Entity) {
	ctor := e.Constructor

	g.emitLine("/**")
	g.emitLine(" * Constructor")
	for _, p := range ctor.Params {
		g.emitLinef(" * @param {%s} %s\n", g.mapType(p.Type), p.Name)
	}
	g.emitLine(" */")
	g.emitLinef("constructor(")
	for i, p := range ctor.Params {
		if i > 0 {
			g.emit(", ")
		}
		g.emitf("%s", p.Name)
	}
	g.emit(") {\n")
	g.incIndent()

	// Requires
	for _, req := range ctor.Requires {
		g.emitContractCheck("Precondition", g.generateExpr(req.Expr), escapeJSString(req.RawText))
	}

	// Initialize fields with defaults
	for _, f := range e.Fields {
		g.emitLinef("this.%s = %s;\n", f.Name, g.defaultValue(f.Type))
	}

	// Body
	g.inConstructor = true
	g.generateStmts(ctor.Body)

	// Ensures
	g.ensuresContext = true
	for _, ens := range ctor.Ensures {
		g.emitContractCheck("Postcondition", g.generateExpr(ens.Expr), escapeJSString(ens.RawText))
	}
	g.ensuresContext = false
	g.inConstructor = false

	// Invariant check
	if len(e.Invariants) > 0 {
		g.emitLine("this.__checkInvariants();")
	}

	g.decIndent()
	g.emitLine("}")
}

func (g *generator) generateMethod(e *ir.Entity, m *ir.Method) {
	g.emitLine("/**")
	g.emitLinef(" * Method: %s\n", m.Name)
	for _, p := range m.Params {
		g.emitLinef(" * @param {%s} %s\n", g.mapType(p.Type), p.Name)
	}
	g.emitLinef(" * @returns {%s}\n", g.mapType(m.ReturnType))
	g.emitLine(" */")
	g.emitLinef("%s(", m.Name)
	for i, p := range m.Params {
		if i > 0 {
			g.emit(", ")
		}
		g.emitf("%s", p.Name)
	}
	g.emit(") {\n")
	g.incIndent()

	// Old captures
	for _, cap := range m.OldCaptures {
		g.emitLinef("const %s = %s;\n", cap.Name, g.generateExpr(cap.Expr))
	}

	// Requires
	for _, req := range m.Requires {
		g.emitContractCheck("Precondition", g.generateExpr(req.Expr), escapeJSString(req.RawText))
	}

	// Body with result capture if needed
	hasInvariants := len(e.Invariants) > 0
	needsResultCapture := (m.ReturnType != nil && m.ReturnType.Name != "Void") && (len(m.Ensures) > 0 || hasInvariants)

	if needsResultCapture {
		g.emitLine("let __result;")
		g.emitLine("__body: {")
		g.incIndent()
		g.inResultBlock = true
		g.generateStmts(m.Body)
		g.inResultBlock = false
		g.decIndent()
		g.emitLine("}")

		g.ensuresContext = true
		for _, ens := range m.Ensures {
			g.emitContractCheck("Postcondition", g.generateExpr(ens.Expr), escapeJSString(ens.RawText))
		}
		g.ensuresContext = false

		if hasInvariants {
			g.emitLine("this.__checkInvariants();")
		}

		g.emitLine("return __result;")
	} else {
		g.generateStmts(m.Body)

		if len(m.Ensures) > 0 {
			g.ensuresContext = true
			for _, ens := range m.Ensures {
				g.emitContractCheck("Postcondition", g.generateExpr(ens.Expr), escapeJSString(ens.RawText))
			}
			g.ensuresContext = false
		}

		if hasInvariants {
			g.emitLine("this.__checkInvariants();")
		}
	}

	g.decIndent()
	g.emitLine("}")
}

// --- Trait generation ---

func (g *generator) generateTrait(t *ir.Trait) {
	g.emitLine("/**")
	g.emitLinef(" * @interface %s\n", t.Name)
	for _, m := range t.Methods {
		g.emitLinef(" * @method %s\n", m.Name)
		for _, p := range m.Params {
			g.emitLinef(" * @param {%s} %s\n", g.mapType(p.Type), p.Name)
		}
		g.emitLinef(" * @returns {%s}\n", g.mapType(m.ReturnType))
	}
	g.emitLine(" */")
}

// --- ImplBlock generation ---

func (g *generator) generateImplBlock(ib *ir.ImplBlock) {
	mangledName := g.mangledEntityName(ib.EntityName)

	g.emitLinef("// impl %s for %s\n", ib.TraitName, ib.EntityName)

	// Look up the entity to get invariant info for result capture decisions.
	entity := g.entities[ib.EntityName]

	for _, m := range ib.Methods {
		g.emitLine("/**")
		g.emitLinef(" * Method: %s (impl %s)\n", m.Name, ib.TraitName)
		for _, p := range m.Params {
			g.emitLinef(" * @param {%s} %s\n", g.mapType(p.Type), p.Name)
		}
		g.emitLinef(" * @returns {%s}\n", g.mapType(m.ReturnType))
		g.emitLine(" */")

		// Emit prototype assignment header: EntityName.prototype.methodName = function(params) {
		g.emitLinef("%s.prototype.%s = function(", mangledName, m.Name)
		for i, p := range m.Params {
			if i > 0 {
				g.emit(", ")
			}
			g.emitf("%s", p.Name)
		}
		g.emit(") {\n")
		g.incIndent()

		// Old captures
		for _, cap := range m.OldCaptures {
			g.emitLinef("const %s = %s;\n", cap.Name, g.generateExpr(cap.Expr))
		}

		// Requires
		for _, req := range m.Requires {
			g.emitContractCheck("Precondition", g.generateExpr(req.Expr), escapeJSString(req.RawText))
		}

		// Determine whether invariant checks apply.
		hasInvariants := entity != nil && len(entity.Invariants) > 0
		needsResultCapture := (m.ReturnType != nil && m.ReturnType.Name != "Void") && (len(m.Ensures) > 0 || hasInvariants)

		if needsResultCapture {
			g.emitLine("let __result;")
			g.emitLine("__body: {")
			g.incIndent()
			g.inResultBlock = true
			g.generateStmts(m.Body)
			g.inResultBlock = false
			g.decIndent()
			g.emitLine("}")

			g.ensuresContext = true
			for _, ens := range m.Ensures {
				g.emitContractCheck("Postcondition", g.generateExpr(ens.Expr), escapeJSString(ens.RawText))
			}
			g.ensuresContext = false

			if hasInvariants {
				g.emitLine("this.__checkInvariants();")
			}

			g.emitLine("return __result;")
		} else {
			g.generateStmts(m.Body)

			if len(m.Ensures) > 0 {
				g.ensuresContext = true
				for _, ens := range m.Ensures {
					g.emitContractCheck("Postcondition", g.generateExpr(ens.Expr), escapeJSString(ens.RawText))
				}
				g.ensuresContext = false
			}

			if hasInvariants {
				g.emitLine("this.__checkInvariants();")
			}
		}

		g.decIndent()
		g.emitLine("};")
		g.emitLine("")
	}
}

// --- Enum generation ---

func (g *generator) generateEnumDecl(e *ir.Enum) {
	mangledName := g.mangledEnumName(e.Name)

	g.emitLine("/**")
	g.emitLinef(" * Enum: %s\n", e.Name)
	g.emitLine(" */")
	g.emitLinef("const %s = {\n", mangledName)
	g.incIndent()

	for _, v := range e.Variants {
		if len(v.Fields) == 0 {
			// Unit variant
			g.emitLinef("%s: () => ({ _tag: \"%s\" }),\n", v.Name, v.Name)
		} else {
			// Data variant
			g.emitLinef("%s: (", v.Name)
			for i, f := range v.Fields {
				if i > 0 {
					g.emit(", ")
				}
				g.emitf("%s", f.Name)
			}
			g.emit(") => ({ _tag: \"")
			g.emitf("%s\"", v.Name)
			for _, f := range v.Fields {
				g.emitf(", %s", f.Name)
			}
			g.emit(" }),\n")
		}
	}

	g.decIndent()
	g.emitLine("};")
}

// --- Statement generation ---

func (g *generator) generateStmts(stmts []ir.Stmt) {
	for _, stmt := range stmts {
		g.generateStmt(stmt)
	}
}

func (g *generator) generateStmt(s ir.Stmt) {
	switch stmt := s.(type) {
	case *ir.LetStmt:
		g.emitLinef("let %s = %s;\n",
			stmt.Name, g.generateExpr(stmt.Value))

	case *ir.AssignStmt:
		g.emitLinef("%s = %s;\n",
			g.generateExpr(stmt.Target),
			g.generateExpr(stmt.Value))

	case *ir.ReturnStmt:
		if g.inResultBlock {
			// Inside the labeled body of an ensures-bearing function/method.
			// Assign to __result and break out of the body so the postcondition
			// checks below the block actually execute.
			if stmt.Value != nil {
				g.emitLinef("__result = %s;\n", g.generateExpr(stmt.Value))
			}
			g.emitLine("break __body;")
		} else if g.ensuresContext {
			// Inside an ensures expression (unusual, but preserved for safety).
			if stmt.Value != nil {
				g.emitLinef("__result = %s;\n", g.generateExpr(stmt.Value))
			}
		} else {
			if stmt.Value != nil {
				g.emitLinef("return %s;\n", g.generateExpr(stmt.Value))
			} else {
				g.emitLine("return;")
			}
		}

	case *ir.WhileStmt:
		g.generateWhileStmt(stmt)

	case *ir.ForInStmt:
		g.generateForInStmt(stmt)

	case *ir.BreakStmt:
		g.emitLine("break;")

	case *ir.ContinueStmt:
		g.emitLine("continue;")

	case *ir.IfStmt:
		g.generateIfStmt(stmt)

	case *ir.ExprStmt:
		g.emitLinef("%s;\n", g.generateExpr(stmt.Expr))
	}
}

func (g *generator) generateIfStmt(stmt *ir.IfStmt) {
	g.emitLinef("if (%s) {\n", g.generateExpr(stmt.Condition))
	g.incIndent()
	g.generateStmts(stmt.Then)
	g.decIndent()
	g.emitLinef("}")

	if stmt.Else != nil {
		if len(stmt.Else) == 1 {
			if elseIf, ok := stmt.Else[0].(*ir.IfStmt); ok {
				g.emit(" else if (")
				g.emitf("%s) {\n", g.generateExpr(elseIf.Condition))
				g.incIndent()
				g.generateStmts(elseIf.Then)
				g.decIndent()
				g.emitLinef("}")
				if elseIf.Else != nil {
					g.emit(" else {\n")
					g.incIndent()
					g.generateStmts(elseIf.Else)
					g.decIndent()
					g.emitLinef("}\n")
				} else {
					g.emit("\n")
				}
				return
			}
		}
		g.emit(" else {\n")
		g.incIndent()
		g.generateStmts(stmt.Else)
		g.decIndent()
		g.emitLine("}")
	} else {
		g.emit("\n")
	}
}

func (g *generator) generateWhileStmt(stmt *ir.WhileStmt) {
	hasContracts := len(stmt.Invariants) > 0 || stmt.Decreases != nil

	if hasContracts {
		g.emitLine("{")
		g.incIndent()

		// Old captures from invariants
		for _, cap := range stmt.OldCaptures {
			g.emitLinef("let %s = %s;\n", cap.Name, g.generateExpr(cap.Expr))
		}

		// Check invariants at entry
		savedEnsures := g.ensuresContext
		g.ensuresContext = true
		for _, inv := range stmt.Invariants {
			g.emitLinef("if (!(%s)) throw new Error(\"Loop invariant failed at entry: %s\");\n",
				g.generateExpr(inv.Expr), escapeJSString(inv.RawText))
		}
		g.ensuresContext = savedEnsures

		// Decreases initialization
		if stmt.Decreases != nil {
			metricExpr := g.generateExpr(stmt.Decreases.Expr)
			g.emitLinef("let __decreasesPrev = %s;\n", metricExpr)
			g.emitLinef("if (__decreasesPrev < 0) throw new Error(\"Decreases metric must be non-negative at entry: %s\");\n",
				escapeJSString(stmt.Decreases.RawText))
		}

		g.emitLinef("while (%s) {\n", g.generateExpr(stmt.Condition))
		g.incIndent()

		g.generateStmts(stmt.Body)

		// Check invariants after iteration
		g.ensuresContext = true
		for _, inv := range stmt.Invariants {
			g.emitLinef("if (!(%s)) throw new Error(\"Loop invariant failed after iteration: %s\");\n",
				g.generateExpr(inv.Expr), escapeJSString(inv.RawText))
		}
		g.ensuresContext = savedEnsures

		// Check decreases
		if stmt.Decreases != nil {
			metricExpr := g.generateExpr(stmt.Decreases.Expr)
			g.emitLinef("const __decreasesNext = %s;\n", metricExpr)
			g.emitLinef("if (__decreasesNext >= __decreasesPrev) throw new Error(\"Termination metric did not decrease: %s\");\n",
				escapeJSString(stmt.Decreases.RawText))
			g.emitLinef("if (__decreasesNext < 0) throw new Error(\"Termination metric became negative: %s\");\n",
				escapeJSString(stmt.Decreases.RawText))
			g.emitLine("__decreasesPrev = __decreasesNext;")
		}

		g.decIndent()
		g.emitLine("}")

		g.decIndent()
		g.emitLine("}")
	} else {
		g.emitLinef("while (%s) {\n", g.generateExpr(stmt.Condition))
		g.incIndent()
		g.generateStmts(stmt.Body)
		g.decIndent()
		g.emitLine("}")
	}
}

func (g *generator) generateForInStmt(stmt *ir.ForInStmt) {
	g.emit(g.indentStr())
	g.emitf("for (const %s of ", stmt.Variable)

	if rangeExpr, ok := stmt.Iterable.(*ir.RangeExpr); ok {
		// Generate range helper
		g.emitf("Array.from({ length: (%s) - (%s) }, (_, i) => (%s) + i)",
			g.generateExpr(rangeExpr.End),
			g.generateExpr(rangeExpr.Start),
			g.generateExpr(rangeExpr.Start))
	} else {
		g.emitf("%s", g.generateExpr(stmt.Iterable))
	}

	g.emit(") {\n")
	g.incIndent()
	g.generateStmts(stmt.Body)
	g.decIndent()
	g.emitLine("}")
}

// --- Expression generation ---

func (g *generator) generateExpr(e ir.Expr) string {
	if e == nil {
		return "null"
	}
	switch expr := e.(type) {
	case *ir.BinaryExpr:
		left := g.generateExpr(expr.Left)
		right := g.generateExpr(expr.Right)
		op := g.mapOperator(expr.Op)

		if expr.Op == lexer.IMPLIES {
			return fmt.Sprintf("(!%s || %s)", left, right)
		}
		if expr.Op == lexer.SLASH && expr.Type != nil && expr.Type.Name == "Int" {
			return fmt.Sprintf("((__a, __b) => { if (__b === 0) throw new Error(\"integer division by zero\"); return Math.trunc(__a / __b) || 0; })(%s, %s)", left, right)
		}

		return fmt.Sprintf("(%s %s %s)", left, op, right)

	case *ir.StringConcat:
		left := g.generateExpr(expr.Left)
		right := g.generateExpr(expr.Right)
		return fmt.Sprintf("(%s + %s)", left, right)

	case *ir.UnaryExpr:
		operand := g.generateExpr(expr.Operand)
		if expr.Op == lexer.NOT {
			return fmt.Sprintf("!%s", operand)
		}
		return fmt.Sprintf("-%s", operand)

	case *ir.CallExpr:
		return g.generateCallExpr(expr)

	case *ir.MethodCallExpr:
		return g.generateMethodCallExpr(expr)

	case *ir.FieldAccessExpr:
		obj := g.generateExpr(expr.Object)
		return fmt.Sprintf("%s.%s", obj, expr.Field)

	case *ir.OldRef:
		return expr.Name

	case *ir.VarRef:
		return expr.Name

	case *ir.SelfRef:
		return "this"

	case *ir.ResultRef:
		return "__result"

	case *ir.IntLit:
		return fmt.Sprintf("%d", expr.Value)

	case *ir.FloatLit:
		return expr.Value

	case *ir.StringLit:
		return expr.Value

	case *ir.StringInterp:
		return g.generateStringInterp(expr)

	case *ir.BoolLit:
		if expr.Value {
			return "true"
		}
		return "false"

	case *ir.CharLit:
		// Phase 31 / ADR 0041: JS represents Char as a Number (the codepoint).
		return fmt.Sprintf("%d", expr.Value)

	case *ir.ArrayLit:
		if len(expr.Elements) == 0 {
			if expr.Type != nil && expr.Type.Name == "Map" {
				return "new Map()"
			}
			return "[]"
		}
		elems := make([]string, len(expr.Elements))
		for i, el := range expr.Elements {
			elems[i] = g.generateExpr(el)
		}
		return fmt.Sprintf("[%s]", strings.Join(elems, ", "))

	case *ir.IndexExpr:
		// Phase 31 / ADR 0041: String indices count Unicode codepoints.
		if objType := expr.Object.ExprType(); objType != nil && objType.Name == "String" {
			chars := g.codepoints(g.generateExpr(expr.Object))
			if rng, ok := expr.Index.(*ir.RangeExpr); ok {
				start := g.generateExpr(rng.Start)
				end := g.generateExpr(rng.End)
				return fmt.Sprintf("%s.slice(%s, %s).join('')", chars, start, end)
			}
			idx := g.generateExpr(expr.Index)
			// Codepoint at the i-th Unicode scalar value.
			return fmt.Sprintf("%s[%s].codePointAt(0)", chars, idx)
		}
		return fmt.Sprintf("%s[%s]",
			g.generateExpr(expr.Object),
			g.generateExpr(expr.Index))

	case *ir.RangeExpr:
		// Range expressions are typically handled by for-in, but if needed standalone:
		return fmt.Sprintf("{ start: %s, end: %s }",
			g.generateExpr(expr.Start),
			g.generateExpr(expr.End))

	case *ir.ForallExpr:
		return g.generateForallExpr(expr)

	case *ir.ExistsExpr:
		return g.generateExistsExpr(expr)

	case *ir.MatchExpr:
		return g.generateMatchExpr(expr)

	case *ir.TryExpr:
		// For JavaScript, try expressions can be a simple wrapper
		return g.generateExpr(expr.Expr)

	case *ir.LambdaExpr:
		return g.generateLambdaExpr(expr)

	case *ir.AwaitExpr:
		return fmt.Sprintf("await %s", g.generateExpr(expr.Expr))

	case *ir.SpawnExpr:
		return fmt.Sprintf("(async () => { return %s; })()", g.generateExpr(expr.Expr))

	default:
		return "undefined"
	}
}

func (g *generator) generateCallExpr(expr *ir.CallExpr) string {
	switch expr.Kind {
	case ir.CallBuiltin:
		return g.generateBuiltinCall(expr)

	case ir.CallVariant:
		return g.generateVariantConstructor(expr)

	case ir.CallConstructor:
		args := make([]string, len(expr.Args))
		for i, arg := range expr.Args {
			args[i] = g.generateExpr(arg)
		}
		return fmt.Sprintf("new %s(%s)", g.mangledClassName(expr.Function), strings.Join(args, ", "))

	default: // CallFunction
		// Handle async built-in functions
		switch expr.Function {
		case "await_all":
			if len(expr.Args) == 1 {
				arg := g.generateExpr(expr.Args[0])
				return fmt.Sprintf("await Promise.all(%s)", arg)
			}
		case "await_any":
			if len(expr.Args) == 1 {
				arg := g.generateExpr(expr.Args[0])
				return fmt.Sprintf("await Promise.race(%s)", arg)
			}
		case "timeout":
			if len(expr.Args) == 2 {
				future := g.generateExpr(expr.Args[0])
				ms := g.generateExpr(expr.Args[1])
				return fmt.Sprintf(`await Promise.race([%s, new Promise((_, reject) => setTimeout(() => reject(new Error("timeout")), %s))]).then(v => ({ _tag: "Ok", value: v })).catch(e => ({ _tag: "Err", value: e.message }))`, future, ms)
			}
		case "sleep":
			if len(expr.Args) == 1 {
				ms := g.generateExpr(expr.Args[0])
				return fmt.Sprintf("new Promise(resolve => setTimeout(resolve, %s))", ms)
			}
		}
		args := make([]string, len(expr.Args))
		for i, arg := range expr.Args {
			args[i] = g.generateExpr(arg)
		}
		// Phase 17 / ADR 0030: in multi-file emission, the current module's
		// own functions are emitted with a namePrefix on their definitions.
		// Bare-name calls within that module need the same prefix so the call
		// site resolves to the defined symbol. Without this, tests in
		// non-entry modules calling local functions emit "fn is not defined"
		// at runtime.
		fnName := expr.Function
		if expr.Kind == ir.CallClosure {
			return fmt.Sprintf("%s(%s)", fnName, strings.Join(args, ", "))
		}
		if local := g.functions[expr.Function]; local != nil {
			if g.namePrefix != "" && !local.IsSpecialization {
				fnName = g.namePrefix + expr.Function
			}
		} else if prefix, ok := g.funcOrigins[expr.Function]; ok {
			// Unqualified call to an imported function: prefix with its defining
			// module rather than the current module (empty in the entry module).
			fnName = prefix + expr.Function
		}
		return fmt.Sprintf("%s(%s)", fnName, strings.Join(args, ", "))
	}
}

func (g *generator) generateBuiltinCall(expr *ir.CallExpr) string {
	switch expr.Function {
	case "print":
		if len(expr.Args) == 1 {
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("console.log(%s)", arg)
		}
	case "len":
		if len(expr.Args) == 1 {
			arg := g.generateExpr(expr.Args[0])
			// Check if arg is a Map type
			if expr.Args[0].ExprType() != nil && expr.Args[0].ExprType().Name == "Map" {
				return fmt.Sprintf("(%s.size)", arg)
			}
			// Phase 31 / ADR 0041: String len is codepoint count, not UTF-16 code units.
			if expr.Args[0].ExprType() != nil && expr.Args[0].ExprType().Name == "String" {
				return "(" + g.codepoints(arg) + ".length)"
			}
			return fmt.Sprintf("(%s.length)", arg)
		}
	case "char_from_codepoint":
		// Phase 31 / ADR 0041.
		if len(expr.Args) == 1 {
			n := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("((__cp) => (Number.isInteger(__cp) && __cp >= 0 && __cp <= 0x10FFFF && (__cp < 0xD800 || __cp > 0xDFFF)) ? { _tag: \"Ok\", value: __cp } : { _tag: \"Err\", value: \"codepoint out of range or surrogate\" })(%s)", n)
		}
	// Phase 16 / ADR 0029: assertion builtins.
	case "assert":
		if len(expr.Args) == 1 {
			cond := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("(() => { if (!(%s)) throw new Error(\"assertion failed\"); })()", cond)
		}
	case "assert_eq":
		if len(expr.Args) == 2 {
			actual := g.generateExpr(expr.Args[0])
			expected := g.generateExpr(expr.Args[1])
			// Entity equality dispatches to user-defined eq method (ADR 0029).
			if t := expr.Args[0].ExprType(); t != nil && t.IsEntity {
				return fmt.Sprintf("(() => { if (!((%s).eq(%s))) throw new Error(\"assertion failed: entity equality\"); })()", actual, expected)
			}
			// Use a structural comparison via JSON for arrays / enums / Option / Result.
			// Primitives compare via ===.
			return fmt.Sprintf("(() => { const __a = %s; const __b = %s; const __ok = (typeof __a === \"object\" && __a !== null) ? JSON.stringify(__a) === JSON.stringify(__b) : __a === __b; if (!__ok) throw new Error(\"assertion failed: expected \" + JSON.stringify(__b) + \", got \" + JSON.stringify(__a)); })()", actual, expected)
		}
	case "assert_close":
		if len(expr.Args) == 3 {
			actual := g.generateExpr(expr.Args[0])
			expected := g.generateExpr(expr.Args[1])
			epsilon := g.generateExpr(expr.Args[2])
			return fmt.Sprintf("(() => { if (Math.abs((%s) - (%s)) > (%s)) throw new Error(\"assertion failed: floats not within epsilon\"); })()", actual, expected, epsilon)
		}
	case "assert_panics":
		if len(expr.Args) == 1 {
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("(() => { let __threw = false; try { (%s)(); } catch (e) { __threw = true; } if (!__threw) throw new Error(\"assertion failed: expected panic, none occurred\"); })()", arg)
		}
	case "Ok", "Err", "Some":
		if len(expr.Args) == 1 {
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("{ _tag: \"%s\", value: %s }", expr.Function, arg)
		}
	case "None":
		return "{ _tag: \"None\" }"
	case "read_file":
		if len(expr.Args) == 1 {
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("(() => { try { return { _tag: \"Ok\", value: require(\"fs\").readFileSync(%s, \"utf-8\") }; } catch(e) { return { _tag: \"Err\", value: e.message }; } })()", arg)
		}
	case "write_file":
		if len(expr.Args) == 2 {
			path := g.generateExpr(expr.Args[0])
			content := g.generateExpr(expr.Args[1])
			return fmt.Sprintf("(() => { try { require(\"fs\").writeFileSync(%s, %s); return { _tag: \"Ok\", value: undefined }; } catch(e) { return { _tag: \"Err\", value: e.message }; } })()", path, content)
		}
	case "create_dir":
		if len(expr.Args) == 1 {
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("(() => { try { require(\"fs\").mkdirSync(%s, { recursive: true }); return { _tag: \"Ok\", value: undefined }; } catch(e) { return { _tag: \"Err\", value: e.message }; } })()", arg)
		}
	case "file_exists":
		if len(expr.Args) == 1 {
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("require(\"fs\").existsSync(%s)", arg)
		}
	case "env_get":
		if len(expr.Args) == 1 {
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("(process.env[%s] !== undefined ? { _tag: \"Some\", value: process.env[%s] } : { _tag: \"None\" })", arg, arg)
		}
	case "http_get", "http_post":
		if len(expr.Args) == 2 || len(expr.Args) == 3 {
			url := g.generateExpr(expr.Args[0])
			headers := g.generateExpr(expr.Args[1])
			post := ""
			if len(expr.Args) == 3 {
				post = fmt.Sprintf(`opts.push("-X", "POST", "--data-raw", %s); `, g.generateExpr(expr.Args[2]))
			}
			return fmt.Sprintf(
				`(() => { try { const hdrs = JSON.parse(%s || "{}"); const opts = ["-s", "--proto", "=http,https"]; for (const [k, v] of Object.entries(hdrs)) { if (k.startsWith("@") || /[\r\n]/.test(k + String(v))) throw new Error("invalid HTTP header"); opts.push("-H", k + ": " + v); } %sopts.push("--", %s); const result = require("child_process").execFileSync("curl", opts, {encoding: "utf-8"}); return { _tag: "Ok", value: result }; } catch(e) { return { _tag: "Err", value: e.status === undefined ? e.message : "curl exited with status " + e.status }; } })()`,
				headers, post, url)
		}
	case "json_get":
		if len(expr.Args) == 2 {
			jsonStr := g.generateExpr(expr.Args[0])
			key := g.generateExpr(expr.Args[1])
			return fmt.Sprintf(
				`(() => { try { const val = JSON.parse(%s)[%s]; return val !== undefined ? { _tag: "Some", value: String(val) } : { _tag: "None" }; } catch(e) { return { _tag: "None" }; } })()`,
				jsonStr, key)
		}
	case "json_path":
		if len(expr.Args) == 2 {
			jsonStr := g.generateExpr(expr.Args[0])
			path := g.generateExpr(expr.Args[1])
			return fmt.Sprintf(
				`(() => { try { const val = %s.split('.').reduce((o, k) => { if (o === undefined || o === null) return undefined; const idx = Number(k); return Number.isInteger(idx) && Array.isArray(o) ? o[idx] : o[k]; }, JSON.parse(%s)); return val !== undefined && val !== null ? { _tag: "Some", value: String(val) } : { _tag: "None" }; } catch(e) { return { _tag: "None" }; } })()`,
				path, jsonStr)
		}
	case "emit_event":
		if len(expr.Args) == 2 {
			eventType := g.generateExpr(expr.Args[0])
			payload := g.generateExpr(expr.Args[1])
			return fmt.Sprintf(`console.error("[EVENT] " + %s + ": " + %s)`, eventType, payload)
		}
	case "timestamp_ms":
		return "BigInt(Date.now())"
	case "args":
		return "process.argv.slice(1)"
	}
	// Fallback
	args := make([]string, len(expr.Args))
	for i, a := range expr.Args {
		args[i] = g.generateExpr(a)
	}
	return fmt.Sprintf("%s(%s)", expr.Function, strings.Join(args, ", "))
}

func (g *generator) generateVariantConstructor(expr *ir.CallExpr) string {
	// The enum object is declared under its module-mangled name (see
	// generateEnumDecl), so construction must reference the mangled name too.
	// Under a mangling (multi-module / cross-package builds) emitting the bare
	// original name produced `Color.Red()` for a `const LibColor = {...}` object
	// — a ReferenceError at runtime. JS variant construction is positional, so
	// the args carry through directly with no field-name or cross-module enum
	// lookup needed (an empty arg list yields the unit-variant form).
	mangledName := g.mangledEnumName(expr.EnumName)
	args := make([]string, len(expr.Args))
	for i, arg := range expr.Args {
		args[i] = g.generateExpr(arg)
	}
	return fmt.Sprintf("%s.%s(%s)", mangledName, expr.Function, strings.Join(args, ", "))
}

func (g *generator) generateMethodCallExpr(expr *ir.MethodCallExpr) string {
	// Module-qualified calls
	if expr.IsModuleCall && g.moduleManglings != nil {
		args := make([]string, len(expr.Args))
		for i, arg := range expr.Args {
			args[i] = g.generateExpr(arg)
		}

		if expr.CallKind == ir.CallConstructor {
			// Use typeOrigins (keyed by entity name) so the prefix matches the
			// definition regardless of whether the user qualified with module
			// name or package name.
			return fmt.Sprintf("new %s(%s)", g.mangledClassName(expr.Method), strings.Join(args, ", "))
		}
		if prefix, specialized := g.funcOrigins[expr.Method]; specialized && prefix == "" {
			return fmt.Sprintf("%s(%s)", expr.Method, strings.Join(args, ", "))
		}

		// Resolve module prefix: moduleManglings maps declaration names to file-based prefixes
		prefix := expr.ModuleName + "_"
		if g.moduleManglings != nil {
			if p, ok := g.moduleManglings[expr.ModuleName]; ok {
				prefix = p
			}
		}
		mangledFnName := prefix + expr.Method
		return fmt.Sprintf("%s(%s)", mangledFnName, strings.Join(args, ", "))
	}

	obj := g.generateExpr(expr.Object)

	// Result/Option predicate methods
	if expr.Method == "is_ok" {
		return fmt.Sprintf("(%s._tag === \"Ok\")", obj)
	}
	if expr.Method == "is_err" {
		return fmt.Sprintf("(%s._tag === \"Err\")", obj)
	}
	if expr.Method == "is_some" {
		return fmt.Sprintf("(%s._tag === \"Some\")", obj)
	}
	if expr.Method == "is_none" {
		return fmt.Sprintf("(%s._tag === \"None\")", obj)
	}

	// to_string() method on Int, Float, Bool, Char.
	// Phase 31 / ADR 0041: Char.to_string emits the single-char string via codepoint.
	if expr.Method == "to_string" && len(expr.Args) == 0 {
		if objType := expr.Object.ExprType(); objType != nil && objType.Name == "Char" {
			return fmt.Sprintf("String.fromCodePoint(%s)", obj)
		}
		return fmt.Sprintf("String(%s)", obj)
	}

	// Phase 31 / ADR 0041: Char methods.
	if objType := expr.Object.ExprType(); objType != nil && objType.Name == "Char" {
		switch expr.Method {
		case "to_codepoint":
			// Char is stored as JS Number (codepoint), so to_codepoint is identity.
			// Matches IntLit's JS representation (also Number), so assert_eq works.
			return fmt.Sprintf("(%s)", obj)
		case "is_digit":
			return fmt.Sprintf("((__c) => __c >= 48 && __c <= 57)(%s)", obj)
		case "is_alpha":
			return fmt.Sprintf("((__c) => (__c >= 65 && __c <= 90) || (__c >= 97 && __c <= 122))(%s)", obj)
		case "is_alphanumeric":
			return fmt.Sprintf("((__c) => (__c >= 48 && __c <= 57) || (__c >= 65 && __c <= 90) || (__c >= 97 && __c <= 122))(%s)", obj)
		case "is_whitespace":
			return fmt.Sprintf("((__c) => __c === 32 || __c === 9 || __c === 10 || __c === 13)(%s)", obj)
		case "is_lowercase":
			return fmt.Sprintf("((__c) => __c >= 97 && __c <= 122)(%s)", obj)
		case "is_uppercase":
			return fmt.Sprintf("((__c) => __c >= 65 && __c <= 90)(%s)", obj)
		}
	}

	// String methods
	if objType := expr.Object.ExprType(); objType != nil && objType.Name == "String" {
		switch expr.Method {
		case "len":
			// Phase 31 / ADR 0041: codepoint count, not UTF-16 code units.
			return g.codepoints(obj) + ".length"
		case "to_lowercase":
			return fmt.Sprintf("%s.toLowerCase()", obj)
		case "trim":
			return fmt.Sprintf("%s.trim()", obj)
		case "starts_with":
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("%s.startsWith(%s)", obj, arg)
		case "contains":
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("%s.includes(%s)", obj, arg)
		case "split":
			arg := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("%s.split(%s)", obj, arg)
		}
	}

	// Map methods
	if objType := expr.Object.ExprType(); objType != nil && objType.Name == "Map" {
		switch expr.Method {
		case "get":
			key := g.generateExpr(expr.Args[0])
			def := g.generateExpr(expr.Args[1])
			return fmt.Sprintf("(%s.has(%s) ? %s.get(%s) : %s)", obj, key, obj, key, def)
		case "set":
			key := g.generateExpr(expr.Args[0])
			val := g.generateExpr(expr.Args[1])
			return fmt.Sprintf("%s.set(%s, %s)", obj, key, val)
		case "contains":
			key := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("%s.has(%s)", obj, key)
		case "keys":
			return fmt.Sprintf("Array.from(%s.keys())", obj)
		case "remove":
			key := g.generateExpr(expr.Args[0])
			return fmt.Sprintf("%s.delete(%s)", obj, key)
		}
	}

	args := make([]string, len(expr.Args))
	for i, arg := range expr.Args {
		args[i] = g.generateExpr(arg)
	}
	return fmt.Sprintf("%s.%s(%s)", obj, expr.Method, strings.Join(args, ", "))
}

func (g *generator) generateForallExpr(expr *ir.ForallExpr) string {
	rangeStart := g.generateExpr(expr.Domain.Start)
	rangeEnd := g.generateExpr(expr.Domain.End)
	body := g.generateExpr(expr.Body)

	return fmt.Sprintf("(() => {\n"+
		"  let __forallHolds = true;\n"+
		"  for (let %s = %s; %s < %s; %s++) {\n"+
		"    if (!(%s)) {\n"+
		"      __forallHolds = false;\n"+
		"      break;\n"+
		"    }\n"+
		"  }\n"+
		"  return __forallHolds;\n"+
		"})()", expr.Variable, rangeStart, expr.Variable, rangeEnd, expr.Variable, body)
}

func (g *generator) generateExistsExpr(expr *ir.ExistsExpr) string {
	rangeStart := g.generateExpr(expr.Domain.Start)
	rangeEnd := g.generateExpr(expr.Domain.End)
	body := g.generateExpr(expr.Body)

	return fmt.Sprintf("(() => {\n"+
		"  let __existsFound = false;\n"+
		"  for (let %s = %s; %s < %s; %s++) {\n"+
		"    if (%s) {\n"+
		"      __existsFound = true;\n"+
		"      break;\n"+
		"    }\n"+
		"  }\n"+
		"  return __existsFound;\n"+
		"})()", expr.Variable, rangeStart, expr.Variable, rangeEnd, expr.Variable, body)
}

func (g *generator) generateLambdaExpr(expr *ir.LambdaExpr) string {
	params := make([]string, len(expr.Params))
	for i, p := range expr.Params {
		params[i] = p.Name
	}
	return "(" + strings.Join(params, ", ") + ") => { return " + g.generateExpr(expr.Body) + "; }"
}

func (g *generator) generateMatchExpr(expr *ir.MatchExpr) string {
	scrutinee := g.generateExpr(expr.Scrutinee)

	// Generate if/else chain
	var sb strings.Builder
	sb.WriteString("(() => {\n")
	sb.WriteString("  const __scrutinee = ")
	sb.WriteString(scrutinee)
	sb.WriteString(";\n")

	for i, arm := range expr.Arms {
		if arm.Pattern.IsWildcard {
			sb.WriteString("  return ")
			sb.WriteString(g.generateExpr(arm.Body))
			sb.WriteString(";\n")
		} else {
			if i > 0 {
				sb.WriteString("  else ")
			} else {
				sb.WriteString("  ")
			}
			sb.WriteString("if (__scrutinee._tag === \"")
			sb.WriteString(arm.Pattern.VariantName)
			sb.WriteString("\") {\n")

			// Destructure bindings
			for j, binding := range arm.Pattern.Bindings {
				if j < len(arm.Pattern.FieldNames) {
					sb.WriteString("    const ")
					sb.WriteString(binding)
					sb.WriteString(" = __scrutinee.")
					sb.WriteString(arm.Pattern.FieldNames[j])
					sb.WriteString(";\n")
				} else if arm.Pattern.IsBuiltin {
					// Builtin patterns use 'value' field
					sb.WriteString("    const ")
					sb.WriteString(binding)
					sb.WriteString(" = __scrutinee.value;\n")
				}
			}

			sb.WriteString("    return ")
			sb.WriteString(g.generateExpr(arm.Body))
			sb.WriteString(";\n")
			sb.WriteString("  }\n")
		}
	}

	sb.WriteString("})()")
	return sb.String()
}

// --- Helpers ---

func (g *generator) mapOperator(op lexer.TokenType) string {
	switch op {
	case lexer.PLUS:
		return "+"
	case lexer.MINUS:
		return "-"
	case lexer.STAR:
		return "*"
	case lexer.SLASH:
		return "/"
	case lexer.PERCENT:
		return "%"
	case lexer.EQ:
		return "==="
	case lexer.NEQ:
		return "!=="
	case lexer.LT:
		return "<"
	case lexer.GT:
		return ">"
	case lexer.LEQ:
		return "<="
	case lexer.GEQ:
		return ">="
	case lexer.AND:
		return "&&"
	case lexer.OR:
		return "||"
	default:
		return "?"
	}
}

func (g *generator) mangleIntentName(desc string) string {
	desc = strings.ToLower(desc)
	reg := regexp.MustCompile(`[^a-z0-9]+`)
	desc = reg.ReplaceAllString(desc, "_")
	desc = strings.Trim(desc, "_")
	if len(desc) > 0 && desc[0] >= '0' && desc[0] <= '9' {
		desc = "_" + desc
	}
	if desc == "" {
		desc = "__intent"
	}
	return "__intent_" + desc
}

func escapeJSString(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "\"", "\\\"")
	s = strings.ReplaceAll(s, "\n", "\\n")
	s = strings.ReplaceAll(s, "\t", "\\t")
	return s
}

// generateStringInterp generates JS template literal for string interpolation.
// "hello {expr} world" -> `hello ${expr} world`
func (g *generator) generateStringInterp(interp *ir.StringInterp) string {
	var sb strings.Builder
	sb.WriteByte('`')

	for _, part := range interp.Parts {
		if part.IsExpr {
			sb.WriteString("${")
			sb.WriteString(g.generateExpr(part.Expr))
			sb.WriteByte('}')
		} else {
			// Escape backticks and ${} in static parts for JS template literal
			escaped := strings.ReplaceAll(part.Static, "\\", "\\\\")
			escaped = strings.ReplaceAll(escaped, "`", "\\`")
			escaped = strings.ReplaceAll(escaped, "${", "\\${")
			sb.WriteString(escaped)
		}
	}

	sb.WriteByte('`')
	return sb.String()
}
