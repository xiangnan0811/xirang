#!/usr/bin/env python3
"""Derive a development image baseline from authenticated Git input snapshots."""
from __future__ import annotations

import importlib.util
from pathlib import Path
import re
import subprocess

ROOT = Path(__file__).resolve().parents[1]
_spec = importlib.util.spec_from_file_location("build_inputs", ROOT / "scripts/build-inputs.py")
_inputs = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(_inputs)
_SHA = re.compile(r"[0-9a-f]{40}\Z")
_LOCK = "deploy/build-inputs/lock.json"
_SPEC = "deploy/build-inputs/spec.json"
_INSTALLER = "scripts/install-apk-inputs.sh"
_RELEASE = ".release-please-manifest.json"


def _git(*args):
    result = subprocess.run(["git", *args], cwd=ROOT, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, check=False)
    if result.returncode:
        raise ValueError("missing or invalid Git baseline evidence")
    return result.stdout


def _sha(value):
    if not isinstance(value, str) or not _SHA.fullmatch(value) or value == "0" * 40:
        raise ValueError("invalid commit identity")
    return value


def _show(commit, path):
    return _git("show", f"{commit}:{path}")


def _commits(event_name, event, checkout_sha):
    checkout = _sha(checkout_sha)
    if _git("rev-parse", "HEAD").decode().strip() != checkout:
        raise ValueError("checkout does not match event commit")
    parents = _git("rev-list", "--parents", "-n", "1", checkout).decode().split()
    if not parents or parents[0] != checkout:
        raise ValueError("checkout commit is missing")
    if event_name == "pull_request":
        pr = event["pull_request"]
        _sha(pr["base"]["sha"])
        head = _sha(pr["head"]["sha"])
        if pr["base"]["ref"] != "main" or len(parents) != 3 or parents[2] != head:
            raise ValueError("pull request merge parents do not match event")
        base = _sha(parents[1])
        branch = pr["head"]["ref"]
        if not isinstance(branch, str) or not branch:
            raise ValueError("missing pull request branch")
        strict = branch.startswith("release-please--")
    elif event_name == "push":
        base = _sha(event["before"])
        if event["ref"] != "refs/heads/main" or _sha(event["after"]) != checkout or base == checkout:
            raise ValueError("push does not identify a main branch update")
        _git("merge-base", "--is-ancestor", base, checkout)
        strict = False
    else:
        raise ValueError("unsupported image security event")
    # Comparing the blob identities also detects additions and deletions.
    diff = subprocess.run(["git", "diff", "--quiet", base, checkout, "--", _RELEASE],
                          cwd=ROOT, stdout=subprocess.PIPE, stderr=subprocess.PIPE, check=False)
    if diff.returncode not in (0, 1):
        raise ValueError("cannot compare release manifest")
    return base, strict or diff.returncode == 1


def _candidate_lock(commit):
    lock = _inputs.decode(_show(commit, _LOCK))
    spec = _inputs.validate_spec(_inputs.decode(_show(commit, _SPEC)))
    require = _inputs.require
    fields = {"schema_version", "registry", "spec_sha256", "bases", "profiles"}
    require(isinstance(lock, dict) and set(lock) in (fields, fields | {"development_only"}) and type(lock["schema_version"]) is int and lock["schema_version"] in (1, 2) and lock["registry"] == _inputs.REGISTRY, "invalid input lock")
    require(isinstance(lock["profiles"], dict), "invalid input lock profiles")
    roles = set(lock["profiles"])
    require(roles in (set(_inputs.LEGACY_ROLES), set(_inputs.ROLES)) and roles <= set(spec["profiles"]), "incomplete input lock")
    locked_spec = spec if roles == set(_inputs.ROLES) else {**spec, "profiles": {role: spec["profiles"][role] for role in _inputs.LEGACY_ROLES}}
    require(lock["schema_version"] == locked_spec["schema_version"] and lock["spec_sha256"] == _inputs.sha(_inputs.canonical(locked_spec)), "input spec digest mismatch")
    require(isinstance(lock["bases"], dict) and set(lock["bases"]) == set(spec["bases"]), "incomplete input bases")
    for name, base in lock["bases"].items():
        require(isinstance(base, dict) and set(base) == {"source", "source_index", "ref", "platforms"} and isinstance(base["source_index"], str) and base["source"] == spec["bases"][name], "invalid input base")
        _, source_hash = _inputs.pinned_ref(base["source"])
        _inputs.retained_ref(base["ref"])
        require(_inputs.sha(base["source_index"].encode()) == source_hash, "input index digest mismatch")
        _inputs.platform_record(base["platforms"])
        source_index = _inputs.decode(base["source_index"])
        for native_arch in _inputs.ARCHES:
            platform = base["platforms"]["linux/" + native_arch]
            require(isinstance(platform, dict) and set(platform) == {"digest"} and platform["digest"] == _inputs.select_platform(source_index, native_arch), "input base platform mismatch")
    for role, profile in lock["profiles"].items():
        expected = spec["profiles"][role]
        profile_fields = set(expected) | {"ref", "platforms"}
        require(isinstance(profile, dict) and set(profile) == profile_fields and all(profile[key] == value for key, value in expected.items()), "input profile mismatch")
        _inputs.effective_roots(profile, "amd64")
        _inputs.retained_ref(profile["ref"])
        _inputs.platform_record(profile["platforms"])
        for entry in profile["platforms"].values():
            require(isinstance(entry, dict) and set(entry) == {"ref", "manifest_sha256", "compressed_apk_bytes", "package_count"}, "invalid profile platform fields")
            _inputs.retained_ref(entry["ref"])
            require(_inputs.digest(entry["manifest_sha256"]) and type(entry["package_count"]) is int and entry["package_count"] >= 0 and type(entry["compressed_apk_bytes"]) is int and entry["compressed_apk_bytes"] >= 0, "invalid profile platform accounting")
    _inputs.validate_development_only(lock)
    return lock


def clean_context(event_name, event, checkout_sha):
    """Bind a clean scan to its event and candidate lock eligibility."""
    try:
        base, strict = _commits(event_name, event, checkout_sha)
        lock = _candidate_lock(checkout_sha)
        return {"base_sha": base, "strict": strict, "development_only": bool(lock.get("development_only"))}
    except (KeyError, TypeError, AttributeError, UnicodeError, IndexError) as error:
        raise ValueError("invalid or incomplete baseline evidence") from error


def _snapshot(commit, arch, image):
    lock = _candidate_lock(commit)
    require = _inputs.require
    require(lock["bases"]["alpine"]["source"].startswith("alpine:3.23@sha256:"), "unsupported Alpine release")
    manifests = {}
    base_digests = {}
    for role in (("core-runtime", "worker-runtime") if image == "core" else ("worker-runtime",)):
        profile = lock["profiles"][role]
        base_name = _inputs.BASES[role]
        base = lock["bases"][base_name]
        source_digest = base["platforms"]["linux/" + arch]["digest"]
        entry = profile["platforms"]["linux/" + arch]
        manifest = _inputs.validate_manifest(_inputs.decode(_show(commit, f"deploy/build-inputs/manifests/{role}-{arch}.json")), role, arch)
        require(_inputs.sha(_inputs.canonical(manifest)) == entry["manifest_sha256"], "input manifest digest mismatch")
        require(manifest["roots"] == _inputs.effective_roots(profile, arch) and manifest["base_source_digest"] == source_digest, "input manifest source mismatch")
        require(manifest["installer_sha256"] == _inputs.sha(_show(commit, _INSTALLER)), "input installer mismatch")
        require(type(entry["package_count"]) is int and entry["package_count"] == len(manifest["apks"]) and type(entry["compressed_apk_bytes"]) is int and entry["compressed_apk_bytes"] == sum(p["size"] for p in manifest["apks"]), "input package accounting mismatch")
        manifests[role] = manifest
        base_digests[role] = source_digest

    def inventory(role):
        manifest = manifests[role]
        apks = {p["name"]: p for p in manifest["apks"]}
        return {p["name"]: (p["version"], p["arch"],
                            ("apk", apks[p["name"]]["sha256"]) if p["name"] in apks
                            else ("base", base_digests[role])) for p in manifest["installed"]}

    worker = inventory("worker-runtime")
    if image == "worker":
        result = worker
    else:
        require(manifests["core-runtime"]["apk_tools"] == manifests["worker-runtime"]["apk_tools"], "bundled apk-tools identity mismatch")
        result = inventory("core-runtime")
        # Equal-version local APK installation can retain or replace the Core
        # package. Require both possible byte sources to remain unchanged.
        for apk in manifests["worker-runtime"]["apks"]:
            name = apk["name"]
            if name not in result or result[name][0] != apk["version"]:
                result[name] = worker[name]
            else:
                core_identity = result[name]
                result[name] = (core_identity[0], core_identity[1],
                                ("overlap", core_identity, worker[name]))
    return result, "docker.io/linnea7171/xirang@" + base_digests["worker-runtime"], bool(lock.get("development_only"))


def baseline_context(event_name, event, checkout_sha, arch, image):
    """Return packages with identical authenticated provenance at both commits."""
    try:
        if arch not in _inputs.ARCHES or image not in ("core", "worker"):
            raise ValueError("unsupported image or architecture")
        base, strict = _commits(event_name, event, checkout_sha)
        old, trusted_image, _ = _snapshot(base, arch, image)
        new, _, development_only = _snapshot(checkout_sha, arch, image)
        inherited = {name: identity[0] for name, identity in new.items() if old.get(name) == identity}
        return {"base_sha": base, "strict": strict, "alpine": "3.23", "trusted_image": trusted_image, "inherited": inherited, "development_only": development_only}
    except (KeyError, TypeError, AttributeError, UnicodeError, IndexError) as error:
        raise ValueError("invalid or incomplete baseline evidence") from error
