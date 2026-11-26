"""Trusted stage commands for the recipe permission factory fixture."""

from contextlib import contextmanager
import difflib
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

HERE = Path(__file__).resolve().parent
INTENTC = HERE.parents[2] / "intentc"
FIXTURE = HERE / "testdata" / "recipes"
SOURCE_FILES = ("go.mod", "policy.intent", "recipe.go", "recipe_test.go")
BASELINE_RETURN = '    return role == "owner";\n'
EXPRESSION = re.compile(r'(?:role|==|!=|and|or|not|true|false|"(?:owner|editor|viewer)"|[() \t])+')

def save(path, text):
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as temporary:
        try:
            temporary.write(text)
            temporary.flush()
            os.fsync(temporary.fileno())
            os.replace(temporary.name, path)
        finally:
            Path(temporary.name).unlink(missing_ok=True)

def read(path):
    return path.read_text(encoding="utf-8")

def prepare(stage):
    for name in SOURCE_FILES:
        save(stage / name, read(FIXTURE / name))
    save(stage / "requirement.md", read(HERE / "requirement.md"))

def candidate_policy(base, response):
    expression = response.strip()
    if len(expression) > 256 or not EXPRESSION.fullmatch(expression):
        raise ValueError("expected one Boolean expression over the recipe roles")
    if base.count(BASELINE_RETURN) != 1:
        raise ValueError("the baseline must have exactly one editable policy expression")
    return base.replace(BASELINE_RETURN, f"    return {expression};\n")

@contextmanager
def verification(stage, producer, accepted_sources):
    if producer not in accepted_sources:
        raise ValueError("unexpected proposal stage")
    patch_file = stage / "candidate.patch"
    patch_file.unlink(missing_ok=True)
    evidence = []
    try:
        yield patch_file, evidence
        evidence.append("\nVerification passed.\n")
    except (ValueError, OSError, subprocess.TimeoutExpired) as error:
        evidence.append(f"\nVerification failed: {error}\n")
        raise
    finally:
        output = "".join(evidence)
        save(stage / "check-full.log", output)
        tail = output.encode()[-56 * 1024:].decode(errors="ignore")
        save(stage / "check.log", tail if tail == output else f"[Full output is in check-full.log]\n{tail}")


def verify(stage, producer):
    baseline = stage.parent / "prepare"
    with verification(stage, producer, {"generate", "revise"}) as (patch_file, evidence):
        base = read(baseline / "policy.intent")
        candidate = candidate_policy(base, read(stage.parent / producer / "response.md"))
        with tempfile.TemporaryDirectory(prefix="candidate-", dir=stage) as temp:
            work = Path(temp)
            for name in SOURCE_FILES:
                shutil.copyfile(baseline / name, work / name)
            save(work / "policy.intent", candidate)
            checks = (
                ("Intent build", [str(INTENTC), "build", "policy.intent"]),
                ("Recipe API and persistence tests", ["go", "test", "-count=1", "-v", "./..."]),
            )
            for label, command in checks:
                evidence.append(f"=== {label} ===\n")
                result = subprocess.run(
                    command, cwd=work, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                    encoding="utf-8", errors="replace", timeout=50, check=False,
                )
                evidence.append(result.stdout)
                if result.returncode:
                    raise ValueError(f"{label} failed with exit code {result.returncode}")
        patch = "".join(difflib.unified_diff(
            base.splitlines(keepends=True), candidate.splitlines(keepends=True),
            "a/policy.intent", "b/policy.intent",
        ))
        if not patch:
            raise ValueError("the candidate produced an empty patch")
        save(patch_file, patch)

def package(stage):
    for name in ("recheck", "verify"):
        check = stage.parent / name
        if not (check / "status.json").is_file():
            continue
        if json.loads(read(check / "status.json"))["outcome"] != "success":
            continue
        patch = read(check / "candidate.patch")
        save(stage / "candidate.patch", patch)
        save(stage / "check.log", read(check / "check.log"))
        save(stage / "manifest.json", json.dumps({
            "verified_stage": name,
            "sha256": hashlib.sha256(patch.encode()).hexdigest(),
        }) + "\n")
        return
    raise ValueError("no successfully verified patch")

def record_decision(stage, approved):
    expected = "[A] Approve" if approved else "[R] Reject"
    gate = json.loads(read(stage.parent / "approval" / "status.json"))
    if gate["outcome"] != "success" or gate["preferred_label"] != expected:
        raise ValueError("the approval stage did not record the expected choice")
    packaged = stage.parent / "package"
    patch = read(packaged / "candidate.patch")
    manifest = json.loads(read(packaged / "manifest.json"))
    if hashlib.sha256(patch.encode()).hexdigest() != manifest["sha256"]:
        raise ValueError("the packaged patch changed after verification")
    if approved:
        save(stage / "candidate.patch", patch)
    save(stage / "decision.json", json.dumps({"approved": approved, **manifest}) + "\n")
    if not approved:
        raise ValueError("patch rejected by human reviewer")

def dispatch(stage, prepare_stage, verify_stage):
    match sys.argv[1:]:
        case ["prepare"]:
            prepare_stage(stage)
        case ["verify", producer]:
            verify_stage(stage, producer)
        case ["package"]:
            package(stage)
        case ["release"]:
            record_decision(stage, True)
        case ["decline"]:
            record_decision(stage, False)
        case _:
            raise ValueError("unknown stage command")

def run_stages(prepare_stage, verify_stage):
    try:
        dispatch(Path(os.environ["ATTRACTOR_STAGE_DIR"]), prepare_stage, verify_stage)
    except (KeyError, ValueError, OSError, subprocess.TimeoutExpired) as error:
        sys.exit(str(error))


if __name__ == "__main__":
    run_stages(prepare, verify)
