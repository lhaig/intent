# Attractor in Intent

Compile the native command from the repository root with Cargo and Rust 1.89 or newer.

```sh
make build
./intentc build examples/attractor/cli.intent
./cli validate examples/attractor/fixtures/linear.dot
./cli run examples/attractor/fixtures/linear.dot run-dir
./cli status run-dir
./cli resume run-dir
```

`validate` reports DOT and graph diagnostics. `run` validates the graph and
reports stage events on stderr. Invalid graphs and failed runs exit with status
1. Invalid command usage exits with status 2.

The optional run directory holds a durable checkpoint and stage directories.
Stage `status.json` files record outcomes and attempts. Codergen stages also
save `prompt.md` and `response.md`. Resume continues from the last saved
transition, including any scheduled retry. An interrupted handler can run again
if its transition was still pending. Use the same working directory when
resuming a run that uses relative file paths. A `loop_restart` edge starts the
target with fresh context and a new checkpoint under `.restart`.

The CI triage pipeline reads `test.log` and writes `triage.md` in the current
directory. It recognizes named failures in Go and Intent test output. The
GitHub Actions test job runs this pipeline if either test step fails.

## Software factory example

The [recipe permission pipeline](factory/recipe-permissions.dot) starts with a
requirement and an existing HTTP application fixture. Attractor sends the plan
and baseline policy to the model, compiles the proposed Intent expression, and
runs independent API and persistence tests. A failed check sends its log to a
revision stage. The approval gate displays the verified patch, test results,
and model review. Approval writes `release/candidate.patch` and
`release/decision.json` under the run directory.

Run from the repository root with Python 3.10 or newer and the provider
settings below.

```sh
make build
./intentc build examples/attractor/cli.intent
./cli run examples/attractor/factory/recipe-permissions.dot recipe-permission-run
```

The fixture accepts one Boolean expression over the recipe roles as model
output. Its trusted adapter inserts that expression into a copy of the policy
and checks the candidate. The fixture runs the compiled policy from its own
HTTP handler.

For model stages and human gates, use `input_artifacts="plan/response.md,check/check.log"`
to declare inputs from completed stages in the same saved run. The runner
accepts regular UTF-8 files up to 64 KiB each, with a combined limit of
262,144 characters per stage. It saves the exact hydrated model prompt.
Relative references use the original DOT stage ID.

## Multi-file repository workflow

Use [repository.dot](factory/repository.dot) to work against a Git repository.
Set `ATTRACTOR_FACTORY_SPEC` to a JSON file like this.

```json
{
  "repository": "../recipe-book",
  "requirement_file": "requirement.md",
  "allowed_paths": ["policy.intent", "recipe.go"],
  "context_paths": ["recipe_test.go", "README.md"],
  "include_intent_guide": true,
  "checks": [["{intentc}", "build", "policy.intent"], ["go", "test", "./..."]]
}
```

`repository` and `requirement_file` resolve relative to the spec file.
`allowed_paths` and optional `context_paths` are relative to the target
repository. The factory snapshots its committed `HEAD`, reads selected
context such as acceptance tests and architecture notes from that snapshot,
and sends it as a read-only artifact. Context paths must be disjoint from
editable paths. Each check is an argument list, and `{intentc}` uses the
compiler from this checkout.

When an editable path ends in `.intent`, the factory includes this Intent
checkout's [language guide](../../INTENT.md) before planning. Set
`include_intent_guide` to `true` to include it for another scope, or to
`false` to omit it. The prepared files are saved in `prepare/context.txt`
and `prepare/intent-guide.md`. Planning, implementation, revision, and
review receive the same snapshots.

```sh
export ATTRACTOR_FACTORY_SPEC=/path/to/factory-spec.json
./cli run examples/attractor/factory/repository.dot multi-file-run
```

Inspect `package/candidate.patch` and `package/check.log` in the run
directory at review. Approval releases the patch and its decision record.
The verifier retains complete command output in `verify/check-full.log` or
`recheck/check-full.log`. The editable excerpt, context excerpt, guide,
and patch each have a 60 KiB limit. Keep the selected context focused so
the complete prompt fits your provider and model.

To verify a proposal you've prepared locally, add `"proposal_file": "proposal.json"`
to the spec and run [repository-local.dot](factory/repository-local.dot).
The proposal uses the same JSON object as the model response, with a
`files` mapping from declared relative paths to complete text contents.
The local pipeline runs the same checkout, checks, and approval gate.

Run the factory with a trusted spec. Use an OS sandbox or container to
evaluate proposals from a provider you have not vetted.

## Pipeline handlers

- Codergen uses `LLM_API_KEY` and a model set through `LLM_API_MODEL`, a DOT
  attribute, or a model stylesheet. Set `LLM_API_URL` to use another
  OpenAI-compatible chat-completions endpoint. Prompts can reference `$goal`.
- Human gates present outgoing edges in declaration order. The operator can
  enter a number, a shortcut, a label, or `skip`. A configured `timeout` can
  select the edge target in `human.default_choice`.
- Parallel stages run branches in declaration order with isolated contexts.
  The common fan-in consumes their result summaries. Its default ranking uses
  outcome, score, and node ID. An optional fan-in prompt lets the configured
  provider choose a successful branch.
- Tool stages execute the shell command in `tool_command`. Graph attributes
  such as `handler.review` register a command for nodes with `type=review`.
  Registered commands can return outcome JSON on stdout. When a run directory
  is supplied, commands can also write `$ATTRACTOR_STAGE_DIR/status.json`.
  See the [registered handler fixture](fixtures/custom-handler.dot).
- Manager stages can supervise a child DOT pipeline and route using
  `stack.child.*` telemetry. See the [supervisor fixture](fixtures/manager.dot).

## Verification

Run `make test-attractor` for Intent regression tests and native smoke tests.
Run `make test-attractor-interruption` to check shutdown, resume, and provider
responses with a localhost server. It also verifies factory revision,
approval after resume, rejection, and a failed revision using the recipe
fixture. The suite uses Python 3.10 or newer.

With live provider credentials and a model configured, the same native command
can run the three-stage provider smoke fixture.

```sh
./cli run examples/attractor/fixtures/provider-smoke.dot provider-run
./cli status provider-run
```

The [conformance plan](../../prds/active/prd-attractor-conformance.md) records
the scope, evidence, and open verification.
