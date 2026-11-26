"""Exercise the real factory graph with deterministic provider answers."""

import json
from pathlib import Path
import shutil
import subprocess
import time

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
DOT = HERE / "recipe-permissions.dot"
CORRECT = 'role == "owner" or role == "editor"'
OWNER_ONLY = 'role == "owner"'

def provider_answer(path, prompt):
    # These checks make handoff observable at the provider boundary.
    if prompt.startswith("Plan the smallest"):
        assert "--- Artifact: prepare/requirement.md ---" in prompt
        assert "HTTP 403" in prompt and "can_edit_recipe" in prompt
        return "Allow owner and editor saves. Preserve read access and viewer denial."
    if prompt.startswith("Implement the plan"):
        assert "--- Artifact: plan/response.md ---" in prompt
        assert "Allow owner and editor saves." in prompt
        return CORRECT if path == "/factory-pass" else OWNER_ONLY
    if prompt.startswith("Revise the failed"):
        assert "--- Artifact: verify/check.log ---" in prompt
        assert "HTTP status = 403, want 204" in prompt
        assert OWNER_ONLY in prompt
        return OWNER_ONLY if path == "/factory-failed" else CORRECT
    if prompt.startswith("Review the actual"):
        assert "--- Artifact: package/candidate.patch ---" in prompt
        assert f"+    return {CORRECT};" in prompt
        assert "Verification passed." in prompt
        return "The API tests confirm viewer denial and editor persistence."
    raise AssertionError(f"unexpected factory prompt: {prompt[:80]}")

def test_factory(cli, work, base_env, provider_url):
    def run_env(scenario):
        return dict(base_env, LLM_API_URL=provider_url + scenario)

    approved = work / "factory-approved"
    with (work / "factory-output.log").open("w+") as stream:
        child = subprocess.Popen(
            [cli, "run", DOT, approved], cwd=ROOT, env=run_env("/factory-revise"),
            stdin=subprocess.PIPE, stdout=stream, stderr=stream,
        )
        try:
            deadline = time.monotonic() + 100
            while child.poll() is None and time.monotonic() < deadline:
                if "Release this verified patch?" in (work / "factory-output.log").read_text():
                    break
                time.sleep(0.05)
            output = (work / "factory-output.log").read_text()
            assert "Release this verified patch?" in output and child.poll() is None, output
            assert "The API tests confirm viewer denial and editor persistence." in output, output
            assert "HTTP status = 403, want 204" in read(approved / "verify" / "check.log")
            assert state(approved)["current_node"] == "approval"
            assert not (approved / "release" / "candidate.patch").exists()
            child.kill()
            child.communicate(timeout=10)
        finally:
            if child.poll() is None:
                child.kill()
                child.communicate(timeout=10)

    resumed = subprocess.run(
        [cli, "resume", approved], cwd=ROOT, env=run_env("/factory-revise"),
        input="a\n", text=True, capture_output=True, timeout=15,
    )
    assert resumed.returncode == 0, resumed
    assert "stage_started: review" not in resumed.stderr, resumed
    assert state(approved)["status"] == "success"
    decision = json.loads(read(approved / "release" / "decision.json"))
    assert decision["approved"] is True and decision["verified_stage"] == "recheck", decision
    patch = approved / "release" / "candidate.patch"
    assert f"+    return {CORRECT};" in read(patch)
    patch_check = work / "factory-patch-check"
    shutil.copytree(HERE / "testdata" / "recipes", patch_check)
    subprocess.run(["git", "apply", "--check", patch], cwd=patch_check, check=True)

    rejected = work / "factory-rejected"
    result = subprocess.run(
        [cli, "run", DOT, rejected], cwd=ROOT, env=run_env("/factory-pass"),
        input="r\n", text=True, capture_output=True, timeout=100,
    )
    assert result.returncode == 1 and "patch rejected" in result.stdout, result
    assert not (rejected / "revise").exists()
    assert json.loads(read(rejected / "declined" / "decision.json"))["approved"] is False

    failed = work / "factory-failed"
    result = subprocess.run(
        [cli, "run", DOT, failed], cwd=ROOT, env=run_env("/factory-failed"),
        input="", text=True, capture_output=True, timeout=100,
    )
    assert result.returncode == 1 and state(failed)["current_node"] == "recheck", result
    assert "Verification failed" in read(failed / "recheck" / "check.log")
    assert not (failed / "approval").exists()
    for blocked in (rejected, failed):
        assert not (blocked / "release" / "candidate.patch").exists()
    print("Factory verified a revised recipe policy patch, resumed approval, and withheld rejected or failing changes.")

def state(run):
    return json.loads(read(run / "checkpoint.json"))

def read(path):
    return path.read_text(encoding="utf-8")
