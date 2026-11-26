"""Trusted tool stages for the file-edit factory pipeline."""

import json
import os
from pathlib import Path, PurePosixPath
import shlex
import stat
import subprocess
import tempfile

from factory import INTENTC, read, run_stages, save, verification

GIT = ("git", "-c", "core.hooksPath=/dev/null", "-c", "core.autocrlf=false")


def run(command, cwd=None, timeout=120, evidence=None):
    environment = dict(os.environ)
    environment.pop("LLM_API_KEY", None)
    if command[0] == "git":
        environment = {key: value for key, value in environment.items() if not key.startswith("GIT_")}
    result = subprocess.run(
        command,
        cwd=cwd,
        env=environment,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        encoding="utf-8",
        errors="replace",
        timeout=timeout,
        check=False,
    )
    if evidence is not None:
        evidence.extend((f"$ {shlex.join(command)}\n", result.stdout, result.stderr))
    if result.returncode:
        detail = f": {result.stderr.strip()}" if evidence is None else ""
        raise ValueError(f"{command[0]} exited with status {result.returncode}{detail}")
    return result.stdout


def relative_file(name):
    if not isinstance(name, str) or not name or "\\" in name:
        raise ValueError("expected a repository-relative file path")
    path = PurePosixPath(name)
    if not path.parts or path.is_absolute() or path.as_posix() != name or any(
        part.lower() in {"..", ".git"} for part in path.parts
    ):
        raise ValueError(f"invalid edit path: {name}")
    return path


def working_file(root, name):
    relative = relative_file(name)
    target = root
    for part in relative.parts:
        target = target / part
        if target.is_symlink():
            raise ValueError(f"symlink in edit path: {name}")
    if target.exists() and not target.is_file():
        raise ValueError(f"edit path is not a regular file: {name}")
    return target


def declared_paths(spec):
    paths = spec["allowed_paths"]
    if not isinstance(paths, list) or not paths:
        raise ValueError("spec needs a nonempty allowed_paths list")
    files = {relative_file(path).as_posix() for path in paths}
    if len(files) != len(paths):
        raise ValueError("allowed_paths contains duplicates")
    return files


def fixed_checks(spec):
    checks = spec["checks"]
    if not isinstance(checks, list) or not checks:
        raise ValueError("spec needs one or more fixed checks")
    for check in checks:
        if not isinstance(check, list) or not check or not all(
            isinstance(argument, str) and argument for argument in check
        ):
            raise ValueError("check must be a list of nonempty arguments")
    return checks


def checkout(source, revision, destination):
    run([*GIT, "clone", "--quiet", "--no-local", "--no-checkout", "--", str(source), str(destination)])
    run([*GIT, "checkout", "--quiet", "--detach", revision], cwd=destination)
    # A proposal and its test commands operate on their own copy of the Git data.
    run([*GIT, "remote", "remove", "origin"], cwd=destination)


def prepare(stage):
    snapshot = stage / "repository"
    if (stage / "spec.json").is_file():
        return
    spec_file = Path(os.environ["ATTRACTOR_FACTORY_SPEC"]).resolve(strict=True)
    spec = json.loads(read(spec_file))
    repository = (spec_file.parent / spec["repository"]).resolve(strict=True)
    requirement = (spec_file.parent / spec["requirement_file"]).resolve(strict=True)
    allowed = declared_paths(spec)
    fixed_checks(spec)
    revision = run([*GIT, "rev-parse", "--verify", "HEAD^{commit}"], cwd=repository).strip()

    if snapshot.exists():
        revision = run([*GIT, "rev-parse", "--verify", "HEAD^{commit}"], cwd=snapshot).strip()
    else:
        with tempfile.TemporaryDirectory(prefix="snapshot-", dir=stage) as temporary:
            checkout_path = Path(temporary) / "repository"
            checkout(repository, revision, checkout_path)
            os.replace(checkout_path, snapshot)

    baseline = [f"Base revision {revision}\n"]
    for name in sorted(allowed):
        source = working_file(snapshot, name)
        contents = read(source) if source.exists() else "(new file)"
        baseline.append(f"\n--- {name} ---\n{contents}\n")
    source_text = "".join(baseline)
    if len(source_text.encode()) > 60 * 1024:
        raise ValueError("baseline exceeds the 60 KiB source excerpt limit")
    save(stage / "baseline.txt", source_text)
    save(stage / "requirement.md", read(requirement))
    if "proposal_file" in spec:
        save(stage / "proposal.json", read((spec_file.parent / spec["proposal_file"]).resolve(strict=True)))
    save(stage / "spec.json", json.dumps({
        "revision": revision,
        "allowed_paths": sorted(allowed),
        "checks": spec["checks"],
    }) + "\n")


def proposal(text, allowed):
    text = text.strip()
    if text.startswith("```json\n") and text.endswith("\n```"):
        text = text[8:-4]
    value = json.loads(text)
    if not isinstance(value, dict) or set(value) != {"files"} or not isinstance(value["files"], dict):
        raise ValueError('proposal must be an object with a "files" mapping')
    edits = value["files"]
    if not edits:
        raise ValueError("proposal contains no edits")
    for name, content in edits.items():
        relative_file(name)
        if name not in allowed:
            raise ValueError(f"proposal tries to edit an undeclared path: {name}")
        if not isinstance(content, str):
            raise ValueError(f"expected complete text contents for {name}")
    return edits


def verify(stage, producer):
    prepared = stage.parent / "prepare"
    with verification(stage, producer, {"generate", "revise", "local"}) as (candidate, evidence):
        spec = json.loads(read(prepared / "spec.json"))
        response = prepared / "proposal.json" if producer == "local" else stage.parent / producer / "response.md"
        edits = proposal(read(response), declared_paths(spec))
        with tempfile.TemporaryDirectory(prefix="proposal-", dir=stage) as temporary:
            work = Path(temporary) / "checkout"
            checkout(prepared / "repository", spec["revision"], work)
            for name, content in sorted(edits.items()):
                path = working_file(work, name)
                path.parent.mkdir(parents=True, exist_ok=True)
                mode = stat.S_IMODE(path.stat().st_mode) if path.exists() else 0o644
                save(path, content)
                path.chmod(mode)
            run([*GIT, "add", "--", *sorted(edits)], cwd=work, evidence=evidence)
            patch = run([*GIT, "diff", "--cached", "--full-index", "--binary"], cwd=work)
            if not patch:
                raise ValueError("proposal did not change the baseline")
            if len(patch.encode()) > 60 * 1024:
                raise ValueError("patch exceeds the 60 KiB review artifact limit")
            for check in fixed_checks(spec):
                command = [str(INTENTC) if arg == "{intentc}" else arg for arg in check]
                run(command, cwd=work, evidence=evidence)
            run([*GIT, "diff", "--exit-code", "--"], cwd=work, evidence=evidence)
            if run([*GIT, "diff", "--cached", "--full-index", "--binary"], cwd=work) != patch:
                raise ValueError("a check changed the staged patch")
            save(candidate, patch)
if __name__ == "__main__":
    run_stages(prepare, verify)
