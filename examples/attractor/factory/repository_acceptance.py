"""Exercise multi-file proposals, scope checks, test evidence, and approval."""

import json
from pathlib import Path
import shutil
import subprocess

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
FIXTURE = HERE / "testdata" / "recipes"
PIPELINE = HERE / "repository.dot"
EDITOR_TEST = "HTTP status = 403, want 204"
CORRECT = 'return role == "owner" or role == "editor";'


def candidate_files():
    policy = (FIXTURE / "policy.intent").read_text()
    handler = (FIXTURE / "recipe.go").read_text().replace(
        'operation := "read"', 'w.Header().Set("X-Recipe-Version", "1")\n\t\toperation := "read"'
    )
    return {"recipe.go": handler, "policy.intent": policy.replace('return role == "owner";', CORRECT)}


def provider_answer(scenario, prompt):
    proposal = {"files": candidate_files()}
    if prompt.startswith("Plan the smallest"):
        assert "Recipe version header" in prompt
        assert "--- policy.intent ---" in prompt and "--- recipe.go ---" in prompt
        assert "working tree sentinel" not in prompt
        return "Update the edit policy and add the required recipe header."
    if prompt.startswith("Implement the plan"):
        assert "Update the edit policy" in prompt
        if scenario == "/repository-scope":
            proposal["files"]["recipe_test.go"] = "package recipes\n"
        elif scenario == "/repository-revise":
            proposal["files"]["policy.intent"] = (FIXTURE / "policy.intent").read_text()
        elif scenario == "/repository-failed":
            del proposal["files"]["policy.intent"]
        return json.dumps(proposal)
    if prompt.startswith("Revise the proposal"):
        assert EDITOR_TEST in prompt or "undeclared path: recipe_test.go" in prompt
        if scenario == "/repository-failed":
            del proposal["files"]["policy.intent"]
        if scenario == "/repository-scope":
            proposal["files"]["../outside.go"] = "package recipes\n"
        return json.dumps(proposal)
    if prompt.startswith("Review the patch"):
        assert "diff --git a/recipe.go b/recipe.go" in prompt
        assert "diff --git a/policy.intent b/policy.intent" in prompt
        assert "Verification passed." in prompt
        return "Both files changed and the independent HTTP checks passed."
    raise AssertionError(f"unexpected repository prompt: {prompt[:80]}")


def test_repository_factory(cli, work, base_env, url):
    target = work / "repository-original"
    shutil.copytree(FIXTURE, target)
    test = target / "recipe_test.go"
    original = test.read_text().replace(
        "if reply.Code != tc.status {",
        'if reply.Header().Get("X-Recipe-Version") != "1" { t.Error("Recipe version header is missing") }\n\t\t\tif reply.Code != tc.status {',
    )
    test.write_text(original)
    subprocess.run(["git", "init", "-q", str(target)], check=True)
    subprocess.run(["git", "add", "."], cwd=target, check=True)
    subprocess.run(
        ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-qm", "fixture"],
        cwd=target, check=True,
    )
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=target, text=True)
    (target / "recipe.go").write_text("// working tree sentinel\n" + (target / "recipe.go").read_text())
    dirty = subprocess.check_output(["git", "diff"], cwd=target)
    requirement = work / "repository-requirement.md"
    requirement.write_text("Allow editors to save and add the Recipe version header.\n")
    spec = work / "repository.json"
    spec.write_text(json.dumps({
        "repository": str(target),
        "requirement_file": str(requirement),
        "allowed_paths": ["policy.intent", "recipe.go"],
        "checks": [["{intentc}", "build", "policy.intent"], ["go", "test", "-count=1", "-v", "./..."]],
    }))

    for name, answer, exit_code in (("revise", "a", 0), ("reject", "r", 1), ("failed", "", 1), ("scope", "", 1)):
        saved_run = work / f"repository-{name}"
        result = subprocess.run(
            [cli, "run", PIPELINE, saved_run],
            cwd=ROOT,
            env=dict(base_env, ATTRACTOR_FACTORY_SPEC=str(spec), LLM_API_URL=f"{url}/repository-{name}"),
            input=answer + "\n", text=True, capture_output=True, timeout=150,
        )
        assert result.returncode == exit_code, result
        released = saved_run / "release" / "candidate.patch"
        if exit_code == 0:
            assert EDITOR_TEST in (saved_run / "verify" / "check.log").read_text()
            assert "Verification passed." in (saved_run / "recheck" / "check.log").read_text()
            assert released.read_text().count("diff --git") == 2
            snapshot = saved_run / "prepare" / "repository"
            subprocess.run(["git", "apply", "--check", str(released)], cwd=snapshot, check=True)
            assert "Both files changed" in result.stderr
        else:
            assert not released.exists(), name
        if name == "reject":
            assert "patch rejected by human reviewer" in result.stdout
        if name == "scope":
            assert "undeclared path: recipe_test.go" in (saved_run / "verify" / "check.log").read_text()
            assert "invalid edit path" in (saved_run / "recheck" / "check.log").read_text()
    assert subprocess.check_output(["git", "diff"], cwd=target) == dirty
    assert subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=target, text=True) == head
    assert test.read_text() == original
    local_proposal = work / "repository-proposal.json"
    local_proposal.write_text(json.dumps({"files": candidate_files()}))
    spec.write_text(json.dumps({**json.loads(spec.read_text()), "proposal_file": str(local_proposal)}))
    local_run = work / "repository-local"
    subprocess.run(
        [cli, "run", HERE / "repository-local.dot", local_run],
        cwd=ROOT, env=dict(base_env, ATTRACTOR_FACTORY_SPEC=str(spec)),
        input="a\n", text=True, capture_output=True, check=True, timeout=150,
    )
    assert (local_run / "release" / "candidate.patch").read_text().count("diff --git") == 2
    assert subprocess.check_output(["git", "diff"], cwd=target) == dirty
    print("Repository factory verified a two-file patch in an isolated checkout and withheld failed, rejected, and out-of-scope proposals.")
