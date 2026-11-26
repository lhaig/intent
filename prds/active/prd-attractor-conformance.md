# Complete the Attractor pipeline runner in Intent

The native CLI runs CI failure triage on Intent itself. Use the [Attractor pipeline specification at `fb57a55`](https://github.com/strongdm/attractor/blob/fb57a55ed97372a27ac90102f436947e29f48426/attractor-spec.md) to evaluate conformance. The [CLI guide](../../examples/attractor/README.md) includes build commands and fixtures.

| Specification | Implementation and evidence |
| --- | --- |
| 11.1 DOT parsing | Intent tests and native fixtures cover chained edges, graph attributes, multiline attributes, implicit nodes, scoped defaults, subgraph classes, and comments. |
| 11.2 Validation | The native CLI reports rule IDs, severity, and node or edge names. Smoke tests include missing entry and exit nodes, malformed conditions, and reachability. Sections 7.2 and 11.12 assign conflicting severity to orphans. The CLI uses the error severity in Section 7.2. |
| 11.3–11.4 Execution and goal gates | Native fixtures cover successful and failed runs, recovery through a failure edge, goal gate rejection and acceptance, and a pipeline with ten work stages. |
| 11.5 Retries | Presets bound the delay and support jitter. Localhost tests cover a rate limit followed by a successful retry, an authentication failure with zero retries, and recovery from a forced stop during a scheduled retry. Permanent failures route immediately following Sections 3.5 and 3.7. |
| 11.6 Built-in and registered handlers | The native CLI runs codergen, terminal human choices, tools, and parallel fan-out and fan-in. Parallel branches execute sequentially and use isolated context. A custom command handler can write a status file with context updates for routing. A supervisor fixture exercises child checkpoints and telemetry. |
| 11.7 State and artifacts | The checkpoint stores the next node, completed nodes, outcomes, context, and retry counters. Localhost tests kill a run mid-stage, reject concurrent resume, and check prompt, response, and outcome files. Restart edges create a fresh checkpoint with clean context. |
| 11.8 Human interaction | The question and answer API supports multiple choice, yes/no, freeform, and confirmation. Intent tests cover automatic, queued, and callback answers. CLI tests cover terminal choices, EOF, and a timeout default. |
| 11.9–11.10 Conditions and stylesheets | Intent tests cover exact and unequal comparisons, conjunctions, quoted delimiters, missing context values, model selectors, and override precedence. |
| 11.11 Graph transforms | Goal expansion and stylesheet application occur before validation. An Intent API applies registered transform names in order through a typed graph callback. |
| 11.12–11.13 End-to-end checks | The native runner produced a CI summary from an actual Intent regression log. The provider smoke fixture checks plan, implement, review, the implementation goal gate, and artifacts using a localhost provider. The hosted CI job and live provider run remain unverified. |

The native runner uses an OpenAI-compatible chat completion adapter. Full
conversation fidelity, manager steering, and an HTTP server are separate
extensions. A restart or an interrupted fan-out can rerun work whose transition
has yet to be checkpointed.

The application exposed two compiler bugs fixed in this work. Generic call
lookahead in the self-hosted parser crossed comparison expressions, and
cross-module closure calls and lambda types were emitted with incorrect names.
The JavaScript backend's handling of the Result propagation operator still
needs a separate fix. Cross-target tests use explicit Result handling where
needed.

## Software factory acceptance

Attractor runs in the development toolchain. The software factory is ready when it can take a requirement through to a verified patch and a recorded review decision against an existing application fixture.

- Resolve declared inputs from completed stages inside a saved run. Record the exact prompt passed to the model and show the relevant evidence at the approval gate.
- Snapshot explicitly selected read-only repository context alongside the editable files. Include the Intent language guide before planning when the scope contains Intent source. Verify that the provider receives the context and that the factory rejects proposals targeting protected files.
- Use recipe editing permissions as the worked example. The factory generates an Intent policy change, compiles it, and runs independent API tests against a persistent recipe record. A first failing attempt must hand its diagnostics to a revision stage.
- Package the verified change as a patch. Human approval releases the patch into the run directory. Rejection keeps the verification and review evidence for inspection.
- Exercise approval, rejection, failed revision, and interruption at the review gate with a localhost provider. Reuse the existing native runner and tool handlers. Keep the standalone recipe app on the application backlog.

The localhost acceptance run supplied an owner-only proposal which failed the
editor API test. Revision received the failure log, added editor access, and
passed the API and persistence tests. The run resumed at approval and produced a
patch that passed `git apply --check`. Separate runs recorded rejection and
blocked a still-failing revision. CI is configured to run this suite with the
localhost provider.
