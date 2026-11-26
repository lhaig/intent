# PRD — Phase 58: Self-Hosted Checker — remaining parity tail

## 1. Overview

Phases 48/53 drove the self-hosted (stage2) checker to byte-equal parity with
stage1 across the valid corpus plus every invalid fixture (`make diff-checker`
100/100). Phase 58 covers the residual diagnostics listed below. The checker
uses the same rule as [ADR 0056](../../docs/decisions/0056-self-hosted-expression-inference.md)
when an expression's type cannot be determined.

## 2. Status

### Shipped (2026-07-10) — the high-value items
Each landed as a gate-verified slice (`make diff-checker` byte-equal, selfcheck-checker green):
- **Method-call return-type inference** — user-entity methods, with bare type-param
  substitution through the receiver's type args (Phase 48).
- **Contract-clause name/type recursion** — `requires`/`ensures`/`invariant` clauses
  recursed through `check_expr_names`, with `result`/`old()` handled as contract keywords (Phase 48).
- **impl-block-method contracts** — the trait's + impl's requires/ensures checked in the impl method scope.
- **immutable-target checks** — per-binding mutability in the `Scope` + the five stage1
  diagnostics (assign / index-assign to an immutable var/array; push/set/remove on an immutable array/map).

### Shipped (2026-11-26)
- **Extern FFI type diagnostics** — the checker matches stage1 for known extern
  parameter and return types that the bridge rejects, including nested payloads.
  `ck_extern_unbridgeable.intent` covers the diagnostics and a supported signature.

- **Built-in-method return typing** — the checker uses the return types of Array,
  Map, Ok/Err and Some/None predicates, String, Char, and primitive conversions.
- **Module-qualified missing constructors** — both stages use the same import
  bindings. The checker reports the source path for file and package aliases,
  including qualified generic calls.
- **Target annotations** — the checker reports the WASM warning and rejects unknown
  targets and duplicate `@target_specific` annotations at the annotation position.
- **Function operands in `assert_eq`** — function signatures use stage1 formatting
  and comparable-type rules, including nested types, inferred lambdas, and
  function-valued parameters and calls.

`make diff-checker` matches 116 inputs. `make selfcheck-checker` matches all 13
core source modules.

## 3. Non-goals

Return-type-mismatch on `return` statements — stage1's `checkReturnStmt` does not
compare the return value to the declared type, so there is nothing to port.

## 4. Success metric

Each item, when picked up, ships as an independent byte-equal-gated slice with an
invalid fixture in `check-fixtures/` (or a shared-parser/formatter/linter change +
the full gate suite), exactly like the Phase 48/53 slices — `make diff-checker`
stays green throughout.
