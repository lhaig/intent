#!/usr/bin/env bash
set -euo pipefail

ROOT=$(cd "$(dirname "$0")/../.." && pwd)
ATTRACTOR="$ROOT/examples/attractor"
WORK=$(mktemp -d "${TMPDIR:-/tmp}/intent-attractor.XXXXXX")
trap 'rm -rf "$WORK"' EXIT

cd "$WORK"
"$ROOT/intentc" build "$ATTRACTOR/cli.intent"
./cli validate "$ATTRACTOR/fixtures/linear.dot"
./cli run "$ATTRACTOR/fixtures/linear.dot"

cat >invalid-condition.dot <<'EOF'
digraph {
    start -> work [condition="context.status="];
    work -> end [condition="outcome==success"];
}
EOF
if ./cli validate invalid-condition.dot >lint.log 2>&1; then
    echo 'Expected malformed edge conditions to invalidate the graph' >&2
    exit 1
fi
grep -q 'error \[condition_syntax\] Invalid condition on start -> work' lint.log
grep -q 'error \[condition_syntax\] Invalid condition on work -> end' lint.log
grep -q 'warning \[prompt_on_llm_nodes\] work:' lint.log

printf '%s\n' 'digraph { work [type=conditional]; work -> end; }' >missing-start.dot
printf '%s\n' 'digraph { work [type=conditional]; start -> work; }' >missing-exit.dot
printf '%s\n' 'digraph { orphan [type=conditional]; start -> end; }' >orphan.dot
for invalid in missing-start missing-exit orphan; do
    if ./cli validate "$invalid.dot" >"$invalid.log" 2>&1; then
        echo "Expected $invalid.dot to fail validation" >&2
        exit 1
    fi
done
grep -q 'error \[start_node\]' missing-start.log
grep -q 'error \[terminal_node\]' missing-exit.log
grep -q 'error \[reachability\]' orphan.log

{
    echo 'digraph LongRun {'
    for stage in {1..10}; do
        echo "stage_$stage [type=conditional];"
    done
    echo 'start -> stage_1 -> stage_2 -> stage_3 -> stage_4 -> stage_5 ->'
    echo 'stage_6 -> stage_7 -> stage_8 -> stage_9 -> stage_10 -> end; }'
} >long-run.dot
./cli run long-run.dot >long-run.log 2>&1
grep -q 'stage_finished: stage_10 success' long-run.log

cat >invalid-artifact.dot <<'EOF'
digraph {
    prepare [shape=parallelogram, tool_command="ln -s ../checkpoint.json \"$ATTRACTOR_STAGE_DIR/unsafe.log\""];
    read [prompt="Inspect", input_artifacts="prepare/unsafe.log"];
    start -> prepare -> read -> end;
}
EOF
if ./cli run invalid-artifact.dot >missing-run.log 2>&1; then
    echo 'Expected declared input artifacts to require a saved run' >&2
    exit 1
fi
grep -q 'pipeline artifact inputs require a run directory' missing-run.log
if ./cli run invalid-artifact.dot artifact-run >unsafe.log 2>&1; then
    echo 'Expected symlinked input artifacts to fail the stage' >&2
    exit 1
fi
grep -q 'artifact must be a regular file' unsafe.log
grep -q '"status":"failed"' artifact-run/checkpoint.json

cat >future-artifact.dot <<'EOF'
digraph {
    inspect [prompt="Inspect", input_artifacts="prepare/output.md"];
    prepare [type=conditional];
    start -> inspect -> prepare -> end;
}
EOF
if ./cli run future-artifact.dot future-run >future.log 2>&1; then
    echo 'Expected a stage to reject artifacts from a future stage' >&2
    exit 1
fi
grep -q 'artifact stage has not completed: prepare' future.log
test ! -e future-run/prepare

if ./cli run "$ATTRACTOR/fixtures/unhandled-failure.dot" >failure.log 2>&1; then
    echo "Expected the unhandled stage failure to exit nonzero" >&2
    exit 1
fi
grep -q 'stage triage failed: codergen handler requires a prompt' failure.log

./cli run "$ATTRACTOR/fixtures/recovered-failure.dot" >recovery.log 2>&1
grep -q 'stage_finished: recover success' recovery.log

if ./cli run "$ATTRACTOR/fixtures/unsatisfied-gate.dot" >gate.log 2>&1; then
    echo "Expected the failed goal gate to block pipeline completion" >&2
    exit 1
fi
grep -q 'goal gate unsatisfied: triage' gate.log

printf 'r\n' | ./cli run "$ATTRACTOR/fixtures/human-choice.dot" human-run >human.log 2>&1
grep -q 'human_input_requested: approval' human.log
grep -q 'stage_finished: revise success' human.log
if grep -q 'stage_started: publish' human.log; then
    echo 'Expected the selected branch to be the only branch executed' >&2
    exit 1
fi
grep -q '"human.gate.selected":"r"' human-run/checkpoint.json

if ./cli run "$ATTRACTOR/fixtures/human-choice.dot" </dev/null >skipped.log 2>&1; then
    echo 'Expected an unanswered human gate to fail' >&2
    exit 1
fi
grep -q 'human skipped interaction' skipped.log

cat >timed-choice.dot <<'EOF'
digraph {
    approval [shape=hexagon, timeout=20ms, human.default_choice=revise];
    publish [type=conditional];
    revise [type=conditional];
    start -> approval;
    approval -> publish [label="[P] Publish"];
    approval -> revise [label="[R] Revise"];
    publish -> end;
    revise -> end;
}
EOF
sleep 0.25 | ./cli run timed-choice.dot default-run >default.log 2>&1
grep -q 'human_input_timed_out: approval' default.log
grep -q 'stage_finished: revise success' default.log
grep -q '"human.gate.selected":"r"' default-run/checkpoint.json

./cli run "$ATTRACTOR/fixtures/tool-output.dot" tool-run >tool.log 2>&1
grep -q 'stage_finished: verify success' tool.log
grep -q '"tool.output":"triaged"' tool-run/checkpoint.json

./cli run "$ATTRACTOR/fixtures/parallel.dot" parallel-run >parallel.log 2>&1
grep -q 'stage_finished: fanout partial_success' parallel.log
grep -q 'stage_finished: verify success' parallel.log
grep -q '"parallel.fan_in.best_id":"branch_a"' parallel-run/checkpoint.json
grep -q '"outcome":"fail"' parallel-run/fanout/branches/branch_fail/branch_fail/status.json
grep -q '"outcome":"success"' parallel-run/join/status.json

sed -e 's/shape=component/shape=component, join_policy=first_success/' \
    -e 's/best_id=branch_a/best_id=branch_z/' "$ATTRACTOR/fixtures/parallel.dot" >first-success.dot
./cli run first-success.dot first-success-run >first-success.log 2>&1
grep -q 'stage_finished: fanout success' first-success.log
grep -q 'stage_finished: verify success' first-success.log
test ! -e first-success-run/fanout/branches/branch_a

./cli validate "$ATTRACTOR/fixtures/custom-handler.dot" >custom-lint.log 2>&1
test "$(cat custom-lint.log)" = "ok"
./cli run "$ATTRACTOR/fixtures/custom-handler.dot" custom-run >custom.log 2>&1
grep -q 'stage_finished: verify success' custom.log
grep -q '"review.ready":"true"' custom-run/review/status.json

./cli run "$ATTRACTOR/fixtures/restart.dot" restarted >restart.log 2>&1
grep -q 'pipeline_restarted: check' restart.log
grep -q 'stage_finished: clean success' restart.log
grep -q '"status":"restarting"' restarted/checkpoint.json
grep -q '"completed_nodes":\["check","clean"\]' restarted/.restart/checkpoint.json
test "$(./cli status restarted)" = 'success at end'
./cli resume restarted >restart-resume.log 2>&1
if grep -q 'stage_started:' restart-resume.log; then
    echo 'Expected resume to leave the completed restart chain intact' >&2
    exit 1
fi

cp "$ATTRACTOR/fixtures/managed-child.dot" child.dot
./cli run "$ATTRACTOR/fixtures/manager.dot" parent-run >manager.log 2>&1
grep -q 'stage_finished: verify success' manager.log
grep -q '"status":"success"' parent-run/manager/child/checkpoint.json
grep -q '"stack.child.completed_nodes":"2"' parent-run/checkpoint.json

if ./cli run "$ATTRACTOR/fixtures/tool-timeout.dot" >timeout.log 2>&1; then
    echo 'Expected the tool timeout to fail the stage' >&2
    exit 1
fi
grep -q 'tool timed out after 20 ms' timeout.log
sleep 0.35
test ! -e timed-out.txt

./cli run "$ATTRACTOR/fixtures/linear.dot" saved
test "$(./cli status saved)" = 'success at done'
./cli resume saved
if ./cli run "$ATTRACTOR/fixtures/linear.dot" saved >existing.log 2>&1; then
    echo "Expected an existing run to require resume" >&2
    exit 1
fi
grep -q 'already contains a checkpoint' existing.log

mkdir failing-go-test
cat >failing-go-test/go.mod <<'EOF'
module example.com/attractor-triage-fixture

go 1.26
EOF
cat >failing-go-test/fixture_test.go <<'EOF'
package fixture

import "testing"

func TestIncorrectResult(t *testing.T) {
	t.Fatal("fixture failure")
}
EOF
if (cd failing-go-test && go test ./...) >test.log 2>&1; then
    echo "Expected the Go fixture to fail" >&2
    exit 1
fi
./cli run "$ATTRACTOR/fixtures/ci-triage.dot" triage-run >triage.log 2>&1
grep -q 'stage_finished: review success' triage.log
grep -q 'Named test failures: 1' triage.md
grep -q 'TestIncorrectResult' triage.md

if [ "${1:-}" = "--interruption" ]; then
    python3 -B "$ATTRACTOR/interruption-test.py" ./cli
fi

echo "Attractor CLI smoke checks passed"
