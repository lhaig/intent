# Attractor-in-Intent: Development Strategy

The current native CLI and upstream conformance work are tracked in the
[conformance plan](../../prds/active/prd-attractor-conformance.md).

## Approach

Attractor (a DOT-based AI pipeline orchestration spec) serves as the primary driver for Intent language development. By implementing the Attractor spec in Intent, we organically discover language gaps that need to be filled — each gap becomes a concrete, motivated roadmap item.

This is preferable to designing language features in the abstract: every addition is justified by a real use case, and progress is measurable against the spec.

## Current Coverage

**Phase 1-9 (complete):** Structural and logical skeleton, string stdlib, Array\<String\> entity fields, Map\<K,V\> type, Result\<T,E\> error handling, Handler trait with 5 implementations, I/O standard library, HTTP/JSON/event builtins, 12/12 lint rules, HandlerRegistry dispatch, Map key type safety, json_path builtin — ~95% of the spec by section count.

| Spec Area | Status | Files |
|-----------|--------|-------|
| Type model (entities, enums, invariants) | Done | types.intent |
| Edge selection (5-step priority algorithm) | Done | edge_selection.intent |
| Retry policy (exponential backoff, 5 presets) | Done | retry.intent |
| Graph validation (12 of 12 lint rules) | Done | validation.intent |
| Status helpers (match on StageStatus variants) | Done | attractor.intent |
| Contract system (requires/ensures/invariant/intent blocks) | Done | all files |
| Multi-file module system | Done | main.intent imports 4 modules |

Both single-file (`attractor.intent`) and multi-file (`main.intent`) versions compile to native binaries and run correctly.

### What works well

- Entity invariants enforce spec constraints (max_retries >= 0, weight >= 0, no self-loops)
- Constructor contracts match invariant preconditions
- `old()` postconditions on Checkpoint.advance() enforce monotonic progress
- Match expressions cover all enum variants exhaustively
- Intent blocks link natural-language goals to formal contracts
- The 5-step edge selection algorithm is faithfully modeled with bounds postconditions

| Context propagation (PipelineContext entity) | Done | types.intent |
| Condition evaluation with context variables | Done | edge_selection.intent |
| Checkpoint node_retries tracking | Done | types.intent |
| Outcome context_updates | Done | types.intent |
| Error handling (Result\<T,E\> on retry/validation) | Done | retry.intent, validation.intent |
| Handler execution with retry (execute_with_retry) | Done | retry.intent |
| Graph validation aggregate (validate_graph) | Done | validation.intent |
| Loop refactoring (break/continue replacing done flags) | Done | edge_selection.intent, validation.intent |
| Handler trait + 5 implementations (static dispatch) | Done | handlers.intent |
| HandlerRegistry (enum-based dispatch) | Done | types.intent, handlers.intent, retry.intent |
| WARNING lint rules (5 rules + aggregate) | Done | validation.intent |
| Map\<Float,V\> compile-time rejection | Done | checker types.go |
| json_path nested JSON extraction | Done | checker, IR, rustbe, jsbe |

### Known limitations in current implementation

- HandlerRegistry implemented using enum-based dispatch (HandlerKind + resolve_handler/dispatch_handler) instead of trait objects
- Traits don't support invariants, only method-level requires/ensures contracts

## Gap-to-Feature Mapping

Each gap found while implementing Attractor maps to an Intent language feature. Ordered by what unlocks the most Attractor coverage:

### Phase 2: String Standard Library

**Attractor need:** Condition expression parsing, label normalization, context key lookup.

**What's blocked without it:**
- `evaluate_condition()` can't parse `"outcome=success && context.tests_passed=true"`
- `normalize_label()` can't strip accelerator prefixes or lowercase
- `context.*` condition keys can't be matched
- Reachability lint rule needs string equality checks in arrays

**Intent feature:** String methods — `split(delim)`, `to_lowercase()`, `trim()`, `starts_with(prefix)`, `contains(substr)`, `len()`.

**Attractor deliverable:** General-purpose condition parser replacing the hard-coded string comparisons. Label normalization. 5 more validation lint rules.

### Phase 3: Array\<String\> on Entity Fields

**Attractor need:** `suggested_next_ids` in Outcome, `completed_nodes` in Checkpoint, BFS worklist for reachability.

**What's blocked without it:**
- Edge selection Step 3 (suggested next IDs) is skipped entirely
- Checkpoint can't track which nodes have been visited
- Graph reachability requires a worklist queue of node ID strings

**Intent feature:** Confirm and fix `Array<T>` where T is a primitive type (String, Int, Bool) in entity fields, function params, and return types.

**Attractor deliverable:** Full 5-step edge selection, reachability lint rule, Checkpoint with completed_nodes.

### Phase 4: Map\<K,V\> Type

**Attractor need:** Context (the entire state-passing mechanism between pipeline stages), node_retries in Checkpoint, context_updates in Outcome.

**What's blocked without it:**
- The Context object — the central data structure of the execution engine
- `context_updates` field in Outcome (merged after each node)
- `node_retries` tracking in Checkpoint
- HandlerRegistry (mapping type strings to handlers)

**Intent feature:** `Map<K, V>` type with `get(key)`, `set(key, value)`, `contains(key)`, `keys()`, `remove(key)`.

**Attractor deliverable:** Context propagation between stages, full Checkpoint, condition evaluation with context variables.

### Phase 5: Error Handling (Result\<T,E\>)

**Attractor need:** Retry loop wraps handler execution in try/catch, converting exceptions to FAIL outcomes. ArtifactStore raises on missing artifacts. Validation raises ValidationError.

**What's blocked without it:**
- `execute_with_retry()` can't catch handler failures
- `validate_or_raise()` can't signal errors to callers
- The pattern "try something, fall back on failure" is pervasive in the spec

**Intent feature:** `Result<T, E>` type, `?` propagation operator, `match` on Ok/Err variants, contracts on error paths.

**Attractor deliverable:** Retry loop with exception handling, validation error propagation, artifact store error returns.

### Phase 6: Traits / Interfaces

**Attractor need:** Handler interface (9 handler types all implement `execute(node, context, graph) -> Outcome`), LintRule interface, Transform interface.

**What's blocked without it:**
- No unified Handler dispatch — each handler is an isolated function
- Can't build a HandlerRegistry that resolves handlers by type string
- LintRule and Transform extensibility patterns are inexpressible

**Intent feature:** Trait definitions, trait implementations on entities, trait-based dispatch in codegen.

**Attractor deliverable:** Handler interface with implementations for start, exit, codergen, conditional, wait.human, tool, stack.manager_loop. HandlerRegistry dispatch.

### Phase 7: I/O Standard Library

**Attractor need:** Log writing, checkpoint persistence, artifact storage, DOT file parsing.

**What's blocked without it:**
- Every "write to {logs_root}" operation
- Checkpoint save/restore
- ArtifactStore file-backed storage
- Reading .dot files from disk

**Intent feature:** File read/write, JSON serialization, environment variables, stdout formatting.

**Attractor deliverable:** Persistent execution engine with log output and checkpoint recovery.

### Phase 8: Network I/O and Runtime

**Attractor need:** LLM API calls, HTTP server mode, SSE event streaming.

**What's blocked without it:**
- CodergenBackend can't call LLM APIs
- No HTTP server for pipeline management
- No event streaming for TUI/web frontends

**Intent feature:** HTTP client/server, async I/O, FFI to Rust networking crates.

**Attractor deliverable:** Full Attractor runtime — a working AI pipeline orchestrator.

### Phase 10: Async retry + parallel handler fan-out (Phases 11-13 follow-up)

**Attractor need:** Retries with real exponential backoff (the original sync retry loop computed `delay_for_attempt()` but never slept). Parallel `stack.manager_loop` fan-out so independent handlers can run concurrently — previously listed under "Features Not Driven by Attractor" because Intent had no concurrency primitives.

**Intent feature:** Phase 12 — async/await/spawn, `sleep`, `await_all`. Phase 13 — `intent.toml` manifest.

**Attractor deliverable:**
- `examples/attractor/async_retry.intent` — `execute_with_retry_async` awaits `sleep(delay_for_attempt(prev, policy))` between attempts.
- `examples/attractor/parallel.intent` — `execute_handlers_parallel` spawns one task per node and joins them with `await_all`, preserving outcome-by-index correlation.
- `examples/attractor/main_async.intent` — entry point binding both features end-to-end on the Rust target (verified: prints `true\n3`).
- `examples/attractor/intent.toml` — package manifest.

**Compiler-side discoveries during this work (all fixed):** async fn Rust signature must emit `-> T` not `-> JoinHandle<T>`; `tokio::spawn` should receive the future directly (no inner `async move` wrapper that forces by-move capture of every variable); `AwaitExpr` needs an `IsJoinHandle` flag to distinguish spawn-handle await from direct async-fn await; `await_all`/`await_any` must unwrap per-handle `JoinError`; `sleep` no longer wraps in `tokio::spawn`; spawn checker accepts module-qualified calls; `Ok()`/`Err()`/`Some()` inference peels `Future<>` from async-fn return types; `cloneIfNeeded` skips `Future` types (JoinHandle is non-Clone).

**Phase 11 (user-defined generics):** N/A for Attractor — its domain model is fixed-shape (NodeAttr, EdgeAttr, Outcome, …) and the built-in generics (`Array<T>`, `Map<K,V>`, `Result<T,E>`, `Option<T>`, `Future<T>`) cover everything it actually needs. User-defined generics were not exercised by this round.

## Features Not Driven by Attractor

Some spec requirements fall outside Intent's design goals:

- **Timestamp/Duration type** — needed for checkpoints and timeouts but could be modeled as Int (epoch millis) until a proper type is added.
- **Random number generation** — needed for retry jitter only. Low priority.

## How to Use This Document

1. Pick the next phase based on what's most impactful for Attractor coverage
2. Implement the Intent language feature (lexer/parser/checker/codegen)
3. Immediately use it in the Attractor example to validate
4. Document any new gaps discovered during implementation
5. Update this document with progress

Each phase should produce both a language improvement and a visible expansion of the Attractor implementation, keeping the two projects in lockstep.

## Progress Log

| Date | What | Bugs/Gaps Found |
|------|------|-----------------|
| 2026-02-20 | Phase 1 complete: 8 codegen/checker bugs fixed, single-file and multi-file compile and run | enum defaults, &self/&mut self, String cloning, cross-module resolution, empty arrays, verified_by for constructors and functions |
| 2026-02-20 | Phase 2 complete: String stdlib (6 methods), legacy codegen removed, dynamic condition parsing | Array.len() method not available (use len() builtin), Rust borrow checker issues with entity methods on borrowed refs |
| 2026-02-23 | Phase 3 complete: Array\<String\> entity fields, full 5-step edge selection, BFS reachability, Checkpoint.completed_nodes | No compiler changes needed — Array\<String\> on entity fields already worked |
| 2026-02-23 | Phase 4 complete: Map\<K,V\> type across checker + Rust/JS/WASM backends. PipelineContext, node_retries, context_updates, context-aware condition evaluation | Map\<Float,V\> not rejected at compile time (Rust HashMap requires Eq+Hash) |
| 2026-02-24 | Phase 5 complete: Result\<T,E\> error handling in retry and validation, done-flag loop refactoring to break, grammar docs updated, error_handling.intent example | No compiler changes needed -- all features already implemented. Match arms are expression-only (can't contain continue/return). |
| 2026-02-26 | Phase 6 complete: Handler trait with 5 implementations (Start, Exit, Conditional, Codergen, Tool), dispatch functions for cross-module use | Trait impl methods only merge into entity info within the defining module; cross-module dispatch requires wrapper functions. HandlerRegistry deferred (needs trait objects). |
| 2026-02-26 | Checker improvements: verified_by supports trait method contracts (Handler.execute.requires), cross-module trait method resolution fixed (Pass 1 now runs checkImplBlocks), dispatch wrappers removed, retry.intent uses trait-based handler dispatch | None -- all workarounds eliminated |
| 2026-02-26 | Phase 7 complete: I/O standard library -- read_file, write_file, create_dir, file_exists, env_get builtins + to_string() method on Int/Float/Bool. Wired through checker, IR, Rust codegen, JS codegen. | No compiler architecture changes needed -- builtins follow existing name-match pattern |
| 2026-02-27 | Phase 8 complete: HTTP/JSON/event builtins -- http_post, http_get, json_get, emit_event, timestamp_ms. Cargo.toml dependency management (reqwest, serde_json conditional on usage). New examples: persistence.intent, llm.intent. Updated main.intent and handlers.intent with LLM integration. ADR 0020. | JS HTTP uses curl via execSync (not production-grade). JSON extraction limited to top-level string keys. Cargo.toml scan-based dependency detection could false-positive on string literals. |
| 2026-02-27 | Phase 9 complete: 5 WARNING lint rules (retry_target_exists, goal_gate_has_retry, prompt_on_llm_nodes, type_known, condition_syntax) + validate_warnings aggregate. HandlerKind enum + resolve_handler/dispatch_handler. Map\<Float,V\> rejected at compile time. json_path builtin (4-layer: checker, IR, rustbe, jsbe). Rust codegen improvements: typeOrigins for cross-module type names, module declaration name mapping, enum variant qualification, intra-module function prefixing, impl block entity name mangling. ADR 0021. | Multi-file Rust codegen has pre-existing ownership/borrowing issues preventing native binary compilation of the full attractor example. Cross-module exprTypes not populated for some enum variant identifiers (workaround: fallback enum variant resolution in IR lowerer). |
| 2026-05-28 | Phase 10 complete: applied Phases 11-13 to Attractor. New async_retry.intent (sleep-backed backoff closing the long-standing "delay computed but never waited" gap), parallel.intent (spawn + await_all fan-out — was listed as a non-goal), main_async.intent entry point, intent.toml manifest. Drive-by fix to retry.intent (pre-existing bare-array literal). | Phase 14 follow-up bugs surfaced: async-fn Rust signature was JoinHandle<T> instead of T (broke all async builds with cargo); SpawnExpr async-move wrapper forced by-move capture preventing multi-spawn; AwaitExpr needed IsJoinHandle distinction; await_all over JoinHandles needed per-element JoinError unwrap; checker spawn rejected module-qualified calls; Ok()/Err() inference didn't peel Future from async return type; cloneIfNeeded tried to clone non-Clone JoinHandle. All fixed; six rustbe tests updated to match new (cargo-verified) emit patterns. |
