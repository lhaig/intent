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
TEXT_LIMIT = 60 * 1024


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


def path_set(paths, label):
    if not isinstance(paths, list):
        raise ValueError(f"{label} must be a list")
    files = {relative_file(path).as_posix() for path in paths}
    if len({name.casefold() for name in files}) != len(paths):
        raise ValueError(f"{label} contains duplicates")
    return files


def declared_paths(spec):
    files = path_set(spec["allowed_paths"], "allowed_paths")
    if not files:
        raise ValueError("spec needs a nonempty allowed_paths list")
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


def read_bounded_text(path, description):
    with path.open("rb") as source:
        contents = source.read(TEXT_LIMIT + 1)
    if len(contents) > TEXT_LIMIT:
        raise ValueError(f"{description} exceeds the 60 KiB artifact limit")
    try:
        return contents.decode("utf-8")
    except UnicodeDecodeError as error:
        raise ValueError(f"{description} must be valid UTF-8") from error


def snapshot_excerpt(snapshot, paths, heading, description, *, allow_new=False):
    sections = [heading]
    size = len(heading.encode("utf-8"))
    for name in sorted(paths):
        path = working_file(snapshot, name)
        if path.is_file():
            contents = read_bounded_text(path, name)
        elif allow_new:
            contents = "(new file)"
        else:
            raise ValueError(f"context path is missing from the committed snapshot: {name}")
        section = f"\n--- {name} ---\n{contents}\n"
        size += len(section.encode("utf-8"))
        if size > TEXT_LIMIT:
            raise ValueError(f"{description} exceeds the 60 KiB artifact limit")
        sections.append(section)
    return "".join(sections)


def prepare(stage):
    snapshot = stage / "repository"
    if (stage / "spec.json").is_file():
        return
    spec_file = Path(os.environ["ATTRACTOR_FACTORY_SPEC"]).resolve(strict=True)
    spec = json.loads(read(spec_file))
    repository = (spec_file.parent / spec["repository"]).resolve(strict=True)
    requirement = (spec_file.parent / spec["requirement_file"]).resolve(strict=True)
    allowed = declared_paths(spec)
    context = path_set(spec.get("context_paths", []), "context_paths")
    editable_names = {name.casefold() for name in allowed}
    if any(name.casefold() in editable_names for name in context):
        raise ValueError("context_paths must be disjoint from allowed_paths")
    include_guide = spec.get("include_intent_guide", any(name.endswith(".intent") for name in allowed))
    if not isinstance(include_guide, bool):
        raise ValueError("include_intent_guide must be a boolean")
    fixed_checks(spec)
    revision = run([*GIT, "rev-parse", "--verify", "HEAD^{commit}"], cwd=repository).strip()

    if snapshot.exists():
        revision = run([*GIT, "rev-parse", "--verify", "HEAD^{commit}"], cwd=snapshot).strip()
    else:
        with tempfile.TemporaryDirectory(prefix="snapshot-", dir=stage) as temporary:
            checkout_path = Path(temporary) / "repository"
            checkout(repository, revision, checkout_path)
            os.replace(checkout_path, snapshot)

    save(stage / "baseline.txt", snapshot_excerpt(
        snapshot, allowed, f"Base revision {revision}\n", "editable source", allow_new=True,
    ))
    save(stage / "context.txt", snapshot_excerpt(
        snapshot, context, f"Read-only context at revision {revision}\n", "read-only context",
    ))
    guide = read_bounded_text(INTENTC.with_name("INTENT.md"), "Intent language guide") if include_guide else ""
    save(stage / "intent-guide.md", guide)
    save(stage / "requirement.md", read(requirement))
    if "proposal_file" in spec:
        save(stage / "proposal.json", read((spec_file.parent / spec["proposal_file"]).resolve(strict=True)))
    save(stage / "spec.json", json.dumps({
        "revision": revision,
        "allowed_paths": sorted(allowed),
        "context_paths": sorted(context),
        "include_intent_guide": include_guide,
        "checks": spec["checks"],
    }) + "\n")


def proposal(text, allowed, context):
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
        if name in context:
            raise ValueError(f"proposal tries to edit a read-only context path: {name}")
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
        edits = proposal(read(response), declared_paths(spec), set(spec.get("context_paths", [])))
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
            if len(patch.encode()) > TEXT_LIMIT:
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
