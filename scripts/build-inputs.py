#!/usr/bin/env python3
"""Capture, retain, adopt and audit Xirang's native offline APK inputs.

Preflight checks repository indexes before capture. Consumers start from retained
platform images, verify signed APK bytes and replay with networking disabled.
This tool never publishes product tags, deletes registry objects or changes main.
"""
from __future__ import annotations

import argparse
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.error
import urllib.parse
import urllib.request
import zlib

ROOT = Path(__file__).resolve().parents[1]
SPEC = ROOT / "deploy/build-inputs/spec.json"
LOCK = ROOT / "deploy/build-inputs/lock.json"
INSTALLER = ROOT / "scripts/install-apk-inputs.sh"
CAPTURE = ROOT / "scripts/capture-apk-inputs.sh"
WORKER_PROJECTION = ROOT / "backend/internal/backupasset/processing/capabilities/production_apk_inputs.json"
REGISTRY = "docker.io/linnea7171/xirang"
ARCHES = {"amd64": "x86_64", "arm64": "aarch64"}
LEGACY_ROLES = ("cgo-builder", "supercronic-builder", "core-runtime", "worker-runtime")
ROLES = (*LEGACY_ROLES, "clamav-builder")
BASES = {"cgo-builder": "go", "supercronic-builder": "go", "core-runtime": "nginx", "worker-runtime": "alpine", "clamav-builder": "alpine"}
CLAMAV_SOURCE = {"file": "clamav-1.4.4.tar.gz", "url": "https://www.clamav.net/downloads/production/clamav-1.4.4.tar.gz", "sha256": "1f3c2401af7b388a13ffed7e6f72b5e70f1bed7c82c34c218379d0ee45595616"}
WORKER_ROLES = ("cgo-builder", "worker-runtime")
HEX = re.compile(r"[a-f0-9]{64}\Z")
PIN = re.compile(r"([A-Za-z0-9][A-Za-z0-9+_.-]*)=([A-Za-z0-9][A-Za-z0-9+_.~-]*)\Z")
PACKAGE_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9+_.-]*\Z")
ACCEPT = ", ".join(("application/vnd.oci.image.index.v1+json", "application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.list.v2+json", "application/vnd.docker.distribution.manifest.v2+json"))
MAX_JSON = 16 * 1024 * 1024


class InvalidInput(ValueError):
    pass


def require(condition, message):
    if not condition:
        raise InvalidInput(message)


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, f"duplicate JSON key: {key}")
        result[key] = value
    return result


def decode(data):
    require(len(data) <= MAX_JSON, "JSON input exceeds size limit")
    return json.loads(data, object_pairs_hook=unique_object)


def read_json(path):
    require(path.is_file() and not path.is_symlink(), f"missing regular JSON file: {path}")
    return decode(path.read_bytes())


def canonical(value):
    return json.dumps(value, sort_keys=True, ensure_ascii=True, separators=(",", ":")).encode()


def sha(data):
    return hashlib.sha256(data).hexdigest()


def digest(value):
    return isinstance(value, str) and HEX.fullmatch(value) is not None and value != "0" * 64


def write_json(path, value):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def run(args, *, capture=False, cwd=None):
    # Arguments are never interpreted as shell code, including package roots.
    result = subprocess.run([str(x) for x in args], cwd=cwd, check=True,
                            stdout=subprocess.PIPE if capture else None, text=True)
    return result.stdout.strip() if capture else None


def pinned_ref(value):
    require(isinstance(value, str) and value.count("@sha256:") == 1, "image reference must use an exact digest")
    name, image_digest = value.split("@sha256:")
    require(re.fullmatch(r"[a-z0-9][a-z0-9./:_-]*", name) is not None and digest(image_digest), "invalid pinned image reference")
    return name, image_digest


def retained_ref(value):
    name, image_digest = pinned_ref(value)
    require(name == REGISTRY, "retained input must use the configured public input repository")
    return image_digest


def validate_roots(roots):
    require(isinstance(roots, list) and 0 < len(roots) <= 128, "empty or oversized root package list")
    require(all(isinstance(x, str) and PIN.fullmatch(x) for x in roots), "package roots must be exact name=version constraints")
    require(roots == sorted(set(roots)), "package roots must be sorted and unique")
    require(len({PIN.fullmatch(x)[1] for x in roots}) == len(roots), "duplicate package root name")


def effective_roots(profile, arch):
    require(isinstance(profile, dict) and isinstance(arch, str) and arch in ARCHES, "invalid profile or architecture")
    roots = profile.get("roots")
    validate_roots(roots)
    versions = dict(pin.split("=", 1) for pin in roots)
    overrides = profile.get("platform_overrides", {})
    require(isinstance(overrides, dict) and ("platform_overrides" not in profile or overrides), "invalid platform overrides")
    require(set(overrides) <= {f"linux/{key}" for key in ARCHES}, "unknown override platform")
    seen = set()
    for platform, pins in overrides.items():
        require(isinstance(pins, dict) and pins, f"invalid overrides for {platform}")
        for name, version in pins.items():
            require(isinstance(name, str) and isinstance(version, str) and PIN.fullmatch(name + "=" + version), "invalid platform override pin")
            require(name in versions, f"platform override names unknown root: {name}")
            require(version != versions[name], f"redundant platform override: {name}")
            require(name not in seen, f"root overridden on both platforms: {name}")
            seen.add(name)
    selected = overrides.get(f"linux/{arch}", {})
    return sorted(name + "=" + selected.get(name, version) for name, version in versions.items())


def extra_pins(selection, arch):
    require(isinstance(arch, str) and arch in ARCHES, "unsupported architecture")
    if isinstance(selection, list):
        selections = {"common": selection}
    else:
        require(isinstance(selection, dict) and selection and set(selection) <= {"common", "linux/amd64", "linux/arm64"}, "invalid additional pin selectors")
        selections = selection
    names = {}
    for selector, pins in selections.items():
        require(isinstance(pins, list) and len(pins) <= 128 and (selector == "common" or pins) and all(isinstance(pin, str) and PIN.fullmatch(pin) for pin in pins), f"invalid additional pins for {selector}")
        names[selector] = [pin.split("=", 1)[0] for pin in pins]
        require(len(names[selector]) == len(set(names[selector])), f"duplicate additional pin for {selector}")
    common = set(names.get("common", []))
    require(not common.intersection(names.get("linux/amd64", [])) and not common.intersection(names.get("linux/arm64", [])), "additional pin has ambiguous selectors")
    return sorted(selections.get("common", []) + selections.get(f"linux/{arch}", []))


def validate_spec(value):
    require(isinstance(value, dict) and set(value) == {"schema_version", "registry", "bases", "profiles"}, "unknown or missing spec field")
    require(type(value["schema_version"]) is int and value["schema_version"] in (1, 2) and value["registry"] == REGISTRY, "invalid spec schema or registry")
    require(isinstance(value["bases"], dict) and set(value["bases"]) == {"go", "node", "nginx", "alpine"}, "incomplete base images")
    for key, ref in value["bases"].items():
        name, _ = pinned_ref(ref)
        expected = {"go": "golang:", "node": "node:", "nginx": "nginx:", "alpine": "alpine:"}[key]
        require(name.startswith(expected), f"unexpected upstream base for {key}")
    require(isinstance(value["profiles"], dict) and set(value["profiles"]) in (set(LEGACY_ROLES), set(ROLES)), "incomplete input roles")
    has_overrides = False
    for role, profile in value["profiles"].items():
        fields = {"base", "roots", "source"} if role == "clamav-builder" else {"base", "roots"}
        require(isinstance(profile, dict) and set(profile) in (fields, fields | {"platform_overrides"}) and profile["base"] == BASES[role], "invalid role base mapping")
        effective_roots(profile, "amd64")
        has_overrides |= "platform_overrides" in profile
        if role == "clamav-builder":
            require(profile["source"] == CLAMAV_SOURCE, "invalid ClamAV source identity")
    require((value["schema_version"] == 2) == has_overrides, "spec schema does not match platform overrides")
    return value


def load_spec(path=SPEC):
    return validate_spec(read_json(path))


def platform_record(value):
    require(isinstance(value, dict) and set(value) == {"linux/amd64", "linux/arm64"}, "both native platforms are required")


def inventory(path):
    rows = []
    for line in path.read_text().splitlines():
        fields = line.split("\t")
        require(len(fields) == 3 and PACKAGE_NAME.fullmatch(fields[0]) and PIN.fullmatch(fields[0] + "=" + fields[1]), f"invalid APK inventory row: {line!r}")
        require(fields[2] in ("x86_64", "aarch64", "noarch"), "invalid package architecture")
        rows.append(dict(zip(("name", "version", "arch"), fields)))
    require(rows and len({x["name"] for x in rows}) == len(rows), "empty or duplicate package inventory")
    return sorted(rows, key=lambda x: x["name"])


def validate_manifest(value, role=None, arch=None):
    require(isinstance(value, dict), "invalid package manifest schema")
    fields = {"schema_version", "role", "platform", "alpine_arch", "base_source_digest", "apk_tools", "roots", "installer_sha256", "before", "installed", "apks", "trusted_keys"}
    if value.get("role") == "clamav-builder":
        fields.add("source")
        require(value.get("source") == CLAMAV_SOURCE, "invalid ClamAV source identity")
    require(set(value) == fields and type(value["schema_version"]) is int and value["schema_version"] == 1, "invalid package manifest schema")
    require(value["role"] in ROLES and (role is None or role == value["role"]), "manifest role mismatch")
    require(value["platform"] in ("linux/amd64", "linux/arm64"), "unsupported manifest platform")
    actual_arch = value["platform"].split("/")[1]
    require(arch is None or actual_arch == arch, "manifest architecture mismatch")
    require(value["alpine_arch"] == ARCHES[actual_arch], "Alpine architecture mismatch")
    require(isinstance(value["base_source_digest"], str) and value["base_source_digest"].startswith("sha256:") and digest(value["base_source_digest"][7:]), "invalid manifest base digest")
    require(digest(value["installer_sha256"]), "invalid installer digest")
    require(isinstance(value["apk_tools"], str) and 0 < len(value["apk_tools"]) < 256 and "\n" not in value["apk_tools"], "invalid apk-tools identity")
    validate_roots(value["roots"])
    for field in ("before", "installed"):
        rows = value[field]
        require(isinstance(rows, list) and 0 < len(rows) <= 4096, "invalid inventory size")
        require(all(isinstance(x, dict) and set(x) == {"name", "version", "arch"} and isinstance(x["name"], str) and isinstance(x["version"], str) and PACKAGE_NAME.fullmatch(x["name"]) and PIN.fullmatch(x["name"] + "=" + x["version"]) and x["arch"] in (ARCHES[actual_arch], "noarch") for x in rows), "invalid inventory package")
        require(rows == sorted(rows, key=lambda x: x["name"]) and len({x["name"] for x in rows}) == len(rows), "inventory ordering or duplicate package")
    installed = {x["name"]: x for x in value["installed"]}
    for root in value["roots"]:
        name, version = root.split("=")
        require(name in installed and installed[name]["version"] == version, f"root must pin a concrete installed package with its exact version: {root}")
    apks = value["apks"]
    require(isinstance(apks, list) and 0 < len(apks) <= 4096, "empty or oversized APK transaction")
    for package in apks:
        require(isinstance(package, dict) and set(package) == {"file", "name", "version", "arch", "size", "sha256"} and isinstance(package["name"], str), "invalid APK fields")
        require(package["name"] in installed, "APK absent from installed inventory")
        require(all(package[k] == installed[package["name"]][k] for k in ("name", "version", "arch")), "APK metadata mismatch")
        require(package["file"] == package["name"] + "-" + package["version"] + ".apk", "APK filename mismatch")
        require(type(package["size"]) is int and 0 < package["size"] <= 2 * 1024**3 and digest(package["sha256"]), "invalid APK size or digest")
    require(apks == sorted(apks, key=lambda x: x["file"]) and len({x["file"] for x in apks}) == len(apks), "APK ordering or duplicate file")
    before = {x["name"]: x for x in value["before"]}
    provided = {x["name"] for x in apks}
    missing = [name + "=" + entry["version"] for name, entry in installed.items() if name not in provided and entry != before.get(name)]
    require(not missing, f"new or upgraded package missing from APK transaction: {missing}")
    keys = value["trusted_keys"]
    require(isinstance(keys, list) and keys and all(isinstance(x, dict) and set(x) == {"name", "sha256"} and isinstance(x["name"], str) and re.fullmatch(r"[A-Za-z0-9@+_.-]+\.pub", x["name"]) and digest(x["sha256"]) for x in keys), "invalid trusted key evidence")
    require(keys == sorted(keys, key=lambda x: x["name"]) and len({x["name"] for x in keys}) == len(keys), "duplicate or unsorted trusted key")
    return value


class Registry:
    """Read-only anonymous Docker Hub transport; no credentials are printed/read."""
    def __init__(self):
        self.tokens = {}

    @staticmethod
    def split(ref):
        require(isinstance(ref, str) and "://" not in ref, "registry reference must not be a URL")
        name, separator, tag = ref.partition("@")
        if not separator:
            name, separator, tag = ref.rpartition(":")
        require(separator and tag, "registry reference requires tag or digest")
        if name.startswith("docker.io/"):
            name = name[len("docker.io/"):]
        if "/" not in name:
            name = "library/" + name
        # Strip a descriptive tag before an @digest.
        name = name.split(":")[0]
        require(re.fullmatch(r"[a-z0-9_.-]+/[a-z0-9_.-]+", name) is not None, "unsupported registry repository")
        return name, tag

    def get(self, ref, *, missing=False, blob=False):
        repository, tag = self.split(ref)
        for attempt in range(2):
            if repository not in self.tokens:
                url = "https://auth.docker.io/token?" + urllib.parse.urlencode({"service": "registry.docker.io", "scope": f"repository:{repository}:pull"})
                with urllib.request.urlopen(url, timeout=30) as response:
                    self.tokens[repository] = json.load(response)["token"]
            endpoint = "blobs" if blob else "manifests"
            url = f"https://registry-1.docker.io/v2/{repository}/{endpoint}/{tag}"
            request = urllib.request.Request(url)
            # Blob downloads can redirect to a URL with its own signed parameters.
            request.add_unredirected_header("Authorization", "Bearer " + self.tokens[repository])
            if not blob:
                request.add_unredirected_header("Accept", ACCEPT)
            try:
                with urllib.request.urlopen(request, timeout=60) as response:
                    raw = response.read(MAX_JSON + 1)
                    declared = response.headers.get("Docker-Content-Digest")
                break
            except urllib.error.HTTPError as error:
                if error.code == 401 and attempt == 0:
                    self.tokens.pop(repository, None)
                    continue
                if missing and error.code == 404:
                    return None
                raise
        actual = "sha256:" + sha(raw)
        require(declared in (None, actual), "registry manifest digest mismatch")
        if tag.startswith("sha256:"):
            require(actual == tag, "registry returned different manifest bytes")
        return {"digest": actual, "raw": raw.decode(), "value": decode(raw)}


def select_platform(index, arch):
    matches = [x for x in index.get("manifests", []) if x.get("platform", {}).get("os") == "linux" and x.get("platform", {}).get("architecture") == arch and x.get("platform", {}).get("variant", "") in ("", "v8")]
    require(len(matches) == 1, f"expected exactly one linux/{arch} manifest")
    require(digest(matches[0]["digest"].removeprefix("sha256:")), "invalid platform manifest digest")
    return matches[0]["digest"]


def manifest_name(role, arch):
    return f"{role}-{arch}.json"


def apk_records(data, apk_arch):
    """Read the package identity fields shared by APKINDEX and installed DBs."""
    require(isinstance(data, bytes), "invalid APK package data")
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError as error:
        raise InvalidInput("invalid APK package data encoding") from error
    require(text.endswith("\n\n"), "truncated or empty APK package data")
    records = []
    for stanza in text[:-2].split("\n\n"):
        fields = {}
        for line in stanza.split("\n"):
            require(len(line) >= 2 and line[1] == ":", "malformed APK package field")
            if line[0] in "PVA":
                require(line[0] not in fields, "duplicate APK package identity field")
                fields[line[0]] = line[2:]
        require(set(fields) == {"P", "V", "A"}, "incomplete APK package identity")
        require(PIN.fullmatch(fields["P"] + "=" + fields["V"]) is not None, "invalid APK package identity")
        require(fields["A"] in (apk_arch, "noarch"), "APK package architecture mismatch")
        records.append(fields)
    require(records, "empty APK package data")
    return records


def parse_installed(data, apk_arch):
    records = apk_records(data, apk_arch)
    result = {entry["P"]: entry["V"] for entry in records}
    require(len(result) == len(records), "duplicate installed package")
    return result


def parse_apk_index(data, apk_arch):
    require(isinstance(data, bytes), "invalid APK index data")
    contents = None
    try:
        # Alpine splits one tar across gzip members. The signature prefix
        # has no tar end markers of its own. Read through the final gzip CRC.
        with gzip.GzipFile(fileobj=io.BytesIO(data)) as compressed:
            raw = compressed.read(64 * 1024 * 1024 + 1)
        require(len(raw) <= 64 * 1024 * 1024, "oversized APK index archive")
        with tarfile.open(fileobj=io.BytesIO(raw), mode="r:") as archive:
            members = archive.getmembers()
            require(len(raw) % 512 == 0 and len(raw) - archive.offset >= 1024 and
                    not any(raw[archive.offset:]), "invalid APK index archive trailer")
            for member in members:
                if member.name.removeprefix("./") == "APKINDEX":
                    require(contents is None and member.isfile(), "APKINDEX member missing or duplicated")
                    contents = archive.extractfile(member).read()
    except (OSError, EOFError, tarfile.TarError, zlib.error) as error:
        raise InvalidInput(f"invalid APK index archive: {error}") from error
    require(contents is not None, "APKINDEX member missing")
    result = {}
    for entry in apk_records(contents, apk_arch):
        result.setdefault(entry["P"], set()).add(entry["V"])
    return result


def refresh_plan(spec, baseline, updates):
    """Plan a selective transaction using one validated retained input set."""
    if baseline is None:
        require(updates is None, "additional pins require a retained baseline")
        return None

    validate_spec(spec)
    baseline = Path(baseline)
    old_spec = load_spec(baseline / "spec.json")
    lock = read_json(baseline / "lock.json")
    validate_lock(lock, baseline / "manifests", old_spec)
    validate_development_evidence(lock, baseline)
    require(set(lock["profiles"]) == set(old_spec["profiles"]) == set(spec["profiles"]),
            "baseline roles changed; use full capture")
    require(spec["bases"] == old_spec["bases"], "baseline bases changed; use full capture")

    requested = read_json(Path(updates)) if updates is not None else {}
    require(isinstance(requested, dict) and set(requested) <= set(spec["profiles"]),
            "additional pins contain unknown roles")
    roles = {}
    base_inventories = {}
    for role, profile in spec["profiles"].items():
        old_profile = old_spec["profiles"][role]
        require(profile["base"] == old_profile["base"], f"baseline role base changed for {role}; use full capture")
        roots = {pin.split("=", 1)[0]: pin.split("=", 1)[1] for pin in profile["roots"]}
        old_roots = {pin.split("=", 1)[0] for pin in old_profile["roots"]}
        require(old_roots <= roots.keys(), f"baseline roots removed for {role}; use full capture")
        selection = requested.get(role, [])
        selected = {arch: extra_pins(selection, arch) for arch in ARCHES}
        extra_names = {pin.split("=", 1)[0] for pins in selected.values() for pin in pins}
        require(not extra_names & roots.keys(), f"additional pin overrides a root for {role}")

        manifests = {arch: validate_manifest(read_json(baseline / "manifests" / manifest_name(role, arch)), role, arch)
                     for arch in ARCHES}
        for arch, manifest in manifests.items():
            key = (profile["base"], arch)
            if key in base_inventories:
                require(base_inventories[key] == manifest["before"],
                        f"inconsistent baseline inventories for {key[0]} {arch}")
            else:
                base_inventories[key] = manifest["before"]
        installed = {arch: {entry["name"]: entry for entry in manifest["installed"]}
                     for arch, manifest in manifests.items()}
        for name in extra_names:
            require(any(name in inventory for inventory in installed.values()),
                    f"additional pin names unknown package {role}: {name}")
        if isinstance(selection, dict):
            for arch in ARCHES:
                for pin in selection.get(f"linux/{arch}", []):
                    name = pin.split("=", 1)[0]
                    require(name in installed[arch], f"additional pin names unknown package {role} {arch}: {name}")

        roles[role] = {}
        for arch, manifest in manifests.items():
            applicable = [pin for pin in selected[arch] if pin.split("=", 1)[0] in installed[arch]]
            pins = sorted(effective_roots(profile, arch) + applicable)
            targets = dict(pin.split("=", 1) for pin in pins)
            frozen = [package for package in manifest["apks"]
                      if package["name"] not in targets or targets[package["name"]] == package["version"]]
            provided = {x["name"] + "=" + x["version"] for x in frozen + manifest["before"]}
            solve = [pin for pin in pins if pin not in provided]
            require(frozen or solve, f"empty APK transaction for {role} {arch}")
            roles[role][arch] = {"manifest": manifest, "pins": pins, "frozen": frozen, "solve": solve}
    return {"lock": lock, "updates": requested, "roles": roles}


def check_availability(spec, base_inventory, fetch_index, plan=None):
    """Check exact roots against the base inventory and current Alpine indexes."""
    inventories = {}
    merged = {}
    missing = []
    for arch, apk_arch in ARCHES.items():
        for role, profile in spec["profiles"].items():
            pins = effective_roots(profile, arch)
            if plan is not None:
                pins = plan["roles"][role][arch]["solve"]
                if not pins:
                    continue
            key = (profile["base"], arch)
            if key not in inventories:
                inventories[key] = base_inventory(*key)
            before = inventories[key]
            release = before.get("alpine-release", "")
            match = re.fullmatch(r"(\d+)\.(\d+)(?:\.\d+)?-r\d+", release)
            require(match is not None, f"invalid alpine-release in {key[0]} {arch} base inventory")
            branch = f"v{match[1]}.{match[2]}"
            if (branch, apk_arch) not in merged:
                available = {}
                for repo in ("main", "community"):
                    try:
                        index = parse_apk_index(fetch_index(branch, apk_arch, repo), apk_arch)
                    except InvalidInput as error:
                        raise InvalidInput(f"APKINDEX lookup failure for {branch}/{repo}/{apk_arch}: {error}") from error
                    for name, versions in index.items():
                        if name in available:
                            available[name].update(versions)
                        else:
                            available[name] = versions
                merged[(branch, apk_arch)] = available
            available = merged[(branch, apk_arch)]
            for pin in pins:
                name, version = pin.split("=")
                if before.get(name) != version and version not in available.get(name, set()):
                    versions = set(available.get(name, ()))
                    if name in before:
                        versions.add(before[name])
                    missing.append(f"{arch} {role} {branch} {pin}: available versions: {', '.join(sorted(versions)) or '(none)'}")
    return missing


def fetch_apk_index(branch, apk_arch, repo):
    class OfficialRedirect(urllib.request.HTTPRedirectHandler):
        def redirect_request(self, request, fp, code, msg, headers, newurl):
            target = urllib.parse.urlsplit(newurl)
            require(target.scheme == "https" and target.netloc == "dl-cdn.alpinelinux.org", "APK index redirect outside official CDN")
            return super().redirect_request(request, fp, code, msg, headers, newurl)

    url = f"https://dl-cdn.alpinelinux.org/alpine/{branch}/{repo}/{apk_arch}/APKINDEX.tar.gz"
    try:
        with urllib.request.build_opener(OfficialRedirect()).open(url, timeout=60) as response:
            data = response.read(MAX_JSON + 1)
            require(len(data) <= MAX_JSON, "oversized compressed APK index")
            return data
    except OSError as error:
        raise OSError(f"APKINDEX lookup failure for {branch}/{repo}/{apk_arch}: {error}") from error


def preflight(args):
    spec = load_spec(args.spec)
    require(set(spec["profiles"]) == set(ROLES), "preflight requires all five input roles")
    baseline = getattr(args, "baseline", None)
    plan = refresh_plan(spec, baseline, getattr(args, "updates", None))
    lock = plan["lock"] if plan is not None else read_json(LOCK)
    manifests = LOCK.parent / "manifests"
    transport = Registry()
    resolved = {}

    def base_inventory(key, arch):
        if plan is not None:
            role = next(role for role in plan["roles"] if BASES[role] == key)
            return {row["name"]: row["version"] for row in plan["roles"][role][arch]["manifest"]["before"]}
        source = spec["bases"][key]
        base = lock["bases"][key]
        if source == base["source"]:
            _, source_digest = pinned_ref(base["source"])
            require(sha(base["source_index"].encode()) == source_digest, "upstream index evidence does not match pinned digest")
            platform_digest = select_platform(decode(base["source_index"]), arch)
            require(base["platforms"][f"linux/{arch}"]["digest"] == platform_digest, "incorrect retained platform identity")
            roles = [role for role in lock["profiles"] if BASES.get(role) == key]
            require(roles, f"no locked inventory for {key} {arch}")
            before = None
            for role in roles:
                profile = lock["profiles"][role]
                manifest = validate_manifest(read_json(manifests / manifest_name(role, arch)), role, arch)
                require(sha(canonical(manifest)) == profile["platforms"][f"linux/{arch}"]["manifest_sha256"], "input manifest digest mismatch")
                require(manifest["base_source_digest"] == platform_digest, "manifest source binding mismatch")
                inventory = {entry["name"]: entry["version"] for entry in manifest["before"]}
                require(before is None or before == inventory, "inconsistent inventories for identical base")
                before = inventory
            return before
        if key not in resolved:
            resolved[key] = transport.get(source)["value"]
        platform_digest = select_platform(resolved[key], arch)
        repository, _ = Registry.split(source)
        image = f"docker.io/{repository}@{platform_digest}"
        container = run(["docker", "create", "--platform", f"linux/{arch}", "--entrypoint", "/bin/true", image], capture=True)
        try:
            with tempfile.TemporaryDirectory(prefix="xirang-base-inventory-") as temp:
                path = Path(temp) / "installed"
                run(["docker", "cp", container + ":/lib/apk/db/installed", path])
                return parse_installed(path.read_bytes(), ARCHES[arch])
        finally:
            run(["docker", "rm", container])

    missing = check_availability(spec, base_inventory, fetch_apk_index, plan) if plan is not None else check_availability(spec, base_inventory, fetch_apk_index)
    if missing:
        raise InvalidInput("unavailable APK pins:\n" + "\n".join(missing))
    print("APK root pins are available for both architectures")


def normalize_cached_apks(directory, installed, native_arch):
    require(native_arch in ARCHES.values() and all(x["arch"] in (native_arch, "noarch") for x in installed), "online inventory contains a different native architecture")
    filenames = {x["name"] + "-" + x["version"] + ".apk": x for x in installed}
    offline = {x["name"]: dict(x) for x in installed}
    # apk cache names contain a hash suffix. Read metadata with the same native
    # apk-tools that verified the signed bytes; never infer package identity by
    # removing a filename suffix (package names/versions can contain dots).
    downloaded = {}
    for line in (directory / "downloaded.tsv").read_text().splitlines():
        fields = line.split("\t")
        require(len(fields) == 4, "invalid downloaded APK metadata")
        filename, name, version, package_arch = fields
        require(re.fullmatch(r"[A-Za-z0-9+_.-]+\.apk", filename) and not filename.startswith(".") and filename not in downloaded, "invalid or duplicate cache filename")
        target = name + "-" + version + ".apk"
        require(target in filenames and filenames[target]["name"] == name and filenames[target]["version"] == version and package_arch in (filenames[target]["arch"], "noarch"), f"downloaded APK metadata differs from installed inventory: {filename}, APK={name}/{version}/{package_arch}, installed={filenames.get(target)}")
        # Alpine's repository index may rewrite noarch to the repository's
        # native architecture. A local APK install uses its own signed metadata.
        # Preserve the online evidence and require the exact offline inventory.
        offline[name]["arch"] = package_arch
        require(target not in downloaded.values(), "duplicate downloaded APK identity")
        downloaded[filename] = target
    require(set(downloaded) == {p.name for p in (directory / "apks").iterdir()}, "downloaded APK metadata is incomplete")
    for filename, target in downloaded.items():
        source = directory / "apks" / filename
        require(source.is_file() and not source.is_symlink(), "non-regular downloaded APK")
        if filename != target:
            destination = directory / "apks" / target
            require(not destination.exists(), "normalized APK filename collision")
            source.rename(destination)
    return sorted(offline.values(), key=lambda x: x["name"])


def snapshot_manifest(directory, role, arch, source_digest):
    online = (directory / "installed.tsv").read_bytes()
    installed = normalize_cached_apks(directory, inventory(directory / "installed.tsv"), ARCHES[arch])
    (directory / "evidence/online-installed.tsv").write_bytes(online)
    (directory / "installed.tsv").write_text("".join("\t".join(x[k] for k in ("name", "version", "arch")) + "\n" for x in installed))
    filenames = {x["name"] + "-" + x["version"] + ".apk": x for x in installed}
    apks = []
    for path in sorted((directory / "apks").iterdir()):
        require(path.is_file() and not path.is_symlink() and path.name in filenames, "unexpected downloaded APK")
        apks.append({"file": path.name, **filenames[path.name], "size": path.stat().st_size, "sha256": sha(path.read_bytes())})
    manifest = {"schema_version": 1, "role": role, "platform": f"linux/{arch}", "alpine_arch": (directory / "alpine-arch.txt").read_text().strip(), "base_source_digest": source_digest, "apk_tools": (directory / "apk-tools.txt").read_text().strip(), "roots": (directory / "roots.txt").read_text().splitlines(), "installer_sha256": sha(INSTALLER.read_bytes()), "before": inventory(directory / "before.tsv"), "installed": installed, "apks": apks, "trusted_keys": [{"name": p.name, "sha256": sha(p.read_bytes())} for p in sorted((directory / "evidence/trusted-keys").iterdir()) if p.is_file()]}
    if role == "clamav-builder":
        manifest["source"] = CLAMAV_SOURCE.copy()
    return validate_manifest(manifest, role, arch)


def verify_source(directory, manifest):
    if manifest["role"] != "clamav-builder":
        return
    source = manifest["source"]
    path = directory / "source" / source["file"]
    require(path.is_file() and not path.is_symlink() and sha(path.read_bytes()) == source["sha256"], "retained ClamAV source bytes mismatch")


def capture_source(directory, source):
    require(source == CLAMAV_SOURCE, "invalid ClamAV source identity")
    target = directory / "source" / source["file"]
    target.parent.mkdir()
    with urllib.request.urlopen(source["url"], timeout=120) as response, target.open("wb") as output:
        shutil.copyfileobj(response, output)
    require(sha(target.read_bytes()) == source["sha256"], "downloaded ClamAV source bytes mismatch")


def prepare_snapshot(directory, manifest):
    (directory / "install.sh").write_bytes(INSTALLER.read_bytes())
    (directory / "manifest.json").write_bytes(canonical(manifest) + b"\n")
    (directory / "role.txt").write_text(manifest["role"] + "\n")
    (directory / "platform.txt").write_text(manifest["platform"] + "\n")
    (directory / "apks.files").write_text("".join(x["file"] + "\n" for x in manifest["apks"]))
    paths = sorted(p for p in directory.rglob("*") if p.is_file())
    require(all(not p.is_symlink() for p in directory.rglob("*")), "snapshot cannot contain symlinks")
    (directory / "files.sha256").write_text("".join(sha(p.read_bytes()) + "  " + str(p.relative_to(directory)) + "\n" for p in paths))
    for path in directory.rglob("*"):
        path.chmod(0o755 if path.is_dir() else 0o644)
    # Content address includes audit evidence; toolchain identity only hashes
    # manifest.json, so unrelated repository index churn does not change it.
    return snapshot_payload_digest(directory)


def snapshot_payload_digest(directory):
    require(all(not p.is_symlink() for p in directory.rglob("*")), "snapshot cannot contain symlinks")
    return sha(canonical([{ "path": str(p.relative_to(directory)), "sha256": sha(p.read_bytes())} for p in sorted(directory.rglob("*")) if p.is_file()]))


def verify_snapshot(directory, profile, role, arch):
    manifest = validate_manifest(read_json(directory / "manifest.json"), role, arch)
    require(sha(canonical(manifest)) == profile["manifest_sha256"], "snapshot manifest changed after replay")
    require(snapshot_payload_digest(directory) == profile["payload_sha256"], "snapshot bytes changed after replay")
    require((directory / "install.sh").read_bytes() == INSTALLER.read_bytes(), "snapshot installer mismatch")
    verify_source(directory, manifest)
    require(sorted(p.name for p in (directory / "apks").iterdir()) == [x["file"] for x in manifest["apks"]], "snapshot has missing or additional APKs")
    for package in manifest["apks"]:
        path = directory / "apks" / package["file"]
        require(path.is_file() and not path.is_symlink() and path.stat().st_size == package["size"] and sha(path.read_bytes()) == package["sha256"], "snapshot APK bytes do not match the content manifest")
    return manifest


def replay(directory, role, arch, base_ref, *, image=None):
    validate_manifest(read_json(directory / "manifest.json"), role, arch)
    roots = (directory / "roots.txt").read_text().splitlines()
    validate_roots(roots)
    image = image or f"xirang-build-inputs:{role}-{arch}"
    # BuildKit syncs local sources by size and mtime even with --no-cache.
    # Same-length updates must not reuse an earlier snapshot's epoch files.
    # The carrier exporter normalizes timestamps with rewrite-timestamp.
    for path in directory.rglob("*"):
        if path.is_file():
            path.touch()
    with tempfile.TemporaryDirectory(prefix="xirang-input-replay-") as temp:
        dockerfile = Path(temp) / "Dockerfile"
        dockerfile.write_text(f"FROM {base_ref}\nRUN --network=none --mount=type=bind,source=.,target=/build-inputs,ro sh /build-inputs/install.sh {role} {arch} -- " + " ".join(roots) + "\n")
        run(["docker", "build", "--no-cache", "--platform", f"linux/{arch}", "--build-arg", "SOURCE_DATE_EPOCH=0", "-f", dockerfile, "-t", image, directory])
    actual = decode(run(["docker", "image", "inspect", image], capture=True))[0]
    require(actual["Os"] == "linux" and actual["Architecture"] == arch, "replay image platform mismatch")
    return image


def replay_failure_cases(directory, role, arch, base_ref):
    """Exercise the actual Alpine installer with damaged local inputs."""
    for failure in ("missing-package", "changed-bytes", "untrusted-signature", "wrong-platform", "extra-package"):
        with tempfile.TemporaryDirectory(prefix="xirang-input-negative-") as temp:
            candidate = Path(temp) / "input"
            shutil.copytree(directory, candidate, copy_function=os.link)
            package = next((candidate / "apks").glob("*.apk"))
            expected = "input bytes mismatch"
            prelude = ""
            if failure == "missing-package":
                package.unlink()
            elif failure == "changed-bytes":
                # Unlink hardlinks before changing bytes, preserving the real snapshot.
                package.unlink()
                package.write_bytes(b"deliberately invalid signed APK fixture\n")
            elif failure == "untrusted-signature":
                # Keep valid signed APK bytes and checksums. Removing only the
                # trusted base keys detects allow-untrusted or trusting keys
                # supplied inside the archive, unlike a malformed-file test.
                prelude = "rm -rf /etc/apk/keys /lib/apk/keys && "
                expected = "Alpine package signature verification"
            elif failure == "wrong-platform":
                path = candidate / "platform.txt"
                path.unlink()
                path.write_text("linux/" + ("arm64" if arch == "amd64" else "amd64") + "\n")
                expected = "input platform mismatch"
            else:
                (candidate / "apks/unexpected.apk").write_bytes(b"unexpected\n")
                expected = "missing or additional APK"
            dockerfile = Path(temp) / "Dockerfile"
            dockerfile.write_text(f"FROM {base_ref}\nRUN --network=none --mount=type=bind,source=.,target=/build-inputs,ro " + prelude + f"sh /build-inputs/install.sh {role} {arch} -- " + " ".join((candidate / "roots.txt").read_text().splitlines()) + "\n")
            result = subprocess.run(["docker", "build", "--no-cache", "--progress=plain", "--platform", f"linux/{arch}", "-f", str(dockerfile), str(candidate)], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            require(result.returncode != 0 and f"APK input verification failed: {expected}" in result.stdout, f"negative replay did not fail at its expected boundary: {failure}\n{result.stdout[-5000:]}")
            print(f"Native offline rejection verified: {failure}")


def capture_inputs(args):
    spec = load_spec()
    require(set(spec["profiles"]) == set(ROLES), "new capture requires all input roles")
    require(args.arch in ARCHES, "unsupported architecture")
    plan = refresh_plan(spec, getattr(args, "baseline", None), getattr(args, "updates", None))
    native = run(["docker", "info", "--format", "{{.Architecture}}"], capture=True)
    require(native in (args.arch, ARCHES[args.arch]), "capture must run on the target native architecture")
    output = args.output.resolve()
    require(not output.exists(), "capture output already exists; use a fresh directory")
    output.mkdir(parents=True)
    (output / "manifests").mkdir()
    transport = Registry()
    record = {"schema_version": 1, "arch": args.arch, "spec_sha256": sha(canonical(spec)), "bases": {}, "profiles": {}}
    if plan is not None:
        record["selective"] = selective_identity(plan)
    base_refs = {}
    for key, source in spec["bases"].items():
        if plan is None:
            index = transport.get(source)
            child = select_platform(index["value"], args.arch)
            source_index = index["raw"]
        else:
            retained_base = plan["lock"]["bases"][key]
            child = retained_base["platforms"][f"linux/{args.arch}"]["digest"]
            source_index = retained_base["source_index"]
        name, _ = pinned_ref(source)
        source_platform_ref = name.split(":")[0] + "@" + child
        if plan is None:
            run(["docker", "pull", "--platform", f"linux/{args.arch}", source_platform_ref])
            base_refs[key] = source_platform_ref
        else:
            base_refs[key] = pull_retained_base(transport, retained_base, args.arch)
        record["bases"][key] = {"source": source, "source_index": source_index, "digest": child, "source_platform_ref": source_platform_ref}
    for role in ROLES:
        profile = spec["profiles"][role]
        base = record["bases"][profile["base"]]
        base_ref = base_refs[profile["base"]]
        directory = output / "snapshots" / role
        directory.mkdir(parents=True)
        with tempfile.TemporaryDirectory(prefix="xirang-retained-") as temp:
            command = ["docker", "run", "--rm", "--platform", f"linux/{args.arch}", "--env", f"INPUT_UID={os.getuid()}", "--env", f"INPUT_GID={os.getgid()}", "--mount", f"type=bind,src={directory},dst=/output", "--mount", f"type=bind,src={CAPTURE},dst=/capture.sh,readonly", "--mount", f"type=bind,src={INSTALLER},dst=/input-install.sh,readonly"]
            if plan is not None:
                role_plan = plan["roles"][role][args.arch]
                archive = Path(temp) / "archive"
                archive.mkdir()
                old_manifest = extract_retained(transport, plan["lock"], role, args.arch, archive)
                require(old_manifest == role_plan["manifest"], "retained archive differs from baseline manifest")
                retained = Path(temp) / "retained"
                (retained / "apks").mkdir(parents=True)
                for package in role_plan["frozen"]:
                    (archive / "apks" / package["file"]).rename(retained / "apks" / package["file"])
                (retained / "solve.txt").write_text("".join(pin + "\n" for pin in role_plan["solve"]))
                command += ["--mount", f"type=bind,src={retained},dst=/retained,readonly"]
            roots = effective_roots(profile, args.arch)
            run(command + [base_ref, "sh", "/capture.sh", *roots])
            if role == "clamav-builder":
                if plan is None:
                    capture_source(directory, profile["source"])
                else:
                    shutil.move(str(archive / "source"), str(directory / "source"))
            manifest = snapshot_manifest(directory, role, args.arch, base["digest"])
            require(manifest["roots"] == roots, "captured manifest roots differ from specification")
            if plan is not None:
                deltas = verify_selective_manifest(manifest, role_plan)
                evidence = {**selective_identity(plan), "carrier": plan["lock"]["profiles"][role]["platforms"][f"linux/{args.arch}"]["ref"], "manifest": old_manifest, "pins": role_plan["pins"], "deltas": deltas}
                write_json(directory / "evidence" / "selective.json", evidence)
                print(json.dumps({"role": role, "arch": args.arch, "selective_deltas": deltas}, sort_keys=True))
        payload_sha256 = prepare_snapshot(directory, manifest)
        replay(directory, role, args.arch, base_ref)
        if role == "cgo-builder":
            replay_failure_cases(directory, role, args.arch, base_ref)
        write_json(output / "manifests" / manifest_name(role, args.arch), manifest)
        record["profiles"][role] = {"base": profile["base"], "roots": roots, "manifest_sha256": sha(canonical(manifest)), "payload_sha256": payload_sha256, "compressed_apk_bytes": sum(x["size"] for x in manifest["apks"]), "package_count": len(manifest["apks"]), "replayed": True}
    write_json(output / "platform.json", record)
    print(json.dumps({"arch": args.arch, "profiles": {k: {f: v[f] for f in ("package_count", "compressed_apk_bytes")} for k, v in record["profiles"].items()}}))


def pull_retained_base(transport, base, arch):
    child = base["platforms"][f"linux/{arch}"]["digest"]
    index = transport.get(base["ref"])
    require(select_platform(index["value"], arch) == child, "retained base index mismatch")
    ref = REGISTRY + "@" + child
    run(["docker", "pull", "--platform", f"linux/{arch}", ref])
    return ref


def selective_identity(plan):
    return {"baseline_lock_sha256": sha(canonical(plan["lock"])), "updates": plan["updates"]}


def extract_retained(transport, lock, role, arch, directory):
    profile = lock["profiles"][role]
    entry = profile["platforms"][f"linux/{arch}"]
    index = transport.get(profile["ref"])
    require(select_platform(index["value"], arch) == entry["ref"].split("@")[1], "retained input index mismatch")
    run(["docker", "pull", "--platform", f"linux/{arch}", entry["ref"]])
    container = run(["docker", "create", entry["ref"], "unused"], capture=True)
    try:
        run(["docker", "cp", container + ":/inputs/.", directory])
    finally:
        run(["docker", "rm", container])
    identity = {"manifest_sha256": entry["manifest_sha256"], "payload_sha256": snapshot_payload_digest(directory)}
    manifest = verify_snapshot(directory, identity, role, arch)
    verify_carrier(transport, entry["ref"], role, arch, identity)
    return manifest


def verify_selective_manifest(manifest, role_plan):
    old = role_plan["manifest"]
    installed = {x["name"]: x for x in manifest["installed"]}
    previous = {x["name"]: x for x in old["installed"]}
    targets = {pin.split("=")[0]: pin.split("=")[1] for pin in role_plan["pins"]}
    for name, version in targets.items():
        require(name in installed and installed[name]["version"] == version, f"selected pin was not installed: {name}={version}")
    for name, package in previous.items():
        if name not in targets or targets[name] == package["version"]:
            require(installed.get(name) == package, f"unapproved retained package drift or removal: {name}")
    actual_apks = {x["name"]: x for x in manifest["apks"]}
    for package in role_plan["frozen"]:
        require(actual_apks.get(package["name"]) == package, f"frozen APK changed or removed: {package['name']}")
    return [{"name": name, "before": previous.get(name), "after": installed.get(name)} for name in sorted(previous.keys() | installed.keys()) if previous.get(name) != installed.get(name)]


def require_platform(record, spec, arch, *, published=False):
    require(isinstance(arch, str) and arch in ARCHES and isinstance(record, dict) and type(record.get("schema_version")) is int and record["schema_version"] == 1 and record.get("arch") == arch and record.get("spec_sha256") == sha(canonical(spec)), "platform snapshot spec/architecture mismatch")
    require(isinstance(record.get("bases"), dict) and isinstance(record.get("profiles"), dict) and set(record["bases"]) == set(spec["bases"]) and set(record["profiles"]) == set(ROLES), "incomplete platform snapshot")
    for key, base in record["bases"].items():
        require(isinstance(base, dict) and {"source", "source_index", "digest", "source_platform_ref"} <= set(base) and isinstance(base["source_index"], str), "invalid platform base")
        require(base["source"] == spec["bases"][key], "base source drift")
        require(sha(base["source_index"].encode()) == pinned_ref(base["source"])[1], "source index bytes mismatch")
        require(select_platform(decode(base["source_index"]), arch) == base["digest"], "source platform digest mismatch")
        source_name, _ = pinned_ref(base["source"])
        require(base["source_platform_ref"] == source_name.split(":")[0] + "@" + base["digest"], "source platform reference mismatch")
        if published or "ref" in base:
            require(base.get("ref") == REGISTRY + "@" + base["digest"], "published base reference differs from source digest")
    for role, profile in record["profiles"].items():
        require(isinstance(profile, dict) and profile.get("base") == BASES[role] and profile.get("roots") == effective_roots(spec["profiles"][role], arch) and profile.get("replayed") is True, "profile has not passed the native replay contract")
        require(digest(profile.get("manifest_sha256")) and digest(profile.get("payload_sha256")), "invalid profile content identity")
        if published or "ref" in profile:
            retained_ref(profile.get("ref"))


def verify_carrier(transport, ref, role, arch, profile):
    retained_ref(ref)
    remote = transport.get(ref)
    config_digest = remote["value"].get("config", {}).get("digest", "")
    require(config_digest.startswith("sha256:") and digest(config_digest[7:]), "input image has no valid config digest")
    config = transport.get(REGISTRY + "@" + config_digest, blob=True)["value"]
    require(config.get("os") == "linux" and config.get("architecture") == arch, "published input image architecture mismatch")
    labels = config.get("config", {}).get("Labels", {})
    expected = {"role": role, "manifest-sha256": profile["manifest_sha256"], "payload-sha256": profile["payload_sha256"]}
    require(all(labels.get("io.xirang.build-inputs." + key) == value for key, value in expected.items()), "published input image content binding mismatch")
    return remote


def validate_security_receipt(path, role, arch, manifest_sha256, *, current_run=False):
    receipt = read_json(path)
    fields = {"arch", "role", "manifest_sha256", "image_id", "report_sha256", "decision", "findings", "run_id", "attempt"}
    require(isinstance(receipt, dict) and set(receipt) == fields, "invalid security receipt fields")
    require(receipt["role"] == role and receipt["arch"] == arch and receipt["manifest_sha256"] == manifest_sha256 and digest(manifest_sha256), "security receipt identity mismatch")
    require(isinstance(receipt["image_id"], str) and receipt["image_id"].startswith("sha256:") and digest(receipt["image_id"][7:]) and digest(receipt["report_sha256"]), "invalid security receipt digest")
    require(all(isinstance(receipt[k], str) and re.fullmatch(r"[1-9][0-9]*", receipt[k]) for k in ("run_id", "attempt")), "invalid security receipt run identity")
    if current_run:
        require(receipt["run_id"] == os.environ.get("GITHUB_RUN_ID") and receipt["attempt"] == os.environ.get("GITHUB_RUN_ATTEMPT"), "security receipt is from another workflow run or attempt")
    require(receipt["decision"] in ("PASS", "UPSTREAM_PENDING") and isinstance(receipt["findings"], list), "security scan did not pass")
    if receipt["decision"] == "PASS":
        require(not receipt["findings"], "passing security receipt contains findings")
    else:
        require(receipt["findings"], "pending security receipt has no findings")
        for finding in receipt["findings"]:
            require(isinstance(finding, dict) and finding.get("Severity") == "HIGH" and finding.get("status") == "UPSTREAM_PENDING" and digest(finding.get("index_sha256")) and all(isinstance(finding.get(k), str) and finding[k] for k in ("VulnerabilityID", "PkgName", "InstalledVersion", "FixedVersion", "available")), "invalid pending security finding")
    return receipt


def validate_platform_security(directory, record, arch, *, check_image=False):
    receipts = {}
    for role in ROLES:
        profile = record["profiles"][role]
        path = directory / "security" / f"{role}.json"
        receipt = validate_security_receipt(path, role, arch, profile["manifest_sha256"], current_run=True)
        if check_image:
            image = f"xirang-build-inputs:{role}-{arch}"
            require(run(["docker", "image", "inspect", "--format", "{{.Id}}", image], capture=True) == receipt["image_id"], "security receipt image differs from replay image")
        receipts[role] = receipt
    return receipts


def validate_development_only(lock):
    if "development_only" not in lock:
        return
    restrictions = lock["development_only"]
    require(isinstance(restrictions, dict) and restrictions and set(restrictions) <= {f"linux/{arch}" for arch in ARCHES}, "invalid development-only platforms")
    for platform, entries in restrictions.items():
        require(isinstance(entries, dict) and entries and set(entries) <= set(lock["profiles"]), "invalid development-only roles")
        for role, entry in entries.items():
            require(isinstance(entry, dict) and set(entry) == {"manifest_sha256", "evidence_sha256"} and isinstance(entry["evidence_sha256"], str) and HEX.fullmatch(entry["evidence_sha256"]) is not None and entry["manifest_sha256"] == lock["profiles"][role]["platforms"][platform]["manifest_sha256"] and digest(entry["manifest_sha256"]), "invalid development-only evidence identity")


def validate_development_evidence(lock, directory):
    for platform, entries in lock.get("development_only", {}).items():
        arch = platform.split("/", 1)[1]
        for role, entry in entries.items():
            path = directory / "security" / arch / f"{role}.json"
            receipt = validate_security_receipt(path, role, arch, entry["manifest_sha256"])
            require(receipt["decision"] == "UPSTREAM_PENDING" and sha(path.read_bytes()) == entry["evidence_sha256"], "development-only security evidence mismatch")


def publish_platform(args):
    output = args.output.resolve()
    spec = load_spec()
    record = read_json(output / "platform.json")
    arch = record["arch"]
    require_platform(record, spec, arch)
    plan = refresh_plan(spec, getattr(args, "baseline", None), getattr(args, "updates", None))
    if plan is None:
        require("selective" not in record, "selective platform requires its baseline and updates at publication")
    else:
        require(record.get("selective") == selective_identity(plan), "platform selective baseline or updates mismatch")
    receipts = validate_platform_security(output, record, arch, check_image=True)
    transport = Registry()
    for role, profile in record["profiles"].items():
        manifest = verify_snapshot(output / "snapshots" / role, profile, role, arch)
        listed = validate_manifest(read_json(output / "manifests" / manifest_name(role, arch)), role, arch)
        require(manifest == listed and manifest["roots"] == effective_roots(spec["profiles"][role], arch) and manifest["base_source_digest"] == record["bases"][BASES[role]]["digest"], "snapshot manifest differs from platform record")
        if plan is not None:
            verify_selective_manifest(manifest, plan["roles"][role][arch])
        if receipts[role]["decision"] == "UPSTREAM_PENDING":
            require(plan is not None and manifest == plan["roles"][role][arch]["manifest"], "pending scan requires an unchanged selective baseline manifest")
            with tempfile.TemporaryDirectory(prefix="xirang-pending-carrier-") as temp:
                directory = Path(temp)
                old = extract_retained(transport, plan["lock"], role, arch, directory)
                require(old == manifest, "pending carrier differs from baseline manifest")
                profile["payload_sha256"] = snapshot_payload_digest(directory)
            profile["ref"] = plan["lock"]["profiles"][role]["platforms"][f"linux/{arch}"]["ref"]
            verify_carrier(transport, profile["ref"], role, arch, profile)
    auth = Path(os.environ.get("DOCKER_CONFIG", str(Path.home() / ".docker"))) / "config.json"
    require(auth.is_file(), "Docker registry login is required before publishing inputs")
    for key, base in record["bases"].items():
        tag = f"{REGISTRY}:base-{key}-{arch}-{base['digest'].removeprefix('sha256:')}"
        existing = transport.get(tag, missing=True)
        require(existing is None or existing["digest"] == base["digest"], "immutable base tag collision")
        if existing is None:
            source_ref = REGISTRY + "@" + base["digest"] if "selective" in record else base["source_platform_ref"]
            run(["skopeo", "copy", "--preserve-digests", "--authfile", auth, "docker://" + source_ref, "docker://" + tag])
        require(transport.get(tag)["digest"] == base["digest"], "retained base digest differs from upstream")
        base["ref"] = REGISTRY + "@" + base["digest"]
    for role, profile in record["profiles"].items():
        if receipts[role]["decision"] == "UPSTREAM_PENDING":
            continue
        directory = output / "snapshots" / role
        tag = f"{REGISTRY}:inputs-{role}-{arch}-{profile['payload_sha256']}"
        with tempfile.TemporaryDirectory(prefix="xirang-input-carrier-") as temp:
            dockerfile = Path(temp) / "Dockerfile"
            labels = {"role": role, "manifest-sha256": profile["manifest_sha256"], "payload-sha256": profile["payload_sha256"]}
            directories = {"apks", "evidence", "source"} if role == "clamav-builder" else {"apks", "evidence"}
            require({p.name for p in directory.iterdir() if p.is_dir()} == directories, "unexpected archive directory")
            metadata_files = sorted(p.name for p in directory.iterdir() if p.is_file())
            # Keep large APK and source bytes in separate reusable layers.
            source_copy = "COPY source/ /inputs/source/\n" if role == "clamav-builder" else ""
            dockerfile.write_text("FROM scratch\nCOPY apks/ /inputs/apks/\nCOPY evidence/ /inputs/evidence/\n" + source_copy + "COPY " + json.dumps(metadata_files + ["/inputs/"]) + "\nLABEL org.opencontainers.image.source=\"https://github.com/xiangnan0811/xirang\"\n" + "".join(f'LABEL io.xirang.build-inputs.{key}="{value}"\n' for key, value in labels.items()))
            build = ["docker", "buildx", "build", "--no-cache", "--platform", f"linux/{arch}", "--output", "type=docker,rewrite-timestamp=true", "--provenance=false", "--build-arg", "SOURCE_DATE_EPOCH=0", "-f", dockerfile, "-t", tag, directory]
            run(build)
            image_id = run(["docker", "image", "inspect", "--format", "{{.Id}}", tag], capture=True)
            run(build)
            require(run(["docker", "image", "inspect", "--format", "{{.Id}}", tag], capture=True) == image_id, "uncached carrier builds produced different layer/config identities")
        existing = transport.get(tag, missing=True)
        require(existing is None or existing["value"].get("config", {}).get("digest") == image_id, "immutable input tag collision")
        if existing is None:
            run(["docker", "push", tag])
        remote = transport.get(tag)
        require(remote["value"].get("config", {}).get("digest") == image_id, "published input image mismatch")
        profile["ref"] = REGISTRY + "@" + remote["digest"]
        verify_carrier(transport, profile["ref"], role, arch, profile)
    record["security_sha256"] = {role: sha((output / "security" / f"{role}.json").read_bytes()) for role in ROLES}
    write_json(output / "platform.json", record)


def create_index(transport, category, name, children):
    for ref in children.values():
        retained_ref(ref)
    content_id = sha(canonical(children))
    tag = f"{REGISTRY}:{category}-{name}-{content_id}"
    existing = transport.get(tag, missing=True)
    if existing is None:
        run(["docker", "buildx", "imagetools", "create", "--tag", tag, *[children[f"linux/{arch}"] for arch in ARCHES]])
        existing = transport.get(tag)
    expected = {platform: ref.split("@")[1] for platform, ref in children.items()}
    actual = {f"linux/{arch}": select_platform(existing["value"], arch) for arch in ARCHES}
    require(actual == expected and len(existing["value"]["manifests"]) == 2, "immutable input index collision")
    return REGISTRY + "@" + existing["digest"]


def worker_projection(lock):
    return {"schema_version": 1, "inputs": [{"role": role, "platform": f"linux/{arch}", "manifest_sha256": lock["profiles"][role]["platforms"][f"linux/{arch}"]["manifest_sha256"]} for role in WORKER_ROLES for arch in ARCHES]}


def projection_bytes(lock):
    return (json.dumps(worker_projection(lock), separators=(",", ":")) + "\n").encode()


def worker_package_bytes(lock):
    packages = []
    for role in WORKER_ROLES:
        profile = lock["profiles"][role]
        versions = {arch: dict(pin.split("=", 1) for pin in effective_roots(profile, arch))
                    for arch in ARCHES}
        for name, amd64 in versions["amd64"].items():
            arm64 = versions["arm64"][name]
            package = {"name": name, "version": amd64 if arm64 == amd64 else "",
                       "runtime": role == "worker-runtime"}
            if amd64 != arm64:
                package["platform_versions"] = {"linux/amd64": amd64, "linux/arm64": arm64}
            packages.append(package)
    packages.sort(key=lambda row: (row["name"], row["runtime"]))
    return (json.dumps(packages, separators=(",", ":")) + "\n").encode()


def assemble(args):
    spec = load_spec()
    records = {}
    security = {}
    plan = refresh_plan(spec, getattr(args, "baseline", None), getattr(args, "updates", None))
    for arch in ARCHES:
        record = read_json(args.input_dir / arch / "platform.json")
        require_platform(record, spec, arch, published=True)
        if plan is None:
            require("selective" not in record, "selective platform requires its baseline and updates at assembly")
        else:
            require(record.get("selective") == selective_identity(plan), "platform selective baseline or updates mismatch")
        security[arch] = validate_platform_security(args.input_dir / arch, record, arch)
        identities = record.get("security_sha256")
        require(isinstance(identities, dict) and set(identities) == set(ROLES) and all(digest(identities[role]) and identities[role] == sha((args.input_dir / arch / "security" / f"{role}.json").read_bytes()) for role in ROLES), "published security receipt identity mismatch")
        for role in ROLES:
            manifest = validate_manifest(read_json(args.input_dir / arch / "manifests" / manifest_name(role, arch)), role, arch)
            require(sha(canonical(manifest)) == record["profiles"][role]["manifest_sha256"] and manifest["roots"] == effective_roots(spec["profiles"][role], arch) and manifest["base_source_digest"] == record["bases"][BASES[role]]["digest"], "platform manifest differs from specification or published input")
            if plan is not None:
                verify_selective_manifest(manifest, plan["roles"][role][arch])
            if security[arch][role]["decision"] == "UPSTREAM_PENDING":
                require(plan is not None and manifest == plan["roles"][role][arch]["manifest"] and record["profiles"][role]["ref"] == plan["lock"]["profiles"][role]["platforms"][f"linux/{arch}"]["ref"], "pending scan requires the unchanged baseline carrier")
        records[arch] = record
    output = args.output.resolve()
    require(not output.exists(), "candidate output already exists")
    (output / "manifests").mkdir(parents=True)
    transport = Registry()
    lock = {"schema_version": spec["schema_version"], "registry": REGISTRY, "spec_sha256": sha(canonical(spec)), "bases": {}, "profiles": {}}
    for key, source in spec["bases"].items():
        indices = {record["bases"][key]["source_index"] for record in records.values()}
        require(len(indices) == 1, "architectures resolved different source index bytes")
        children = {f"linux/{arch}": records[arch]["bases"][key]["ref"] for arch in ARCHES}
        lock["bases"][key] = {"source": source, "source_index": indices.pop(), "ref": create_index(transport, "base", key, children), "platforms": {f"linux/{arch}": {"digest": records[arch]["bases"][key]["digest"]} for arch in ARCHES}}
    for role in ROLES:
        children = {f"linux/{arch}": records[arch]["profiles"][role]["ref"] for arch in ARCHES}
        platforms = {}
        for arch in ARCHES:
            profile = records[arch]["profiles"][role]
            verify_carrier(transport, profile["ref"], role, arch, profile)
            manifest = validate_manifest(read_json(args.input_dir / arch / "manifests" / manifest_name(role, arch)), role, arch)
            require(sha(canonical(manifest)) == profile["manifest_sha256"] and manifest["base_source_digest"] == records[arch]["bases"][BASES[role]]["digest"], "manifest and published input differ")
            write_json(output / "manifests" / manifest_name(role, arch), manifest)
            platforms[f"linux/{arch}"] = {k: profile[k] for k in ("ref", "manifest_sha256", "compressed_apk_bytes", "package_count")}
        lock["profiles"][role] = {**spec["profiles"][role], "ref": create_index(transport, "inputs", role, children), "platforms": platforms}
    restrictions = {}
    for arch in ARCHES:
        for role in ROLES:
            if security[arch][role]["decision"] == "UPSTREAM_PENDING":
                source = args.input_dir / arch / "security" / f"{role}.json"
                target = output / "security" / arch / f"{role}.json"
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(source.read_bytes())
                restrictions.setdefault(f"linux/{arch}", {})[role] = {"manifest_sha256": records[arch]["profiles"][role]["manifest_sha256"], "evidence_sha256": sha(target.read_bytes())}
    if restrictions:
        lock["development_only"] = restrictions
    write_json(output / "lock.json", lock)
    (output / "worker-inputs.json").write_bytes(projection_bytes(lock))
    write_json(output / "refs.json", {field: {key: item["ref"] for key, item in lock[field].items()} for field in ("bases", "profiles")})
    validate_lock(lock, output / "manifests", spec)
    validate_development_evidence(lock, output)
    print(f"Verified native dual-architecture input candidate: {output}")


def validate_lock(lock, manifests, spec=None):
    require(isinstance(lock, dict) and set(lock) in ({"schema_version", "registry", "spec_sha256", "bases", "profiles"}, {"schema_version", "registry", "spec_sha256", "bases", "profiles", "development_only"}) and type(lock["schema_version"]) is int and lock["schema_version"] in (1, 2) and lock["registry"] == REGISTRY, "invalid input lock schema")
    require(digest(lock["spec_sha256"]), "invalid spec identity")
    require(isinstance(lock["profiles"], dict), "invalid input lock profiles")
    roles = set(lock["profiles"])
    require(roles in (set(LEGACY_ROLES), set(ROLES)), "incomplete input lock")
    if spec is not None:
        validate_spec(spec)
        require(roles <= set(spec["profiles"]), "input roles differ from specification")
        lock_spec = spec
        if roles == set(LEGACY_ROLES):
            lock_spec = {**spec, "profiles": {role: spec["profiles"][role] for role in LEGACY_ROLES}}
        require(lock["schema_version"] == lock_spec["schema_version"] and lock["spec_sha256"] == sha(canonical(lock_spec)), "input requirements changed without a new verified snapshot")
    require(isinstance(lock["bases"], dict) and set(lock["bases"]) == {"go", "node", "nginx", "alpine"}, "incomplete input lock")
    for key, base in lock["bases"].items():
        require(isinstance(base, dict) and set(base) == {"source", "source_index", "ref", "platforms"} and isinstance(base["source_index"], str), "unknown base lock field")
        _, expected = pinned_ref(base["source"])
        retained_ref(base["ref"])
        require(sha(base["source_index"].encode()) == expected, "upstream index evidence does not match pinned digest")
        platform_record(base["platforms"])
        for arch in ARCHES:
            require(isinstance(base["platforms"][f"linux/{arch}"], dict) and set(base["platforms"][f"linux/{arch}"]) == {"digest"} and base["platforms"][f"linux/{arch}"]["digest"] == select_platform(decode(base["source_index"]), arch), "incorrect retained platform identity")
        if spec is not None:
            require(base["source"] == spec["bases"][key], "base specification drift")
    has_overrides = False
    for role, profile in lock["profiles"].items():
        fields = {"base", "roots", "ref", "platforms", "source"} if role == "clamav-builder" else {"base", "roots", "ref", "platforms"}
        require(isinstance(profile, dict) and set(profile) in (fields, fields | {"platform_overrides"}) and profile["base"] == BASES[role], "invalid profile lock")
        if role == "clamav-builder":
            require(profile["source"] == CLAMAV_SOURCE, "invalid ClamAV source identity")
        effective_roots(profile, "amd64")
        has_overrides |= "platform_overrides" in profile
        retained_ref(profile["ref"])
        platform_record(profile["platforms"])
        if spec is not None:
            expected = spec["profiles"][role]
            require(profile["roots"] == expected["roots"] and profile.get("platform_overrides") == expected.get("platform_overrides"), "root package specification drift")
        for arch in ARCHES:
            entry = profile["platforms"][f"linux/{arch}"]
            require(isinstance(entry, dict) and set(entry) == {"ref", "manifest_sha256", "compressed_apk_bytes", "package_count"}, "invalid profile platform fields")
            retained_ref(entry["ref"])
            manifest = validate_manifest(read_json(manifests / manifest_name(role, arch)), role, arch)
            require(sha(canonical(manifest)) == entry["manifest_sha256"], "input manifest digest mismatch")
            require(manifest["roots"] == effective_roots(profile, arch) and manifest["base_source_digest"] == lock["bases"][BASES[role]]["platforms"][f"linux/{arch}"]["digest"], "manifest source binding mismatch")
            if role == "clamav-builder":
                require(manifest["source"] == profile["source"], "manifest source identity mismatch")
            require(manifest["installer_sha256"] == sha(INSTALLER.read_bytes()), "installer changed without capturing and validating new inputs")
            require(type(entry["package_count"]) is int and entry["package_count"] == len(manifest["apks"]) and type(entry["compressed_apk_bytes"]) is int and entry["compressed_apk_bytes"] == sum(x["size"] for x in manifest["apks"]), "snapshot size accounting mismatch")
    validate_development_only(lock)
    require((lock["schema_version"] == 2) == has_overrides, "lock schema does not match platform overrides")
    if lock["schema_version"] == 2:
        embedded = {"schema_version": 2, "registry": lock["registry"],
                    "bases": {key: base["source"] for key, base in lock["bases"].items()},
                    "profiles": {role: {key: value for key, value in profile.items() if key not in ("ref", "platforms")}
                                 for role, profile in lock["profiles"].items()}}
        validate_spec(embedded)
        require(lock["spec_sha256"] == sha(canonical(embedded)), "lock specification identity mismatch")
    return lock


def reject_direct_apk_commands(text):
    instructions = "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))
    # Global apk options may precede the subcommand. All package operations
    # belong inside the verified installer, so consumers need no apk executable.
    require(not re.search(r"(?<![A-Za-z0-9_.-])apk(?:\.static)?(?=$|[^A-Za-z0-9_./-])", instructions), "Dockerfile contains a direct APK command outside the offline installer")


# Direct installer instructions have one canonical shape, so verifying the
# complete instruction also rules out extra commands, mounts and shell branches.
def render_root_instruction(role, profile):
    roots = {arch: effective_roots(profile, arch) for arch in ARCHES}
    mount = f"RUN --network=none --mount=from={role}-inputs,source=/inputs,target=/build-inputs"
    install = f'sh /build-inputs/install.sh {role} "$TARGETARCH" --'
    normalize = role == "core-runtime"
    if normalize:
        mount += ' \\\n    --mount=type=bind,source=scripts/normalize-runtime.sh,target=/tmp/normalize-runtime.sh'
    begin = 'sh /tmp/normalize-runtime.sh begin && \\\n    ' if normalize else ''
    end = ' && \\\n    sh /tmp/normalize-runtime.sh core' if normalize else ''
    if roots["amd64"] == roots["arm64"]:
        if role == "clamav-builder":
            return f'{mount} {install} ' + " ".join(roots["amd64"])
        return f'{mount} \\\n    {begin}{install} \\\n' + " \\\n".join(f"      {pin}" for pin in roots["amd64"]) + end
    branches = []
    for arch in ARCHES:
        branches.append(f'      {arch}) set -- ' + " ".join(roots[arch]) + ' ;; \\\n')
    branch_end = ' &&' if normalize else ';'
    return (f'{mount} \\\n    {begin}case "$TARGETARCH" in \\\n' + "".join(branches)
            + '      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \\\n'
            + f'    esac{branch_end} \\\n    {install} "$@"' + end)


def docker_instructions(text):
    """Return logical instructions with their byte offsets and stage context."""
    lines = text.splitlines(keepends=True)
    result = []
    offset = 0
    stage = -1
    index = 0
    while index < len(lines):
        start = offset
        line = lines[index]
        offset += len(line)
        index += 1
        if not line.strip() or line.lstrip().startswith("#"):
            continue
        parts = [line]
        while parts[-1].rstrip("\r\n").rstrip().endswith("\\"):
            require(index < len(lines), "unterminated Dockerfile instruction")
            line = lines[index]
            parts.append(line)
            offset += len(line)
            index += 1
        instruction = "".join(parts).rstrip("\r\n")
        normalized = re.sub(r"\s+", " ", re.sub(r"\\\r?\n[ \t]*", " ", instruction)).strip()
        if re.match(r"(?i)^FROM\s", normalized):
            stage += 1
        result.append((start, start + len(instruction), stage, normalized))
    return result


def root_roles(image, lock):
    require(image in ("core", "worker"), "unknown Dockerfile image")
    require(isinstance(lock, dict) and type(lock.get("schema_version")) is int
            and lock["schema_version"] in (1, 2) and isinstance(lock.get("profiles"), dict),
            "invalid input lock root policy")
    roles = (["cgo-builder", "supercronic-builder", "core-runtime"]
             if image == "core" else ["cgo-builder", "worker-runtime"])
    if image == "core" and "clamav-builder" in lock["profiles"]:
        roles.append("clamav-builder")
    for role in roles:
        require(role in lock["profiles"] and isinstance(lock["profiles"][role], dict), f"missing {role} root policy")
        profile = lock["profiles"][role]
        require(lock["schema_version"] == 2 or "platform_overrides" not in profile,
                "schema 1 cannot contain platform overrides")
        for arch in ARCHES:
            effective_roots(profile, arch)
    return roles


def root_instruction_spans(text, image, lock):
    roles = root_roles(image, lock)
    instructions = docker_instructions(text)
    found = {}
    args = {}
    expected = {docker_instructions(render_root_instruction(role, lock["profiles"][role]))[0][3]: role
                for role in roles}
    for start, end, stage, instruction in instructions:
        if re.match(r"(?i)^ARG TARGETARCH(?:\s|=|$)", instruction):
            args.setdefault(stage, []).append((start, instruction))
        if "/build-inputs/install.sh" not in instruction and "target=/build-inputs" not in instruction:
            continue
        require(instruction in expected, "Dockerfile has an invalid offline root instruction")
        role = expected[instruction]
        require(role not in found and stage >= 0, f"duplicate or misplaced {role} root instruction")
        found[role] = (start, end, stage)
    require(set(found) == set(roles), "Dockerfile is missing an offline root instruction")
    for role, (start, _, stage) in found.items():
        require(len(args.get(stage, [])) == 1 and args[stage][0][0] < start
                and re.fullmatch(r"(?i)ARG TARGETARCH", args[stage][0][1]),
                f"{role} requires one preceding stage ARG TARGETARCH")
    return found


def verify_dockerfile_roots(text, image, lock):
    root_instruction_spans(text, image, lock)
    reject_direct_apk_commands(text)


def rewrite_dockerfile_roots(text, image, previous, lock):
    spans = root_instruction_spans(text, image, previous)
    require(set(spans) == set(root_roles(image, lock)), "candidate changes Dockerfile root roles")
    for role, (start, end, _) in sorted(spans.items(), key=lambda item: item[1][0], reverse=True):
        text = text[:start] + render_root_instruction(role, lock["profiles"][role]) + text[end:]
    verify_dockerfile_roots(text, image, lock)
    return text


def verify_dockerfile(args):
    lock = read_json(args.lock)
    verify_dockerfile_roots(args.dockerfile.read_text(), args.image, lock)
    if args.runtime_arch:
        require(args.image == "worker", "runtime pins require the Worker Dockerfile")
        print(*effective_roots(lock["profiles"]["worker-runtime"], args.runtime_arch), sep="\n")
    else:
        print("Dockerfile offline root inputs verified")


def verify_bundled_consumer(text):
    instruction = ('RUN --network=none --mount=from=core-runtime-inputs,source=/inputs,target=/core-inputs \\\n'
                   '    --mount=from=worker-runtime-inputs,source=/inputs,target=/worker-inputs \\\n'
                   '    --mount=type=bind,source=scripts/install-bundled-worker-inputs.sh,target=/tmp/install-bundled-worker-inputs.sh \\\n'
                   '    --mount=type=bind,source=scripts/normalize-runtime.sh,target=/tmp/normalize-runtime.sh \\\n'
                   '    sh /tmp/normalize-runtime.sh begin && \\\n'
                   '    sh /tmp/install-bundled-worker-inputs.sh "$TARGETARCH" /core-inputs /worker-inputs && \\\n'
                   '    sh /tmp/normalize-runtime.sh worker')
    helper = ROOT / "scripts/install-bundled-worker-inputs.sh"
    require(helper.is_file() and not helper.is_symlink(), "missing bundled Worker input helper")
    normalizer = ROOT / "scripts/normalize-runtime.sh"
    require(normalizer.is_file() and not normalizer.is_symlink(), "missing runtime normalization helper")
    require(re.search(r"^" + re.escape(instruction) + r"$", text, re.M) is not None, "Dockerfile does not replay the locked bundled Worker inputs offline")



def verify_clamav_consumer(text, lock, *, required=False):
    instructions = "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))
    used = "clamav-builder" in instructions
    if required and "clamav-builder" in lock["profiles"]:
        require(used, "Dockerfile omits locked clamav-builder input")
    if used:
        require("clamav-builder" in lock["profiles"], "Dockerfile consumes an unlocked clamav-builder input")
        profile = lock["profiles"]["clamav-builder"]
        require(re.search(r"^FROM " + re.escape(profile["ref"]) + r" AS clamav-builder-inputs$", instructions, re.M), "Dockerfile does not consume locked clamav-builder input")


def verify_runtime_stages(text, lock):
    # The verified transactions must feed the published image, not an unused stage.
    stages = []
    for _, _, _, line in docker_instructions(text):
        if line.upper().startswith('FROM '):
            stages.append([])
        if stages:
            stages[-1].append(line)
    bases = lock['bases']
    expected = [f"FROM {bases['nginx']['ref']} AS runtime-installed",
                f"FROM {bases['alpine']['ref']} AS runtime-normalized",
                'FROM scratch AS bundled-runtime', 'FROM bundled-runtime']
    require([s[0] for s in stages[-4:]] == expected, 'unexpected runtime stage chain')
    installed, normalized, runtime, _ = stages[-4:]
    require(len(installed) == 4 and 'sh /build-inputs/install.sh core-runtime ' in installed[2]
            and 'sh /tmp/install-bundled-worker-inputs.sh ' in installed[3], 'missing ordered runtime transactions')
    require(normalized[1:2] == ['COPY --from=runtime-installed / /rootfs/'], 'missing installed runtime tree')
    copies = ['COPY --from=runtime-normalized /rootfs/ /']
    copies.extend(f'COPY --link --from=runtime-normalized /{name}/ /' for name in ('fonts', 'tessdata', 'office'))
    copies.extend(f'COPY --link --from=scanner-seed /{name}/ /' for name in ('main', 'bytecode', 'daily'))
    require(runtime[-len(copies):] == copies, 'missing normalized runtime or scanner layers')


def verify_scanner_consumer(text):
    instructions = "\n".join(line for line in text.splitlines() if not line.lstrip().startswith("#"))
    stage = r"^FROM --platform=linux/amd64 docker\.io/clamav/clamav@sha256:[a-f0-9]{64} AS scanner-definitions$"
    require(len(re.findall(stage, instructions, re.M)) == 1, "scanner definition seed must be one pinned official amd64 image")
    require(len(re.findall(r"\bscanner-definitions\b", instructions)) == 2, "scanner definition input must only supply the CVD mount")
    require("--mount=from=scanner-definitions,source=/var/lib/clamav,target=/run/xirang-build/cvd" in instructions,
            "scanner definitions must be consumed only as CVD build input")


def verify(args):
    lock_path = args.lock.resolve()
    lock = validate_lock(read_json(lock_path), lock_path.parent / "manifests", load_spec(args.spec))
    validate_development_evidence(lock, lock_path.parent)
    if getattr(args, "for_release", False):
        require("development_only" not in lock, "development-only input lock cannot be published; recapture all roles strictly")
    if not args.candidate:
        require(WORKER_PROJECTION.read_bytes() == projection_bytes(lock), "Worker embedded inputs differ from the canonical lock projection")
        require(WORKER_PROJECTION.with_name("production_apk_packages.json").read_bytes() == worker_package_bytes(lock),
                "Worker package inventory differs from locked platform versions")
        core = (ROOT / "deploy/allinone/Dockerfile").read_text()
        worker = (ROOT / "deploy/worker/Dockerfile").read_text()
        for text, required_bases, required_roles in ((core, ("node", "go", "nginx"), ("cgo-builder", "supercronic-builder", "core-runtime", "worker-runtime")), (worker, ("go", "alpine"), ("cgo-builder", "worker-runtime"))):
            verify_clamav_consumer(text, lock, required=text is core)
            for key in required_bases:
                require(re.search(r"^FROM " + re.escape(lock["bases"][key]["ref"]) + r"(?:\s|$)", text, re.M), f"Dockerfile does not consume retained {key} base")
            for role in required_roles:
                require(re.search(r"^FROM " + re.escape(lock["profiles"][role]["ref"]) + r" AS " + re.escape(role + "-inputs") + r"$", text, re.M), f"Dockerfile does not consume locked {role} input")
            verify_dockerfile_roots(text, "core" if text is core else "worker", lock)
        verify_bundled_consumer(core)
        verify_runtime_stages(core, lock)
        verify_scanner_consumer(core)
    print("Build input lock, full transaction manifests and consumer identities verified")


def adopt(args):
    directory = args.candidate.resolve()
    lock = validate_lock(read_json(directory / "lock.json"), directory / "manifests", load_spec())
    validate_development_evidence(lock, directory)
    require((directory / "worker-inputs.json").read_bytes() == projection_bytes(lock), "candidate Worker projection mismatch")
    # Validate all candidate bytes before modifying any consumer file.
    replacements = []
    previous = read_json(LOCK)
    for image, path in (("core", ROOT / "deploy/allinone/Dockerfile"), ("worker", ROOT / "deploy/worker/Dockerfile")):
        text = rewrite_dockerfile_roots(path.read_text(), image, previous, lock)
        for key, base in lock["bases"].items():
            for original in (base["source"],):
                text = re.sub(r"(?m)^FROM " + re.escape(original) + r"(?=\s|$)", "FROM " + base["ref"], text)
        for category in ("bases", "profiles"):
            for key, value in previous[category].items():
                text = re.sub(r"(?m)^FROM " + re.escape(value["ref"]) + r"(?=\s|$)", "FROM " + lock[category][key]["ref"], text)
        replacements.append((path, text))
    for role in lock["profiles"]:
        for arch in ARCHES:
            source = directory / "manifests" / manifest_name(role, arch)
            target = LOCK.parent / "manifests" / source.name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(source.read_bytes())
    for platform, entries in lock.get("development_only", {}).items():
        arch = platform.split("/", 1)[1]
        for role in entries:
            source = directory / "security" / arch / f"{role}.json"
            target = LOCK.parent / "security" / arch / source.name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(source.read_bytes())
    write_json(LOCK, lock)
    WORKER_PROJECTION.write_bytes(projection_bytes(lock))
    WORKER_PROJECTION.with_name("production_apk_packages.json").write_bytes(worker_package_bytes(lock))
    for path, text in replacements:
        path.write_text(text)
    print("Adopted verified input lock, Worker projections and Dockerfile roots; run the consumer checks")


def audit(args):
    lock = validate_lock(read_json(args.lock), args.lock.parent / "manifests", load_spec(args.spec))
    validate_development_evidence(lock, args.lock.parent)
    require(args.arch in ARCHES, "unsupported architecture")
    native = run(["docker", "info", "--format", "{{.Architecture}}"], capture=True)
    require(native in (args.arch, ARCHES[args.arch]), "audit must run on the target native architecture")
    output = args.output.resolve()
    require(not output.exists(), "audit output already exists")
    output.mkdir(parents=True)
    transport = Registry()
    for base in lock["bases"].values():
        pull_retained_base(transport, base, args.arch)
    for role in lock["profiles"]:
        directory = output / role
        directory.mkdir()
        extract_retained(transport, lock, role, args.arch, directory)
        base_digest = lock["bases"][BASES[role]]["platforms"][f"linux/{args.arch}"]["digest"]
        replay(directory, role, args.arch, REGISTRY + "@" + base_digest)
    print(f"Retained {args.arch} inputs passed fresh offline replay")


def report(args):
    lock = validate_lock(read_json(args.lock), args.lock.parent / "manifests")
    transport = Registry()
    pending = [x["ref"] for category in ("bases", "profiles") for x in lock[category].values()]
    seen = {}
    manifests = set()
    while pending:
        ref = pending.pop()
        image_digest = ref.split("@")[1]
        if image_digest in manifests:
            continue
        remote = transport.get(ref)
        manifests.add(image_digest)
        seen[image_digest] = len(remote["raw"].encode())
        for child in remote["value"].get("manifests", []):
            pending.append(REGISTRY + "@" + child["digest"])
        for descriptor in remote["value"].get("layers", []) + ([remote["value"]["config"]] if "config" in remote["value"] else []):
            require(type(descriptor["size"]) is int and descriptor["size"] >= 0, "invalid registry descriptor size")
            if descriptor["digest"] in seen:
                require(seen[descriptor["digest"]] == descriptor["size"], "inconsistent shared blob size")
            seen[descriptor["digest"]] = descriptor["size"]
    value = {"schema_version": 1, "referenced_unique_registry_bytes": sum(seen.values()), "referenced_unique_blobs": len(seen), "compressed_apk_bytes": {role: {p: x["compressed_apk_bytes"] for p, x in profile["platforms"].items()} for role, profile in lock["profiles"].items()}, "protected_refs": sorted(x["ref"] for category in ("bases", "profiles") for x in lock[category].values()), "deletion_policy": "No automated deletion. Preserve every input referenced by retained source releases/branches."}
    if args.output:
        write_json(args.output, value)
    print(json.dumps(value, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    for command in ("capture", "publish-platform", "assemble", "verify", "adopt", "audit", "report", "preflight", "verify-dockerfile"):
        child = commands.add_parser(command)
        if command in ("capture", "audit"):
            child.add_argument("--arch", choices=ARCHES, required=True)
        if command in ("capture", "publish-platform", "assemble", "audit"):
            child.add_argument("--output", type=Path, required=True)
        if command == "assemble":
            child.add_argument("--input-dir", type=Path, required=True)
        if command in ("verify", "audit", "report"):
            child.add_argument("--lock", type=Path, default=LOCK)
        if command == "verify-dockerfile":
            child.add_argument("--dockerfile", type=Path, required=True)
            child.add_argument("--image", choices=("worker", "core"), required=True)
            child.add_argument("--runtime-arch", choices=ARCHES)
            child.add_argument("--lock", type=Path, required=True)
        if command in ("verify", "audit", "preflight"):
            child.add_argument("--spec", type=Path, default=SPEC)
        if command in ("preflight", "capture", "publish-platform", "assemble"):
            child.add_argument("--baseline", type=Path)
            child.add_argument("--updates", type=Path)
        if command == "verify":
            mode = child.add_mutually_exclusive_group()
            mode.add_argument("--candidate", action="store_true")
            mode.add_argument("--for-release", action="store_true", help="reject development-only inputs before publishing images")
        if command == "adopt":
            child.add_argument("--candidate", type=Path, required=True)
        if command == "report":
            child.add_argument("--output", type=Path)
    args = parser.parse_args()
    functions = {"capture": capture_inputs, "publish-platform": publish_platform, "assemble": assemble, "verify": verify, "adopt": adopt, "audit": audit, "report": report, "preflight": preflight, "verify-dockerfile": verify_dockerfile}
    try:
        functions[args.command](args)
    except (InvalidInput, OSError, KeyError, TypeError, json.JSONDecodeError, subprocess.CalledProcessError) as error:
        print(f"build-inputs: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
