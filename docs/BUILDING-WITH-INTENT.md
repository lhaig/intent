# Build with Intent and Attractor

Intent compiles application rules and checks their contracts. Attractor runs
the development workflow that proposes a change, tests it, and hands it to a
reviewer. The recipe-app journey starts with a permission rule and an HTTP
application fixture.

## Build and test an Intent program

Start in the Intent checkout with Go 1.26 or newer and Rust 1.89 or newer
with Cargo. The factory acceptance suite also uses Python 3.10 or newer.

```sh
make build
./intentc check examples/bank_account.intent
./intentc test examples/bank_account.intent

repo=$PWD
work=$(mktemp -d)
(
  cd "$work"
  "$repo/intentc" build "$repo/examples/bank_account.intent"
  ./bank_account
)
```

The account example demonstrates a precondition and a postcondition on
deposits. Deposits require a positive amount, and the balance after a deposit
equals the previous balance plus that amount. Its tests include a refused
withdrawal that preserves the balance. The example binary exits successfully
after exercising the account. [Account source](../examples/bank_account.intent) · [Intent language guide](../INTENT.md)

## Run an Attractor pipeline

Keep `repo` and `work` from the previous step. Build the CLI and try the CI
triage pipeline with a small sample test log. This pipeline runs without
model credentials.

```sh
(
  cd "$work"
  "$repo/intentc" build "$repo/examples/attractor/cli.intent"
  printf '%s\n' '--- FAIL: TestViewerCannotSave (0.01s)' > test.log
  ./cli validate "$repo/examples/attractor/fixtures/ci-triage.dot"
  ./cli run "$repo/examples/attractor/fixtures/ci-triage.dot" triage-run
  ./cli status triage-run
  cat triage.md
)
```

Expect `success at done` and a Markdown report naming
`TestViewerCannotSave`. Validation reports a warning because the sample
triage goal gate has no retry target. Attractor saves the pipeline checkpoint
and per-stage outcomes under `triage-run/`. [Attractor CLI guide](../examples/attractor/README.md)

## Follow a requirement through to a reviewed patch

The recipe permission fixture starts from a concrete requirement: editors
and owners can save changes, and a viewer's write is refused while the
stored recipe stays intact. The web fixture starts with an owner-only edit
rule. Its API and persistence tests catch the missing editor access.
[Requirement](../examples/attractor/factory/requirement.md) · [Factory pipeline](../examples/attractor/factory/recipe-permissions.dot)

From the repository root, run the repeatable acceptance suite.

```sh
make test-attractor-interruption
```

The suite starts a localhost provider. An owner-only proposal fails the API
check. Attractor passes the failure log to revision, compiles the corrected
Intent rule, and runs the tests again. It resumes a stopped run at the human
review gate and checks that an approved patch is applicable. Separate
tests exercise rejection and an unsuccessful revision.

For an interactive run with a compatible model, set `LLM_API_KEY` and
`LLM_API_MODEL` in your environment. Use `LLM_API_URL` for a custom
OpenAI-compatible chat-completions endpoint. Run from the checkout root so
the pipeline's tool commands can find the fixture.

```sh
"$work/cli" run examples/attractor/factory/recipe-permissions.dot "$work/recipe-run"
"$work/cli" status "$work/recipe-run"
```

At review, look at the patch and the verification output before choosing
Approve or Reject. Approval writes `recipe-run/release/candidate.patch`
and `recipe-run/release/decision.json` under `$work`. The run directory also
contains the provider prompts, responses, and per-stage status files. The
command `"$work/cli" resume "$work/recipe-run"` resumes an interrupted run.
Run it from the same checkout root.

The localhost suite is the repeatable check for this example. Live-provider
verification is tracked in the conformance plan.
[Conformance evidence](../prds/active/prd-attractor-conformance.md#software-factory-acceptance)

## Record each recipe app milestone

Update the app's user instructions and development notes in each milestone's
commit. A reader should be able to check out the milestone, run the commands,
and see the behavior described in the article.

- Record the Intent compiler revision, app revision or commit link, pipeline
  path, and the requirement that drove the change.
- Show one acceptance check and its original failure or relevant output.
  Include how to rerun it and identify a localhost or live provider run.
- Link the application patch and a short, shareable excerpt of the run
  evidence. For an Intent bug, link the small regression and compiler fix.
- Update the public walkthrough when a setup command, workflow, or feature
  changes.

The fixture above supplies the first reproducible example for the article.
The app plan covers the separate repository, multi-file factory work, and
household milestones. [Shared recipe book plan](../prds/research/prd-shared-recipe-book.md)

The multi-file factory test changes both the Intent permission rule and the Go
HTTP handler in a fresh checkout. It carries the editor's failed HTTP check
into revision and verifies that the original checkout's pending edits stay
intact. The same verifier accepts a local proposal when working without model
credentials. [Multi-file workflow](../examples/attractor/README.md#multi-file-repository-workflow)

Declare the tests and design notes a fresh agent needs in `context_paths`
and place implementation files in `allowed_paths`. Attractor snapshots
the context along with the target's committed sources. It loads the Intent
language guide before planning when the patch scope includes Intent files.
