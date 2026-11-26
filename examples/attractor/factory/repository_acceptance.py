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
ARCHITECTURE = "A recipe belongs to one cookbook."
# Exercise the aggregate prompt limit with separate, individually bounded artifacts.
SOURCE_PADDING = "// Baseline text for the combined prompt test.\n" * 960


def candidate_files():
    policy = (FIXTURE / "policy.intent").read_text()
    handler = (FIXTURE / "recipe.go").read_text().replace(
        'operation := "read"', 'w.Header().Set("X-Recipe-Version", "1")\n\t\toperation := "read"'
    )
    return {"recipe.go": handler + SOURCE_PADDING, "policy.intent": policy.replace('return role == "owner";', CORRECT)}


def provider_answer(scenario, prompt):
    proposal = {"files": candidate_files()}
    assert "--- Artifact: prepare/intent-guide.md ---" in prompt
    assert "# Intent Language -- Agent Instructions" in prompt
    assert "Read-only context at revision" in prompt
    assert "--- recipe_test.go ---" in prompt and "--- architecture.md ---" in prompt
    assert ARCHITECTURE in prompt and "working tree sentinel" not in prompt
    if prompt.startswith("Plan the smallest"):
        assert "Recipe version header" in prompt
        assert "--- policy.intent ---" in prompt and "--- recipe.go ---" in prompt
        assert len(prompt) > 131072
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
        assert EDITOR_TEST in prompt or "read-only context path: recipe_test.go" in prompt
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
    handler = target / "recipe.go"
    handler.write_text(handler.read_text() + SOURCE_PADDING)
    (target / "architecture.md").write_text((ARCHITECTURE + "\n") * 1470)
    (target / "linked-context.md").symlink_to("architecture.md")
    subprocess.run(["git", "init", "-q", str(target)], check=True)
    subprocess.run(["git", "add", "."], cwd=target, check=True)
    subprocess.run(
        ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "commit", "-qm", "fixture"],
        cwd=target, check=True,
    )
    head = subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=target, text=True)
    handler.write_text("// working tree sentinel\n" + handler.read_text())
    pending_test = original + "\n// working tree sentinel\n"
    test.write_text(pending_test)
    dirty = subprocess.check_output(["git", "diff"], cwd=target)
    requirement = work / "repository-requirement.md"
    requirement.write_text("Allow editors to save and add the Recipe version header.\n")
    spec = work / "repository.json"
    config = {
        "repository": str(target),
        "requirement_file": str(requirement),
        "allowed_paths": ["policy.intent", "recipe.go"],
        "context_paths": ["architecture.md", "recipe_test.go"],
        "checks": [["{intentc}", "build", "policy.intent"], ["go", "test", "-count=1", "-v", "./..."]],
    }
    spec.write_text(json.dumps(config))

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
            assert "read-only context path: recipe_test.go" in (saved_run / "verify" / "check.log").read_text()
            assert "invalid edit path" in (saved_run / "recheck" / "check.log").read_text()
    assert subprocess.check_output(["git", "diff"], cwd=target) == dirty
    assert subprocess.check_output(["git", "rev-parse", "HEAD"], cwd=target, text=True) == head
    assert test.read_text() == pending_test
    local_proposal = work / "repository-proposal.json"
    local_proposal.write_text(json.dumps({"files": candidate_files()}))
    config.update(proposal_file=str(local_proposal), include_intent_guide=False)
    local_run = work / "repository-local"
    def run_local(run_dir, settings):
        spec.write_text(json.dumps(settings))
        return subprocess.run(
            [cli, "run", HERE / "repository-local.dot", run_dir],
            cwd=ROOT, env=dict(base_env, ATTRACTOR_FACTORY_SPEC=str(spec)),
            input="a\n", text=True, capture_output=True, timeout=150,
        )

    result = run_local(local_run, config)
    assert result.returncode == 0, result
    assert (local_run / "prepare" / "intent-guide.md").read_text() == ""
    assert (local_run / "release" / "candidate.patch").read_text().count("diff --git") == 2
    for i, (override, message) in enumerate((
        ({"context_paths": ["policy.intent"]}, "context_paths must be disjoint"),
        ({"context_paths": ["recipe_test.go", "recipe_test.go"]}, "context_paths contains duplicates"),
        ({"context_paths": ["missing.md"]}, "context path is missing"),
        ({"context_paths": ["../outside.md"]}, "invalid edit path"),
        ({"context_paths": ["linked-context.md"]}, "symlink in edit path"),
        ({"include_intent_guide": "yes"}, "include_intent_guide must be a boolean"),
    )):
        result = run_local(work / f"invalid-context-{i}", {**config, **override})
        assert result.returncode == 1 and message in result.stdout + result.stderr, result
    assert subprocess.check_output(["git", "diff"], cwd=target) == dirty
    print("Repository factory supplied the Intent guide and committed context, verified an isolated patch, and rejected changes to protected files.")
