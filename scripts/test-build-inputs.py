#!/usr/bin/env python3
"""Failure boundaries for the build-input trust and identity contracts."""
import contextlib
import copy
import gzip
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import tempfile
import subprocess
import tarfile
import types
import unittest
from unittest import mock
import urllib.error
import urllib.request

module_spec = importlib.util.spec_from_file_location("build_inputs", Path(__file__).with_name("build-inputs.py"))
bi = importlib.util.module_from_spec(module_spec)
module_spec.loader.exec_module(bi)


def strict_scan_receipts(directory, record):
    identities = {}
    for role, profile in record['profiles'].items():
        path = directory / 'security' / f'{role}.json'
        bi.write_json(path, {'arch': record['arch'], 'role': role, 'image_id': 'sha256:' + 'f' * 64,
                             'manifest_sha256': profile['manifest_sha256'], 'report_sha256': 'c' * 64,
                             'decision': 'PASS', 'findings': [], 'run_id': '124', 'attempt': '2'})
        identities[role] = bi.sha(path.read_bytes())
    return identities


def synthetic_v1_spec():
    spec = copy.deepcopy(bi.load_spec())
    spec["schema_version"] = 1
    for profile in spec["profiles"].values():
        profile.pop("platform_overrides", None)
    return spec


def package(name, version="1.0-r0", arch="x86_64"):
    return {"name": name, "version": version, "arch": arch}


def example_manifest(role="cgo-builder", arch="amd64"):
    apk_arch = bi.ARCHES[arch]
    result = {"schema_version": 1, "role": role, "platform": "linux/" + arch,
              "alpine_arch": apk_arch, "base_source_digest": "sha256:" + "a" * 64,
              "apk_tools": "apk-tools fixture", "roots": ["compiler=1.0-r0"],
              "installer_sha256": bi.sha(bi.INSTALLER.read_bytes()),
              "before": [package("base", arch=apk_arch)],
              "installed": [package("base", arch=apk_arch), package("compiler", arch=apk_arch), package("library", arch=apk_arch)],
              "apks": [{"file": name + "-1.0-r0.apk", **package(name, arch=apk_arch), "size": 100, "sha256": char * 64} for name, char in (("compiler", "b"), ("library", "c"))],
              "trusted_keys": [{"name": "test.pub", "sha256": "d" * 64}]}
    return result



def apk_index_archive(records, *, include_index=True, concatenated=False):
    """Make a small signed-index-shaped archive; signatures are not verified here."""
    index = "\n\n".join(
        f"C:Q1fixture\nP:{name}\nV:{version}\nA:{arch}\nS:123\nI:456\nT:Fixture package"
        for name, version, arch in records
    ) + "\n\n"

    def compress(members):
        output = io.BytesIO()
        with tarfile.open(fileobj=output, mode="w:gz") as archive:
            for name, data in members:
                info = tarfile.TarInfo(name)
                info.size = len(data)
                archive.addfile(info, io.BytesIO(data))
        return output.getvalue()

    signature = [(".SIGN.RSA.fixture.rsa.pub", b"signature")]
    index_member = [("APKINDEX", index.encode())] if include_index else []
    if concatenated:
        # The first gzip member ends after the padded signature file,
        # without the two zero blocks that terminate the whole tar.
        prefix = gzip.decompress(compress(signature))[:1024]
        return gzip.compress(prefix) + compress(index_member)
    return compress(signature + index_member)


class AvailabilityTests(unittest.TestCase):
    def setUp(self):
        self.spec = synthetic_v1_spec()
        roots = {
            "cgo-builder": ["compiler=1.0-r0", "shared=2.0-r0"],
            "supercronic-builder": ["scheduler=1.0-r0", "shared=2.0-r0"],
            "core-runtime": ["server=1.0-r0"],
            "worker-runtime": ["worker=1.0-r0"],
            "clamav-builder": ["scanner=1.0-r0"],
        }
        for role, pins in roots.items():
            self.spec["profiles"][role]["roots"] = sorted(pins)
        bi.validate_spec(self.spec)
        self.inventories = {
            (base, arch): {"alpine-release": "3.24.2-r0" if base == "go" else "3.23.4-r0"}
            for base in ("go", "nginx", "alpine") for arch in bi.ARCHES
        }
        self.records = {}
        for branch in ("v3.23", "v3.24"):
            for apk_arch in bi.ARCHES.values():
                self.records[(branch, apk_arch, "main")] = [
                    (name, "1.0-r0", apk_arch)
                    for name in ("compiler", "scheduler", "server", "worker", "scanner")
                ]
                self.records[(branch, apk_arch, "community")] = [("shared", "2.0-r0", "noarch")]
        self.requests = []

    def base_inventory(self, key, arch):
        return self.inventories[(key, arch)].copy()

    def fetch_index(self, branch, apk_arch, repo):
        key = branch, apk_arch, repo
        self.requests.append(key)
        return apk_index_archive(self.records[key])

    def check(self):
        return bi.check_availability(self.spec, self.base_inventory, self.fetch_index)

    def test_all_profiles_both_arches_and_noarch_community(self):
        self.assertEqual(self.check(), [])
        self.assertTrue({("v3.24", arch, "community") for arch in bi.ARCHES.values()}
                        <= set(self.requests))
        self.assertEqual(len(self.requests), len(set(self.requests)))

    def test_concatenated_signature_and_index_gzip_streams(self):
        def fetch(branch, apk_arch, repo):
            return apk_index_archive(self.records[(branch, apk_arch, repo)], concatenated=True)

        self.assertEqual(bi.check_availability(self.spec, self.base_inventory, fetch), [])

    def test_each_role_is_checked_on_each_architecture(self):
        for role, name, branch in (("cgo-builder", "compiler", "v3.24"),
                                   ("supercronic-builder", "scheduler", "v3.24"),
                                   ("core-runtime", "server", "v3.23"),
                                   ("worker-runtime", "worker", "v3.23"),
                                   ("clamav-builder", "scanner", "v3.23")):
            for arch, apk_arch in bi.ARCHES.items():
                with self.subTest(role=role, arch=arch):
                    key = branch, apk_arch, "main"
                    original = self.records[key]
                    self.records[key] = [row for row in original if row[0] != name]
                    try:
                        missing = self.check()
                    finally:
                        self.records[key] = original
                    self.assertEqual(len(missing), 1)
                    for detail in (role, arch, branch, name + "=1.0-r0"):
                        self.assertIn(detail, missing[0])

    def test_architecture_lag_reports_each_affected_role_and_available_version(self):
        key = "v3.24", "aarch64", "community"
        self.records[key] = [("shared", "1.9-r0", "noarch")]
        missing = self.check()
        self.assertEqual(len(missing), 2)
        for role in ("cgo-builder", "supercronic-builder"):
            diagnostic = next((item for item in missing if role in item), "")
            for detail in ("arm64", "v3.24", "shared=2.0-r0", "1.9-r0"):
                self.assertIn(detail, diagnostic)
        self.assertFalse(any("amd64" in item for item in missing))

    def test_exact_base_package_satisfies_pin_but_other_version_does_not(self):
        for arch, apk_arch in bi.ARCHES.items():
            self.records[("v3.23", apk_arch, "main")] = [
                row for row in self.records[("v3.23", apk_arch, "main")] if row[0] != "worker"
            ]
            self.inventories[("alpine", arch)]["worker"] = "1.0-r0"
        self.assertEqual(self.check(), [])
        self.inventories[("alpine", "arm64")]["worker"] = "0.9-r0"
        missing = self.check()
        self.assertEqual(len(missing), 1)
        for detail in ("arm64", "worker-runtime", "v3.23", "worker=1.0-r0"):
            self.assertIn(detail, missing[0])

    def test_base_inventory_is_scoped_to_role_base_and_architecture(self):
        for apk_arch in bi.ARCHES.values():
            self.records[("v3.23", apk_arch, "main")] = [
                row for row in self.records[("v3.23", apk_arch, "main")] if row[0] != "server"
            ]
        self.inventories[("alpine", "amd64")]["server"] = "1.0-r0"
        self.inventories[("nginx", "arm64")]["server"] = "1.0-r0"
        missing = self.check()
        self.assertEqual(len(missing), 1)
        for detail in ("amd64", "core-runtime", "server=1.0-r0"):
            self.assertIn(detail, missing[0])

    def test_changed_base_does_not_reuse_previous_inventory_or_branch(self):
        for apk_arch in bi.ARCHES.values():
            self.records[("v3.24", apk_arch, "main")] = [
                row for row in self.records[("v3.24", apk_arch, "main")] if row[0] != "compiler"
            ]
        for arch in bi.ARCHES:
            self.inventories[("go", arch)]["compiler"] = "1.0-r0"
        self.assertEqual(self.check(), [])
        self.spec["bases"]["go"] = "golang:fixture@sha256:" + "f" * 64
        for arch in bi.ARCHES:
            self.inventories[("go", arch)].pop("compiler")
        missing = self.check()
        self.assertEqual(len(missing), 2)
        for arch in bi.ARCHES:
            self.assertTrue(any(arch in item and "cgo-builder" in item and "compiler=1.0-r0" in item
                                for item in missing))
        for arch in bi.ARCHES:
            self.inventories[("go", arch)]["alpine-release"] = "3.23.4-r0"
        self.requests.clear()
        self.assertEqual(self.check(), [])
        self.assertTrue(all(branch == "v3.23" for branch, _, _ in self.requests))

    def test_missing_or_invalid_base_release_cannot_supply_stale_evidence(self):
        for release in (None, "not-an-alpine-version"):
            with self.subTest(release=release):
                inventory = self.inventories[("go", "arm64")]
                original = inventory.pop("alpine-release")
                if release is not None:
                    inventory["alpine-release"] = release
                try:
                    with self.assertRaises(bi.InvalidInput):
                        self.check()
                finally:
                    inventory["alpine-release"] = original

    def test_wrong_architecture_in_index_is_invalid(self):
        self.records[("v3.24", "aarch64", "main")].append(("compiler", "1.0-r0", "x86_64"))
        with self.assertRaises(bi.InvalidInput):
            self.check()

    def test_missing_or_corrupt_index_is_invalid(self):
        for archive in (apk_index_archive([], include_index=False), b"not a gzip archive",
                        apk_index_archive([("compiler", "1.0-r0", "noarch")], concatenated=True)[:-4],
                        apk_index_archive([("compiler", "1.0-r0", "not-an-arch")])):
            with self.subTest(archive=archive[:20]), self.assertRaises(bi.InvalidInput):
                bi.check_availability(self.spec, self.base_inventory, lambda *_: archive)

    def test_transport_failure_does_not_become_a_missing_pin(self):
        errors = (urllib.error.URLError("offline fixture"),
                  urllib.error.HTTPError("https://fixture.invalid/APKINDEX.tar.gz", 404,
                                         "not found", {}, io.BytesIO()))
        self.addCleanup(errors[1].close)
        for error in errors:
            def failed_fetch(*_):
                raise error

            with self.subTest(error=type(error).__name__), self.assertRaises(type(error)):
                bi.check_availability(self.spec, self.base_inventory, failed_fetch)


class PreflightBaseSelectionTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)
        self.lock_path = self.directory / "lock.json"
        lock_patch = mock.patch.object(bi, "LOCK", self.lock_path)
        lock_patch.start()
        self.addCleanup(lock_patch.stop)
        self.spec = synthetic_v1_spec()
        roots = {"cgo-builder": "compiler=1.0-r0", "supercronic-builder": "scheduler=1.0-r0",
                 "core-runtime": "server=1.0-r0", "worker-runtime": "worker=1.0-r0",
                 "clamav-builder": "scanner=1.0-r0"}
        for role, pin in roots.items():
            self.spec["profiles"][role]["roots"] = [pin]
        self.lock = {"bases": {}, "profiles": {}}
        self.digests = {}
        for key, prefix in (("go", "golang"), ("node", "node"),
                            ("nginx", "nginx"), ("alpine", "alpine")):
            platforms = {arch: "sha256:" + bi.sha(f"old-{key}-{arch}".encode()) for arch in bi.ARCHES}
            index = json.dumps({"manifests": [
                {"digest": digest, "platform": {"os": "linux", "architecture": arch}}
                for arch, digest in platforms.items()
            ]})
            source = f"{prefix}:fixture@sha256:{bi.sha(index.encode())}"
            self.spec["bases"][key] = source
            self.digests[key] = platforms
            self.lock["bases"][key] = {
                "source": source, "source_index": index,
                "platforms": {f"linux/{arch}": {"digest": digest} for arch, digest in platforms.items()},
            }

    def write_fixtures(self, *, old_go_has_compiler):
        for role, profile in self.spec["profiles"].items():
            self.lock["profiles"][role] = {"platforms": {}}
            for arch, apk_arch in bi.ARCHES.items():
                manifest = example_manifest(role, arch)
                if role == "clamav-builder":
                    manifest["source"] = bi.CLAMAV_SOURCE.copy()
                manifest["base_source_digest"] = self.digests[profile["base"]][arch]
                release = package("alpine-release", "3.19.2-r0", apk_arch)
                manifest["before"].append(release)
                manifest["installed"].append(release)
                if profile["base"] == "go" and old_go_has_compiler:
                    manifest["before"].append(package("compiler", "1.0-r0", apk_arch))
                for field in ("before", "installed"):
                    manifest[field].sort(key=lambda row: row["name"])
                bi.validate_manifest(manifest, role, arch)
                bi.write_json(self.directory / "manifests" / bi.manifest_name(role, arch), manifest)
                self.lock["profiles"][role]["platforms"][f"linux/{arch}"] = {
                    "manifest_sha256": bi.sha(bi.canonical(manifest))}
        bi.write_json(self.lock_path, self.lock)
        spec_path = self.directory / "spec.json"
        bi.write_json(spec_path, self.spec)
        return spec_path

    @staticmethod
    def indexes_without_compiler(branch, apk_arch, repo):
        return apk_index_archive([(name, "1.0-r0", apk_arch)
                                  for name in ("scheduler", "server", "worker", "scanner")])

    def test_changed_base_uses_each_selected_platform_inventory_and_branch(self):
        new_digests = {arch: "sha256:" + bi.sha(f"new-go-{arch}".encode()) for arch in bi.ARCHES}
        self.spec["bases"]["go"] = "golang:new-fixture@sha256:" + "f" * 64
        spec_path = self.write_fixtures(old_go_has_compiler=True)
        index = {"manifests": [{"digest": digest,
                                "platform": {"os": "linux", "architecture": arch}}
                               for arch, digest in new_digests.items()]}
        containers = {}
        creates = []

        def docker(command, *, capture=False, cwd=None):
            self.assertEqual(command[0], "docker")
            if command[1] == "create":
                arch = command[3].removeprefix("linux/")
                self.assertEqual(command[-1], "docker.io/library/golang@" + new_digests[arch])
                container = "fixture-" + arch
                containers[container] = arch
                creates.append(arch)
                return container
            if command[1] == "cp":
                arch = containers[command[2].split(":", 1)[0]]
                apk_arch = bi.ARCHES[arch]
                release = "3.21.2-r0" if arch == "amd64" else "3.22.4-r0"
                records = [("alpine-release", release, apk_arch)]
                if arch == "amd64":
                    records.append(("compiler", "1.0-r0", apk_arch))
                command[3].write_text("".join(f"P:{name}\nV:{version}\nA:{pkg_arch}\n\n"
                                              for name, version, pkg_arch in records))
                return None
            self.assertEqual(command[1], "rm")
            self.assertIn(command[2], containers)
            return None

        stderr = io.StringIO()
        with mock.patch.object(bi.Registry, "get", return_value={"value": index}) as registry, \
             mock.patch.object(bi, "run", side_effect=docker), \
             mock.patch.object(bi, "fetch_apk_index", side_effect=self.indexes_without_compiler), \
             mock.patch.object(bi.sys, "argv", ["build-inputs.py", "preflight", "--spec", str(spec_path)]), \
             contextlib.redirect_stderr(stderr):
            self.assertEqual(bi.main(), 1)
        registry.assert_called_once_with(self.spec["bases"]["go"])
        self.assertCountEqual(creates, ["amd64", "arm64"])
        message = stderr.getvalue()
        for detail in ("arm64", "cgo-builder", "v3.22", "compiler=1.0-r0"):
            self.assertIn(detail, message)
        self.assertNotIn("amd64 cgo-builder", message)

    def test_unchanged_base_uses_before_not_post_transaction_inventory(self):
        spec_path = self.write_fixtures(old_go_has_compiler=False)
        stderr = io.StringIO()
        with mock.patch.object(bi.Registry, "get", side_effect=AssertionError("unexpected registry call")), \
             mock.patch.object(bi, "run", side_effect=AssertionError("unexpected Docker call")), \
             mock.patch.object(bi, "fetch_apk_index", side_effect=self.indexes_without_compiler), \
             mock.patch.object(bi.sys, "argv", ["build-inputs.py", "preflight", "--spec", str(spec_path)]), \
             contextlib.redirect_stderr(stderr):
            self.assertEqual(bi.main(), 1)
        message = stderr.getvalue()
        for arch in bi.ARCHES:
            self.assertIn(f"{arch} cgo-builder v3.19 compiler=1.0-r0", message)


class SelectiveRefreshTests(unittest.TestCase):
    """Exercise selective planning against a complete, independently built lock."""

    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)
        self.baseline = self.directory / "baseline"
        self.baseline.mkdir()
        self.spec = synthetic_v1_spec()
        self.enterContext(mock.patch.dict(bi.CLAMAV_SOURCE, sha256=bi.sha(b"fixture source")))
        self.spec["profiles"]["clamav-builder"]["source"] = bi.CLAMAV_SOURCE.copy()
        ref = bi.REGISTRY + "@sha256:" + "e" * 64
        lock = {"schema_version": 1, "registry": bi.REGISTRY, "bases": {}, "profiles": {}}
        for base in self.spec["bases"]:
            children = {arch: "sha256:" + bi.sha((base + arch).encode()) for arch in bi.ARCHES}
            index = json.dumps({"manifests": [
                {"digest": child, "platform": {"os": "linux", "architecture": arch}}
                for arch, child in children.items()
            ]})
            source = f"{ {'go': 'golang', 'node': 'node', 'nginx': 'nginx', 'alpine': 'alpine'}[base] }:fixture@sha256:{bi.sha(index.encode())}"
            self.spec["bases"][base] = source
            base_ref = bi.REGISTRY + "@sha256:" + bi.sha((base + "-retained-index").encode())
            lock["bases"][base] = {"source": source, "source_index": index, "ref": base_ref,
                                   "platforms": {"linux/" + arch: {"digest": child}
                                                 for arch, child in children.items()}}
        for role in bi.ROLES:
            self.spec["profiles"][role]["roots"] = ["compiler=1.0-r0"]
            profile = {**self.spec["profiles"][role], "ref": ref, "platforms": {}}
            for arch, apk_arch in bi.ARCHES.items():
                manifest = example_manifest(role, arch)
                for apk in manifest["apks"]:
                    raw = ("signed " + apk["name"]).encode()
                    apk.update(size=len(raw), sha256=bi.sha(raw))
                manifest["trusted_keys"][0]["sha256"] = bi.sha(b"fixture key")
                manifest["base_source_digest"] = lock["bases"][bi.BASES[role]]["platforms"]["linux/" + arch]["digest"]
                if role == "clamav-builder":
                    manifest["source"] = bi.CLAMAV_SOURCE.copy()
                release = package("alpine-release", "3.24.2-r0", apk_arch)
                manifest["before"] = [release, package("base", arch=apk_arch)]
                manifest["installed"] = [release, *manifest["installed"]]
                bi.write_json(self.baseline / "manifests" / bi.manifest_name(role, arch), manifest)
                profile["platforms"]["linux/" + arch] = {
                    "ref": ref, "manifest_sha256": bi.sha(bi.canonical(manifest)),
                    "compressed_apk_bytes": sum(item["size"] for item in manifest["apks"]), "package_count": 2,
                }
            lock["profiles"][role] = profile
        lock["spec_sha256"] = bi.sha(bi.canonical(self.spec))
        self.lock = lock
        bi.write_json(self.baseline / "spec.json", self.spec)
        bi.write_json(self.baseline / "lock.json", self.lock)
        bi.validate_lock(self.lock, self.baseline / "manifests", self.spec)

    def updates_file(self, value):
        path = self.directory / "refresh.json"
        bi.write_json(path, value)
        return path

    def use_platform_fixture(self):
        """Build a self-consistent v2 lock and concrete native manifests."""
        role = "worker-runtime"
        self.spec["schema_version"] = self.lock["schema_version"] = 2
        overrides = {"linux/arm64": {"compiler": "2.0-r0"}}
        self.spec["profiles"][role]["platform_overrides"] = copy.deepcopy(overrides)
        self.lock["profiles"][role]["platform_overrides"] = copy.deepcopy(overrides)
        path = self.baseline / "manifests" / bi.manifest_name(role, "arm64")
        manifest = bi.read_json(path)
        manifest["roots"] = ["compiler=2.0-r0"]
        next(row for row in manifest["installed"] if row["name"] == "compiler")["version"] = "2.0-r0"
        apk = next(row for row in manifest["apks"] if row["name"] == "compiler")
        raw = b"signed updated compiler"
        apk.update(version="2.0-r0", file="compiler-2.0-r0.apk", size=len(raw), sha256=bi.sha(raw))
        bi.write_json(path, manifest)
        entry = self.lock["profiles"][role]["platforms"]["linux/arm64"]
        entry.update(manifest_sha256=bi.sha(bi.canonical(manifest)),
                     compressed_apk_bytes=sum(row["size"] for row in manifest["apks"]))
        self.lock["spec_sha256"] = bi.sha(bi.canonical(self.spec))
        bi.write_json(self.baseline / "spec.json", self.spec)
        bi.write_json(self.baseline / "lock.json", self.lock)
        return role

    def platform_record(self, arch):
        bases = {}
        for key, base in self.lock["bases"].items():
            child = base["platforms"]["linux/" + arch]["digest"]
            name, _ = bi.pinned_ref(base["source"])
            bases[key] = {"source": base["source"], "source_index": base["source_index"],
                          "digest": child, "source_platform_ref": name.split(":")[0] + "@" + child,
                          "ref": bi.REGISTRY + "@" + child}
        profiles = {}
        for role in bi.ROLES:
            entry = self.lock["profiles"][role]["platforms"]["linux/" + arch]
            profiles[role] = {**entry, "base": bi.BASES[role],
                              "roots": bi.effective_roots(self.spec["profiles"][role], arch),
                              "payload_sha256": "a" * 64, "replayed": True}
        return {"schema_version": 1, "arch": arch, "spec_sha256": bi.sha(bi.canonical(self.spec)),
                "bases": bases, "profiles": profiles}

    def test_v1_historical_lock_and_roots_remain_valid(self):
        self.assertEqual(self.spec["schema_version"], 1)
        self.assertEqual(self.lock["schema_version"], 1)
        bi.validate_lock(self.lock, self.baseline / "manifests", self.spec)
        for profile in self.spec["profiles"].values():
            for arch in bi.ARCHES:
                self.assertEqual(bi.effective_roots(profile, arch), profile["roots"])

    def test_four_role_lock_uses_its_historical_spec(self):
        lock = copy.deepcopy(self.lock)
        legacy_spec = copy.deepcopy(self.spec)
        bi.validate_spec(legacy_spec)
        bi.validate_lock(lock, self.baseline / "manifests", legacy_spec)
        del lock["profiles"]["clamav-builder"]
        del legacy_spec["profiles"]["clamav-builder"]
        lock["spec_sha256"] = bi.sha(bi.canonical(legacy_spec))
        bi.validate_lock(lock, self.baseline / "manifests", legacy_spec)
        changed_spec = copy.deepcopy(legacy_spec)
        changed_spec["profiles"]["worker-runtime"]["roots"] = ["compiler=0-r0"]
        with self.assertRaisesRegex(bi.InvalidInput, "input requirements changed"):
            bi.validate_lock(lock, self.baseline / "manifests", changed_spec)

    def test_v2_override_validation_and_effective_roots(self):
        role = self.use_platform_fixture()
        bi.validate_spec(self.spec)
        bi.validate_lock(self.lock, self.baseline / "manifests", self.spec)
        profile = self.spec["profiles"][role]
        self.assertEqual(bi.effective_roots(profile, "amd64"), ["compiler=1.0-r0"])
        self.assertEqual(bi.effective_roots(profile, "arm64"), ["compiler=2.0-r0"])
        bad_overrides = [
            {"linux/s390x": {"compiler": "2.0-r0"}},
            {"linux/arm64": {"unknown": "2.0-r0"}},
            {"linux/arm64": {"compiler": "1.0-r0"}},
            {"linux/arm64": {"compiler": "latest version"}},
            {"linux/arm64": ["compiler=2.0-r0"]},
            {"linux/arm64": {"compiler": "2.0-r0"},
             "linux/amd64": {"compiler": "3.0-r0"}},
        ]
        for overrides in bad_overrides:
            candidate = copy.deepcopy(self.spec)
            candidate["profiles"][role]["platform_overrides"] = overrides
            with self.subTest(overrides=overrides), self.assertRaises(bi.InvalidInput):
                bi.validate_spec(candidate)
        historical = copy.deepcopy(self.spec)
        historical["schema_version"] = 1
        with self.assertRaises(bi.InvalidInput):
            bi.validate_spec(historical)
        unused_v2 = copy.deepcopy(self.spec)
        del unused_v2["profiles"][role]["platform_overrides"]
        with self.assertRaises(bi.InvalidInput):
            bi.validate_spec(unused_v2)
        with self.assertRaises(bi.InvalidInput):
            bi.decode('{"linux/arm64":{"compiler":"2.0-r0","compiler":"3.0-r0"}}')

    def test_v2_lock_binds_spec_overrides_and_each_manifest(self):
        role = self.use_platform_fixture()
        manifests = self.baseline / "manifests"
        bi.validate_lock(self.lock, manifests, self.spec)
        swapped = copy.deepcopy(self.lock)
        swapped["profiles"][role]["platform_overrides"] = {"linux/amd64": {"compiler": "2.0-r0"}}
        with self.assertRaises(bi.InvalidInput):
            bi.validate_lock(swapped, manifests, self.spec)
        altered_spec = copy.deepcopy(self.spec)
        altered_spec["profiles"][role]["platform_overrides"]["linux/arm64"]["compiler"] = "3.0-r0"
        forged = copy.deepcopy(self.lock)
        forged["spec_sha256"] = bi.sha(bi.canonical(altered_spec))
        with self.assertRaises(bi.InvalidInput):
            bi.validate_lock(forged, manifests, altered_spec)
        path = manifests / bi.manifest_name(role, "arm64")
        manifest = bi.read_json(path)
        manifest["roots"] = ["compiler=1.0-r0"]
        next(row for row in manifest["installed"] if row["name"] == "compiler")["version"] = "1.0-r0"
        apk = next(row for row in manifest["apks"] if row["name"] == "compiler")
        raw = b"signed compiler"
        apk.update(version="1.0-r0", file="compiler-1.0-r0.apk", size=len(raw), sha256=bi.sha(raw))
        bi.validate_manifest(manifest, role, "arm64")
        bi.write_json(path, manifest)
        forged = copy.deepcopy(self.lock)
        forged["profiles"][role]["platforms"]["linux/arm64"].update(
            manifest_sha256=bi.sha(bi.canonical(manifest)),
            compressed_apk_bytes=sum(row["size"] for row in manifest["apks"]))
        with self.assertRaises(bi.InvalidInput):
            bi.validate_lock(forged, manifests, self.spec)

    def test_platform_refresh_keeps_other_arch_and_divergent_transitives_frozen(self):
        role = self.use_platform_fixture()
        path = self.baseline / "manifests" / bi.manifest_name(role, "arm64")
        manifest = bi.read_json(path)
        next(row for row in manifest["installed"] if row["name"] == "library")["version"] = "1.5-r0"
        apk = next(row for row in manifest["apks"] if row["name"] == "library")
        apk.update(version="1.5-r0", file="library-1.5-r0.apk")
        bi.write_json(path, manifest)
        self.lock["profiles"][role]["platforms"]["linux/arm64"]["manifest_sha256"] = bi.sha(bi.canonical(manifest))
        bi.write_json(self.baseline / "lock.json", self.lock)
        updates = {role: {"linux/arm64": ["library=2.0-r0"]}}
        plan = bi.refresh_plan(self.spec, self.baseline, self.updates_file(updates))
        amd = plan["roles"][role]["amd64"]
        arm = plan["roles"][role]["arm64"]
        self.assertEqual(amd["pins"], ["compiler=1.0-r0"])
        self.assertEqual(amd["solve"], [])
        self.assertEqual([(row["name"], row["version"]) for row in amd["frozen"]],
                         [("compiler", "1.0-r0"), ("library", "1.0-r0")])
        self.assertEqual(arm["pins"], ["compiler=2.0-r0", "library=2.0-r0"])
        self.assertEqual(arm["solve"], ["library=2.0-r0"])
        self.assertEqual([(row["name"], row["version"]) for row in arm["frozen"]], [("compiler", "2.0-r0")])
        changed = copy.deepcopy(amd["manifest"])
        next(row for row in changed["installed"] if row["name"] == "library")["version"] = "2.0-r0"
        with self.assertRaises(bi.InvalidInput):
            bi.verify_selective_manifest(changed, amd)
        self.assertEqual(plan["updates"], updates)

    def test_platform_refresh_rejects_collisions_and_missing_targets(self):
        role = self.use_platform_fixture()
        invalid = [
            {role: {}},
            {role: {"linux/arm64": []}},
            {role: {"linux/s390x": ["library=2.0-r0"]}},
            {role: {"linux/arm64": ["unknown=2.0-r0"]}},
            {role: {"linux/arm64": ["compiler=3.0-r0"]}},
            {role: {"common": ["library=2.0-r0"], "linux/arm64": ["library=3.0-r0"]}},
            {role: {"linux/arm64": ["library=2.0-r0", "library=3.0-r0"]}},
        ]
        for updates in invalid:
            with self.subTest(updates=updates), self.assertRaises(bi.InvalidInput):
                bi.refresh_plan(self.spec, self.baseline, self.updates_file(updates))

    def test_platform_refresh_accepts_distinct_versions_per_arch(self):
        role = self.use_platform_fixture()
        updates = {role: {"linux/amd64": ["library=2.0-r0"],
                          "linux/arm64": ["library=3.0-r0"]}}
        plan = bi.refresh_plan(self.spec, self.baseline, self.updates_file(updates))
        self.assertEqual(plan["roles"][role]["amd64"]["solve"], ["library=2.0-r0"])
        self.assertEqual(plan["roles"][role]["arm64"]["solve"], ["library=3.0-r0"])
        self.assertEqual(plan["updates"], updates)

    def test_platform_refresh_requires_explicit_target_on_selected_arch(self):
        role = self.use_platform_fixture()
        path = self.baseline / "manifests" / bi.manifest_name(role, "arm64")
        manifest = bi.read_json(path)
        manifest["installed"] = [row for row in manifest["installed"] if row["name"] != "library"]
        manifest["apks"] = [row for row in manifest["apks"] if row["name"] != "library"]
        bi.write_json(path, manifest)
        self.lock["profiles"][role]["platforms"]["linux/arm64"].update(
            manifest_sha256=bi.sha(bi.canonical(manifest)), package_count=1,
            compressed_apk_bytes=manifest["apks"][0]["size"])
        bi.write_json(self.baseline / "lock.json", self.lock)
        with self.assertRaises(bi.InvalidInput):
            bi.refresh_plan(self.spec, self.baseline,
                            self.updates_file({role: {"linux/arm64": ["library=2.0-r0"]}}))
        plan = bi.refresh_plan(self.spec, self.baseline,
                               self.updates_file({role: {"common": ["library=2.0-r0"]}}))
        self.assertEqual(plan["roles"][role]["amd64"]["solve"], ["library=2.0-r0"])
        self.assertEqual(plan["roles"][role]["arm64"]["solve"], [])

    def test_platform_preflight_checks_only_effective_native_root(self):
        role = self.use_platform_fixture()
        calls = []
        def base_inventory(key, arch):
            return {"alpine-release": "3.24.2-r0"}
        def fetch(branch, apk_arch, repo):
            calls.append((apk_arch, repo))
            records = [("compiler", "1.0-r0", apk_arch)]
            return apk_index_archive(records)
        missing = bi.check_availability(self.spec, base_inventory, fetch)
        self.assertEqual(len(missing), 1)
        for detail in ("arm64", role, "compiler=2.0-r0"):
            self.assertIn(detail, missing[0])
        self.assertFalse(any("amd64" in message for message in missing))
        self.assertTrue(any(arch == "aarch64" for arch, _ in calls))

    def test_capture_rejects_valid_manifest_for_other_effective_roots(self):
        role = self.use_platform_fixture()
        spec = copy.deepcopy(self.spec)
        spec["profiles"][role]["platform_overrides"]["linux/arm64"]["compiler"] = "3.0-r0"
        wrong = bi.read_json(self.baseline / "manifests" / bi.manifest_name("cgo-builder", "arm64"))
        wrong["roots"] = ["compiler=2.0-r0"]
        next(row for row in wrong["installed"] if row["name"] == "compiler")["version"] = "2.0-r0"
        apk = next(row for row in wrong["apks"] if row["name"] == "compiler")
        raw = b"signed updated compiler"
        apk.update(version="2.0-r0", file="compiler-2.0-r0.apk", size=len(raw), sha256=bi.sha(raw))
        bi.validate_manifest(wrong, "cgo-builder", "arm64")
        def get_index(transport, ref):
            base = next(base for base in self.lock["bases"].values() if base["source"] == ref)
            return {"raw": base["source_index"], "value": json.loads(base["source_index"])}
        def docker(command, *, capture=False, cwd=None):
            return "aarch64" if command[1] == "info" else None
        args = types.SimpleNamespace(arch="arm64", output=self.directory / "bad-capture", baseline=None, updates=None)
        # The first role has a valid native manifest with the wrong root version.
        with mock.patch.object(bi, "load_spec", return_value=spec), \
             mock.patch.object(bi.Registry, "get", get_index), \
             mock.patch.object(bi, "run", side_effect=docker), \
             mock.patch.object(bi, "snapshot_manifest", return_value=wrong), \
             mock.patch.object(bi, "prepare_snapshot", side_effect=AssertionError("mismatched roots reached replay")), \
             self.assertRaises(bi.InvalidInput):
            bi.capture_inputs(args)

    def test_publication_rejects_concrete_roots_from_other_platform(self):
        role = self.use_platform_fixture()
        record = self.platform_record("arm64")
        bi.require_platform(record, self.spec, "arm64", published=True)
        record["profiles"][role]["roots"] = ["compiler=1.0-r0"]
        output = self.directory / "publication"
        bi.write_json(output / "platform.json", record)
        with mock.patch.object(bi, "load_spec", return_value=self.spec), \
             mock.patch.object(bi.Registry, "get", side_effect=AssertionError("publication reached registry")), \
             self.assertRaises(bi.InvalidInput):
            bi.publish_platform(types.SimpleNamespace(output=output))

    @mock.patch.dict(os.environ, GITHUB_RUN_ID='124', GITHUB_RUN_ATTEMPT='2')
    def test_assembly_rejects_manifest_roots_even_with_recomputed_identity(self):
        role = self.use_platform_fixture()
        input_dir = self.directory / "v2-platforms"
        for arch in bi.ARCHES:
            record = self.platform_record(arch)
            for name in bi.ROLES:
                manifest = bi.read_json(self.baseline / "manifests" / bi.manifest_name(name, arch))
                if name == role and arch == "arm64":
                    manifest["roots"] = ["compiler=1.0-r0"]
                    next(row for row in manifest["installed"] if row["name"] == "compiler")["version"] = "1.0-r0"
                    apk = next(row for row in manifest["apks"] if row["name"] == "compiler")
                    raw = b"signed compiler"
                    apk.update(version="1.0-r0", file="compiler-1.0-r0.apk", size=len(raw), sha256=bi.sha(raw))
                    bi.validate_manifest(manifest, name, arch)
                    record["profiles"][name].update(
                        manifest_sha256=bi.sha(bi.canonical(manifest)),
                        compressed_apk_bytes=sum(row["size"] for row in manifest["apks"]))
                bi.write_json(input_dir / arch / "manifests" / bi.manifest_name(name, arch), manifest)
            record["security_sha256"] = strict_scan_receipts(input_dir / arch, record)
            bi.write_json(input_dir / arch / "platform.json", record)
        args = types.SimpleNamespace(input_dir=input_dir, output=self.directory / "bad-assembly",
                                     baseline=None, updates=None)
        with mock.patch.object(bi, "load_spec", return_value=self.spec), \
             mock.patch.object(bi, "create_index", side_effect=AssertionError("mismatch reached publication")), \
             self.assertRaises(bi.InvalidInput):
            bi.assemble(args)

    def test_unchanged_pins_are_frozen_for_each_role_and_platform(self):
        self.assertIsNone(bi.refresh_plan(self.spec, None, None))
        plan = bi.refresh_plan(self.spec, self.baseline, None)
        for role in bi.ROLES:
            for arch in bi.ARCHES:
                with self.subTest(role=role, arch=arch):
                    selected = plan["roles"][role][arch]
                    self.assertEqual(selected["pins"], ["compiler=1.0-r0"])
                    self.assertEqual([item["name"] for item in selected["frozen"]], ["compiler", "library"])
                    self.assertEqual(selected["manifest"], bi.read_json(self.baseline / "manifests" / bi.manifest_name(role, arch)))

    def test_transitive_update_is_scoped_to_role_and_frees_only_its_target(self):
        updates = self.updates_file({"worker-runtime": ["library=2.0-r0"]})
        plan = bi.refresh_plan(self.spec, self.baseline, updates)
        for role in bi.ROLES:
            for arch in bi.ARCHES:
                selected = plan["roles"][role][arch]
                with self.subTest(role=role, arch=arch):
                    if role == "worker-runtime":
                        self.assertEqual(selected["pins"], ["compiler=1.0-r0", "library=2.0-r0"])
                        self.assertEqual([item["name"] for item in selected["frozen"]], ["compiler"])
                    else:
                        self.assertEqual(selected["pins"], ["compiler=1.0-r0"])
                        self.assertEqual([item["name"] for item in selected["frozen"]], ["compiler", "library"])

    def test_transitive_update_aligns_different_old_architecture_versions(self):
        role = "worker-runtime"
        arm_path = self.baseline / "manifests" / bi.manifest_name(role, "arm64")
        arm = bi.read_json(arm_path)
        next(item for item in arm["installed"] if item["name"] == "library")["version"] = "1.5-r0"
        apk = next(item for item in arm["apks"] if item["name"] == "library")
        apk.update(version="1.5-r0", file="library-1.5-r0.apk")
        bi.write_json(arm_path, arm)
        self.lock["profiles"][role]["platforms"]["linux/arm64"]["manifest_sha256"] = bi.sha(bi.canonical(arm))
        bi.write_json(self.baseline / "lock.json", self.lock)
        plan = bi.refresh_plan(self.spec, self.baseline, self.updates_file({role: ["library=2.0-r0"]}))
        for arch in bi.ARCHES:
            with self.subTest(arch=arch):
                selected = plan["roles"][role][arch]
                self.assertEqual(selected["pins"], ["compiler=1.0-r0", "library=2.0-r0"])
                self.assertEqual(selected["solve"], ["library=2.0-r0"])
                self.assertEqual([item["name"] for item in selected["frozen"]], ["compiler"])
                aligned = copy.deepcopy(selected["manifest"])
                next(item for item in aligned["installed"] if item["name"] == "library")["version"] = "2.0-r0"
                new_apk = next(item for item in aligned["apks"] if item["name"] == "library")
                new_apk.update(version="2.0-r0", file="library-2.0-r0.apk", sha256="f" * 64)
                bi.validate_manifest(aligned, role, arch)
                bi.verify_selective_manifest(aligned, selected)

    def test_arch_specific_transitive_pin_only_applies_where_installed(self):
        role = "worker-runtime"
        arm_path = self.baseline / "manifests" / bi.manifest_name(role, "arm64")
        arm = bi.read_json(arm_path)
        arm["installed"] = [row for row in arm["installed"] if row["name"] != "library"]
        arm["apks"] = [row for row in arm["apks"] if row["name"] != "library"]
        bi.write_json(arm_path, arm)
        arm_entry = self.lock["profiles"][role]["platforms"]["linux/arm64"]
        arm_entry.update(manifest_sha256=bi.sha(bi.canonical(arm)), package_count=1,
                         compressed_apk_bytes=arm["apks"][0]["size"])
        amd_path = self.baseline / "manifests" / bi.manifest_name(role, "amd64")
        amd = bi.read_json(amd_path)
        next(row for row in amd["installed"] if row["name"] == "library")["arch"] = "noarch"
        next(row for row in amd["apks"] if row["name"] == "library")["arch"] = "noarch"
        bi.write_json(amd_path, amd)
        self.lock["profiles"][role]["platforms"]["linux/amd64"]["manifest_sha256"] = bi.sha(bi.canonical(amd))
        bi.write_json(self.baseline / "lock.json", self.lock)
        plan = bi.refresh_plan(self.spec, self.baseline, self.updates_file({role: ["library=2.0-r0"]}))
        self.assertEqual(plan["roles"][role]["amd64"]["pins"], ["compiler=1.0-r0", "library=2.0-r0"])
        self.assertEqual(plan["roles"][role]["arm64"]["pins"], ["compiler=1.0-r0"])

    def test_changed_permanent_root_is_solved_and_other_packages_do_not_drift(self):
        candidate = copy.deepcopy(self.spec)
        candidate["profiles"]["worker-runtime"]["roots"] = ["compiler=2.0-r0"]
        plan = bi.refresh_plan(candidate, self.baseline, None)
        for arch in bi.ARCHES:
            selected = plan["roles"]["worker-runtime"][arch]
            self.assertEqual(selected["pins"], ["compiler=2.0-r0"])
            self.assertEqual([item["name"] for item in selected["frozen"]], ["library"])

    def test_incompatible_baseline_rejected(self):
        changed_base = copy.deepcopy(self.spec)
        changed_base["bases"]["go"] = "golang:new@sha256:" + "f" * 64
        removed_root = copy.deepcopy(self.spec)
        removed_root["profiles"]["worker-runtime"]["roots"] = ["different=1.0-r0"]
        for candidate in (changed_base, removed_root):
            with self.subTest(candidate=candidate), self.assertRaises(bi.InvalidInput):
                bi.refresh_plan(candidate, self.baseline, None)
        manifest_path = self.baseline / "manifests" / bi.manifest_name("worker-runtime", "amd64")
        manifest = bi.read_json(manifest_path)
        manifest["apks"][0]["sha256"] = "f" * 64
        bi.write_json(manifest_path, manifest)
        with self.assertRaises(bi.InvalidInput):
            bi.refresh_plan(self.spec, self.baseline, None)

    def test_invalid_update_requests_are_rejected(self):
        invalid = [[], {"unknown-role": ["library=2.0-r0"]},
                   {"worker-runtime": ["library"]},
                   {"worker-runtime": ["library=2.0-r0", "library=3.0-r0"]},
                   {"worker-runtime": ["compiler=2.0-r0"]}]
        for value in invalid:
            with self.subTest(value=value), self.assertRaises(bi.InvalidInput):
                bi.refresh_plan(self.spec, self.baseline, self.updates_file(value))
        with self.assertRaises(bi.InvalidInput):
            bi.refresh_plan(self.spec, None, self.updates_file({"worker-runtime": ["library=2.0-r0"]}))

    def test_preflight_uses_retained_pins_even_when_index_no_longer_has_them(self):
        spec_path = self.directory / "candidate.json"
        bi.write_json(spec_path, self.spec)
        archive = apk_index_archive([("unrelated", "1-r0", "noarch")])
        with mock.patch.object(bi, "fetch_apk_index", return_value=archive), \
             mock.patch.object(bi, "run", side_effect=AssertionError("unexpected Docker call")), \
             mock.patch.object(bi.Registry, "get", side_effect=AssertionError("unexpected registry call")), \
             mock.patch.object(bi.sys, "argv", ["build-inputs.py", "preflight", "--spec", str(spec_path), "--baseline", str(self.baseline)]), \
             contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(bi.main(), 0)

    def test_preflight_checks_new_transitive_pin_on_both_architectures(self):
        spec_path = self.directory / "candidate.json"
        bi.write_json(spec_path, self.spec)
        updates = self.updates_file({"worker-runtime": ["library=2.0-r0"]})
        def fetch(branch, apk_arch, repo):
            rows = [("unrelated", "1-r0", "noarch")]
            if apk_arch == "x86_64":
                rows.append(("library", "2.0-r0", apk_arch))
            return apk_index_archive(rows)
        stderr = io.StringIO()
        with mock.patch.object(bi, "fetch_apk_index", side_effect=fetch), \
             mock.patch.object(bi, "run", side_effect=AssertionError("unexpected Docker call")), \
             mock.patch.object(bi.Registry, "get", side_effect=AssertionError("unexpected registry call")), \
             mock.patch.object(bi.sys, "argv", ["build-inputs.py", "preflight", "--spec", str(spec_path), "--baseline", str(self.baseline), "--updates", str(updates)]), \
             contextlib.redirect_stderr(stderr):
            self.assertEqual(bi.main(), 1)
        self.assertIn("arm64", stderr.getvalue())
        self.assertIn("worker-runtime", stderr.getvalue())
        self.assertIn("library=2.0-r0", stderr.getvalue())
        self.assertNotIn("amd64 worker-runtime", stderr.getvalue())

    def test_capture_reuses_frozen_apks_and_solves_only_targeted_pin(self):
        updates = self.updates_file({"worker-runtime": ["library=2.0-r0"]})
        output = self.directory / "capture"
        seen = {}
        pulled = []

        def extract(transport, lock, role, arch, directory):
            manifest = bi.read_json(self.baseline / "manifests" / bi.manifest_name(role, arch))
            (directory / "apks").mkdir()
            for apk in manifest["apks"]:
                (directory / "apks" / apk["file"]).write_bytes(("signed " + apk["name"]).encode())
            if role == "clamav-builder":
                (directory / "source").mkdir()
                (directory / "source" / bi.CLAMAV_SOURCE["file"]).write_bytes(b"fixture source")
            return manifest

        def registry_get(transport, source, **kwargs):
            base = next((value for value in self.lock["bases"].values() if value["ref"] == source), None)
            self.assertIsNotNone(base, f"unexpected upstream or unknown registry lookup: {source}")
            return {"value": json.loads(base["source_index"]), "raw": base["source_index"]}

        def docker(command, *, capture=False, cwd=None):
            if command[1] == "info":
                return "x86_64"
            if command[1] == "pull":
                pulled.append(command[-1])
                return None
            self.assertEqual(command[1], "run")
            mounts = [value for value in command if isinstance(value, str) and value.startswith("type=bind,src=")]
            output_mount = next(value for value in mounts if ",dst=/output" in value)
            retained_mount = next(value for value in mounts if ",dst=/retained,readonly" in value)
            directory = Path(output_mount.split(",")[1].removeprefix("src="))
            retained = Path(retained_mount.split(",")[1].removeprefix("src="))
            role = directory.name
            solve = (retained / "solve.txt").read_text().splitlines()
            filenames = sorted(path.name for path in (retained / "apks").iterdir())
            capture_index = command.index("/capture.sh")
            seen[role] = (solve, filenames, command[capture_index + 1:], command[capture_index - 2])
            manifest = bi.read_json(self.baseline / "manifests" / bi.manifest_name(role, "amd64"))
            (directory / "apks").mkdir()
            (directory / "evidence" / "trusted-keys").mkdir(parents=True)
            (directory / "evidence" / "trusted-keys" / "test.pub").write_bytes(b"fixture key")
            for apk in (retained / "apks").iterdir():
                shutil.copyfile(apk, directory / "apks" / apk.name)
            installed = copy.deepcopy(manifest["installed"])
            if role == "worker-runtime":
                next(item for item in installed if item["name"] == "library")["version"] = "2.0-r0"
                (directory / "apks" / "library-2.0-r0.apk").write_bytes(b"signed updated library")
            for name, rows in (("before.tsv", manifest["before"]), ("installed.tsv", installed)):
                (directory / name).write_text("".join("\t".join(row[key] for key in ("name", "version", "arch")) + "\n" for row in rows))
            by_name = {row["name"]: row for row in installed}
            lines = []
            for path in sorted((directory / "apks").iterdir()):
                row = next(row for row in by_name.values() if path.name == row["name"] + "-" + row["version"] + ".apk")
                lines.append("\t".join((path.name, row["name"], row["version"], row["arch"])) + "\n")
            (directory / "downloaded.tsv").write_text("".join(lines))
            (directory / "roots.txt").write_text("compiler=1.0-r0\n")
            (directory / "alpine-arch.txt").write_text("x86_64\n")
            (directory / "apk-tools.txt").write_text("apk-tools fixture\n")

        with mock.patch.object(bi, "load_spec", return_value=self.spec), \
             mock.patch.object(bi, "extract_retained", side_effect=extract), \
             mock.patch.object(bi.Registry, "get", registry_get), \
             mock.patch.object(bi, "run", side_effect=docker), \
             mock.patch.object(bi, "replay") as replay, mock.patch.object(bi, "replay_failure_cases") as negative_replay, \
             mock.patch.object(bi.sys, "argv", ["build-inputs.py", "capture", "--arch", "amd64",
                 "--output", str(output), "--baseline", str(self.baseline), "--updates", str(updates)]), \
             contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(bi.main(), 0)
        expected_bases = {key: bi.REGISTRY + "@" + base["platforms"]["linux/amd64"]["digest"]
                          for key, base in self.lock["bases"].items()}
        self.assertCountEqual(pulled, expected_bases.values())
        for role in bi.ROLES:
            solve, files, roots, image = seen[role]
            self.assertEqual(image, expected_bases[bi.BASES[role]])
            self.assertEqual(roots, ["compiler=1.0-r0"])
            self.assertEqual(solve, ["library=2.0-r0"] if role == "worker-runtime" else [])
            expected = ["compiler-1.0-r0.apk"]
            if role != "worker-runtime":
                expected.append("library-1.0-r0.apk")
            self.assertEqual(files, expected)
            manifest = bi.read_json(output / "manifests" / bi.manifest_name(role, "amd64"))
            old = bi.read_json(self.baseline / "manifests" / bi.manifest_name(role, "amd64"))
            if role != "worker-runtime":
                self.assertEqual(manifest, old)
            else:
                self.assertEqual(next(row["version"] for row in manifest["installed"] if row["name"] == "library"), "2.0-r0")
                self.assertEqual(next(row for row in manifest["apks"] if row["name"] == "compiler"), old["apks"][0])
            self.assertFalse((output / "snapshots" / role / "retained").exists())
        for call in replay.call_args_list:
            _, role, arch, base_ref = call.args
            self.assertEqual(arch, "amd64")
            self.assertEqual(base_ref, expected_bases[bi.BASES[role]])
        self.assertEqual(len(replay.call_args_list), len(bi.ROLES))
        self.assertEqual(negative_replay.call_args.args[3], expected_bases["go"])
        record = bi.read_json(output / "platform.json")
        for key, base in record["bases"].items():
            self.assertEqual(base["source"], self.lock["bases"][key]["source"])
            self.assertEqual(base["source_index"], self.lock["bases"][key]["source_index"])
            self.assertEqual(base["digest"], self.lock["bases"][key]["platforms"]["linux/amd64"]["digest"])

        auth_dir = self.directory / "docker-config"
        auth_dir.mkdir()
        (auth_dir / "config.json").write_text("{}")
        published = {}
        copies = []
        image_id = "sha256:" + "f" * 64

        def published_get(transport, ref, *, missing=False, **kwargs):
            if ":base-" in ref:
                if ref in published:
                    return {"digest": published[ref]}
                if missing:
                    return None
                raise AssertionError("base tag not copied")
            if ":inputs-" in ref:
                return {"digest": "sha256:" + "e" * 64, "value": {"config": {"digest": image_id}}}
            raise AssertionError(f"unexpected registry lookup: {ref}")

        def publish_run(command, *, capture=False, cwd=None):
            if command[0] == "skopeo":
                source, target = command[-2:]
                copies.append(source)
                tag = target.removeprefix("docker://")
                published[tag] = source.split("@", 1)[1]
            elif command[:3] == ["docker", "image", "inspect"]:
                return image_id
            else:
                self.assertEqual(command[:3], ["docker", "buildx", "build"])

        strict_scan_receipts(output, record)
        with mock.patch.dict(os.environ, {"DOCKER_CONFIG": str(auth_dir), "GITHUB_RUN_ID": "124", "GITHUB_RUN_ATTEMPT": "2"}), \
             mock.patch.object(bi, "load_spec", return_value=self.spec), \
             mock.patch.object(bi.Registry, "get", published_get), \
             mock.patch.object(bi, "run", side_effect=publish_run), \
             mock.patch.object(bi, "verify_carrier"), \
             mock.patch.object(bi.sys, "argv", ["build-inputs.py", "publish-platform", "--output", str(output),
                 "--baseline", str(self.baseline), "--updates", str(updates)]):
            self.assertEqual(bi.main(), 0)
        self.assertCountEqual(copies, ["docker://" + ref for ref in expected_bases.values()])
        record = bi.read_json(output / "platform.json")
        for key in expected_bases:
            self.assertEqual(record["bases"][key]["ref"], expected_bases[key])

    def test_selective_capture_rejects_frozen_package_drift_or_removal(self):
        plan = bi.refresh_plan(self.spec, self.baseline, self.updates_file({"worker-runtime": ["library=2.0-r0"]}))
        role_plan = plan["roles"]["worker-runtime"]["amd64"]
        old = role_plan["manifest"]
        changed = copy.deepcopy(old)
        next(item for item in changed["installed"] if item["name"] == "library")["version"] = "2.0-r0"
        library = next(item for item in changed["apks"] if item["name"] == "library")
        library.update(version="2.0-r0", file="library-2.0-r0.apk", sha256="f" * 64)
        bi.validate_manifest(changed, "worker-runtime", "amd64")
        bi.verify_selective_manifest(changed, role_plan)
        for mutation in ("installed", "apk", "removed"):
            bad = copy.deepcopy(changed)
            if mutation == "installed":
                next(item for item in bad["installed"] if item["name"] == "compiler")["version"] = "3.0-r0"
            elif mutation == "apk":
                next(item for item in bad["apks"] if item["name"] == "compiler")["sha256"] = "f" * 64
            else:
                bad["installed"] = [item for item in bad["installed"] if item["name"] != "compiler"]
            with self.subTest(mutation=mutation), self.assertRaises(bi.InvalidInput):
                bi.verify_selective_manifest(bad, role_plan)

    @mock.patch.dict(os.environ, GITHUB_RUN_ID='124', GITHUB_RUN_ATTEMPT='2')
    def test_assembly_rejects_mismatched_baseline_or_updates_before_publishing(self):
        updates = self.updates_file({"worker-runtime": ["library=2.0-r0"]})
        identity = {"baseline_lock_sha256": bi.sha(bi.canonical(self.lock)),
                    "updates": {"worker-runtime": ["library=2.0-r0"]}}
        input_dir = self.directory / "platforms"
        for arch in bi.ARCHES:
            bases = {}
            for key, base in self.lock["bases"].items():
                child = base["platforms"]["linux/" + arch]["digest"]
                source_name, _ = bi.pinned_ref(base["source"])
                bases[key] = {"source": base["source"], "source_index": base["source_index"],
                              "digest": child, "source_platform_ref": source_name.split(":")[0] + "@" + child,
                              "ref": bi.REGISTRY + "@" + child}
            profiles = {}
            for role in bi.ROLES:
                entry = self.lock["profiles"][role]["platforms"]["linux/" + arch]
                profiles[role] = {**entry, "base": bi.BASES[role], "roots": self.spec["profiles"][role]["roots"],
                                  "payload_sha256": "a" * 64, "replayed": True}
                manifest = bi.read_json(self.baseline / "manifests" / bi.manifest_name(role, arch))
                if role == "worker-runtime":
                    next(item for item in manifest["installed"] if item["name"] == "library")["version"] = "2.0-r0"
                    apk = next(item for item in manifest["apks"] if item["name"] == "library")
                    apk.update(version="2.0-r0", file="library-2.0-r0.apk", sha256="f" * 64)
                    profiles[role]["manifest_sha256"] = bi.sha(bi.canonical(manifest))
                bi.write_json(input_dir / arch / "manifests" / bi.manifest_name(role, arch), manifest)
            record = {"schema_version": 1, "arch": arch, "spec_sha256": bi.sha(bi.canonical(self.spec)),
                      "bases": bases, "profiles": profiles, "selective": copy.deepcopy(identity)}
            record["security_sha256"] = strict_scan_receipts(input_dir / arch, record)
            bi.write_json(input_dir / arch / "platform.json", record)
        for field in ("baseline_lock_sha256", "updates"):
            path = input_dir / "arm64" / "platform.json"
            record = bi.read_json(path)
            record["selective"] = copy.deepcopy(identity)
            record["selective"][field] = "f" * 64 if field == "baseline_lock_sha256" else {}
            bi.write_json(path, record)
            output = self.directory / ("candidate-" + field)
            stderr = io.StringIO()
            with self.subTest(field=field), mock.patch.object(bi, "load_spec", return_value=self.spec), \
                 mock.patch.object(bi.Registry, "get", side_effect=AssertionError("unexpected registry call")), \
                 mock.patch.object(bi.sys, "argv", ["build-inputs.py", "assemble", "--input-dir", str(input_dir),
                     "--output", str(output), "--baseline", str(self.baseline), "--updates", str(updates)]), \
                 contextlib.redirect_stderr(stderr):
                self.assertEqual(bi.main(), 1)
                self.assertFalse(output.exists())
                self.assertIn("selective", stderr.getvalue())
        record["selective"] = identity
        bi.write_json(path, record)
        output = self.directory / "candidate-valid"
        ref = bi.REGISTRY + "@sha256:" + "e" * 64
        with mock.patch.object(bi, "load_spec", return_value=self.spec), \
             mock.patch.object(bi, "verify_carrier"), mock.patch.object(bi, "create_index", return_value=ref), \
             mock.patch.object(bi.sys, "argv", ["build-inputs.py", "assemble", "--input-dir", str(input_dir),
                 "--output", str(output), "--baseline", str(self.baseline), "--updates", str(updates)]), \
             contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(bi.main(), 0)
        candidate_lock = bi.read_json(output / "lock.json")
        bi.validate_lock(candidate_lock, output / "manifests", self.spec)
        for role in bi.ROLES:
            for arch in bi.ARCHES:
                actual = bi.read_json(output / "manifests" / bi.manifest_name(role, arch))
                if role == "worker-runtime":
                    self.assertEqual(next(row["version"] for row in actual["installed"] if row["name"] == "library"), "2.0-r0")
                else:
                    self.assertEqual(actual, bi.read_json(self.baseline / "manifests" / bi.manifest_name(role, arch)))

    def test_cli_rejects_missing_baseline_and_updates_without_baseline(self):
        script = str(Path(__file__).with_name("build-inputs.py"))
        updates = self.updates_file({"worker-runtime": ["library=2.0-r0"]})
        for options in (("--baseline", str(self.directory / "missing")), ("--updates", str(updates))):
            result = subprocess.run([bi.sys.executable, script, "preflight", *options], text=True, capture_output=True)
            with self.subTest(options=options):
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("build-inputs:", result.stderr)


class SnapshotIdentityTests(unittest.TestCase):
    def snapshot(self, directory, *, index_evidence):
        (directory / "apks").mkdir(parents=True)
        (directory / "evidence" / "trusted-keys").mkdir(parents=True)
        (directory / "evidence" / "trusted-keys" / "fixture.pub").write_bytes(b"fixture key")
        (directory / "evidence" / "index.tar.gz").write_bytes(index_evidence)
        (directory / "before.tsv").write_text("base\t1.0-r0\tx86_64\n")
        (directory / "installed.tsv").write_text("base\t1.0-r0\tx86_64\ncompiler\t1.0-r0\tx86_64\nlibrary\t1.0-r0\tx86_64\n")
        (directory / "downloaded.tsv").write_text(
            "compiler-1.0-r0.apk\tcompiler\t1.0-r0\tx86_64\n"
            "library-1.0-r0.apk\tlibrary\t1.0-r0\tx86_64\n")
        for name in ("compiler", "library"):
            (directory / "apks" / (name + "-1.0-r0.apk")).write_bytes((name + " signed fixture").encode())
        (directory / "roots.txt").write_text("compiler=1.0-r0\n")
        (directory / "alpine-arch.txt").write_text("x86_64\n")
        (directory / "apk-tools.txt").write_text("apk-tools fixture\n")
        manifest = bi.snapshot_manifest(directory, "worker-runtime", "amd64", "sha256:" + "a" * 64)
        payload = bi.prepare_snapshot(directory, manifest)
        return manifest, {"manifest_sha256": bi.sha(bi.canonical(manifest)), "payload_sha256": payload}

    def test_unchanged_transaction_has_stable_manifest_despite_index_churn(self):
        with tempfile.TemporaryDirectory() as temp:
            first, _ = self.snapshot(Path(temp) / "first", index_evidence=b"old index")
            second, _ = self.snapshot(Path(temp) / "second", index_evidence=b"new index")
            self.assertEqual(first, second)
            self.assertEqual(bi.sha(bi.canonical(first)), bi.sha(bi.canonical(second)))

    def test_corrupted_apk_is_rejected_even_if_payload_identity_is_recomputed(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp) / "snapshot"
            _, profile = self.snapshot(directory, index_evidence=b"index")
            bi.verify_snapshot(directory, profile, "worker-runtime", "amd64")
            (directory / "apks" / "compiler-1.0-r0.apk").write_bytes(b"tampered fixture")
            profile["payload_sha256"] = bi.snapshot_payload_digest(directory)
            with self.assertRaises(bi.InvalidInput):
                bi.verify_snapshot(directory, profile, "worker-runtime", "amd64")

    def test_snapshot_cannot_be_substituted_for_another_manifest_or_payload(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp) / "snapshot"
            _, profile = self.snapshot(directory, index_evidence=b"index")
            for field in ("manifest_sha256", "payload_sha256"):
                changed = {**profile, field: "f" * 64}
                with self.subTest(field=field), self.assertRaises(bi.InvalidInput):
                    bi.verify_snapshot(directory, changed, "worker-runtime", "amd64")


class InputManifestTests(unittest.TestCase):
    def test_real_spec_has_five_roles_and_retained_alpine_builder(self):
        spec = bi.load_spec()
        self.assertEqual(set(spec["profiles"]), set(bi.ROLES))
        self.assertEqual(spec["profiles"]["cgo-builder"]["base"], "go")
        self.assertEqual(spec["profiles"]["supercronic-builder"]["base"], "go")
        self.assertEqual(spec["profiles"]["clamav-builder"]["base"], "alpine")
        self.assertEqual(spec["profiles"]["clamav-builder"]["source"], bi.CLAMAV_SOURCE)

    def test_duplicate_json_keys_are_rejected_before_validation(self):
        with self.assertRaises(bi.InvalidInput):
            bi.decode('{"schema_version":1,"schema_version":1}')

    def test_each_native_platform_accepts_its_full_transaction(self):
        for arch in bi.ARCHES:
            with self.subTest(arch=arch):
                bi.validate_manifest(example_manifest(arch=arch))

    def test_missing_transitive_package_is_rejected(self):
        value = example_manifest()
        value["apks"].pop()
        with self.assertRaisesRegex(bi.InvalidInput, "missing from APK transaction"):
            bi.validate_manifest(value)

    def test_base_provided_unchanged_package_does_not_require_old_apk(self):
        value = example_manifest()
        self.assertNotIn("base", [x["name"] for x in value["apks"]])
        bi.validate_manifest(value)

    def test_upgraded_base_package_requires_preserved_apk(self):
        value = example_manifest()
        value["installed"][0]["version"] = "1.0-r1"
        with self.assertRaisesRegex(bi.InvalidInput, "missing from APK transaction"):
            bi.validate_manifest(value)

    def test_manifest_rejects_mixed_architecture_extra_files_and_invalid_identity(self):
        mutations = {
            "mixed architecture": lambda x: x["apks"][0].update(arch="aarch64"),
            "wrong platform": lambda x: x.update(platform="linux/s390x"),
            "wrong native name": lambda x: x.update(alpine_arch="aarch64"),
            "traversal": lambda x: x["apks"][0].update(file="../compiler-1.0-r0.apk"),
            "unlisted APK": lambda x: x["apks"][0].update(name="unexpected"),
            "zero digest": lambda x: x["apks"][0].update(sha256="0" * 64),
            "negative bytes": lambda x: x["apks"][0].update(size=-1),
            "boolean bytes": lambda x: x["apks"][0].update(size=True),
            "duplicate APK": lambda x: x["apks"].append(copy.deepcopy(x["apks"][0])),
            "duplicate inventory": lambda x: x["installed"].append(copy.deepcopy(x["installed"][0])),
            "missing root": lambda x: x.update(roots=["missing=1.0-r0"]),
            "untrusted key path": lambda x: x["trusted_keys"][0].update(name="../test.pub"),
            "unknown field": lambda x: x.update(allow_untrusted=True),
        }
        for label, mutate in mutations.items():
            with self.subTest(label=label):
                value = example_manifest()
                mutate(value)
                with self.assertRaises((bi.InvalidInput, TypeError)):
                    bi.validate_manifest(value)

    def test_spec_refuses_floating_roots_unknown_roles_and_storage_changes(self):
        mutations = [lambda x: x["profiles"]["cgo-builder"].update(roots=["gcc"]),
                     lambda x: x["profiles"].pop("supercronic-builder"),
                     lambda x: x.update(registry="docker.io/attacker/input"),
                     lambda x: x["bases"].update(go="golang:latest"),
                     lambda x: x["profiles"]["worker-runtime"].update(base="nginx")]
        for mutate in mutations:
            value = synthetic_v1_spec()
            mutate(value)
            with self.assertRaises(bi.InvalidInput):
                bi.validate_spec(value)

    def test_exact_root_names_cannot_repeat_with_different_versions(self):
        with self.assertRaises(bi.InvalidInput):
            bi.validate_roots(["gcc=1-r0", "gcc=2-r0"])

    def test_package_file_inventory_is_unique_and_native(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "installed.tsv"
            path.write_text("pkg\t1-r0\tx86_64\npkg\t1-r1\tx86_64\n")
            with self.assertRaises(bi.InvalidInput):
                bi.inventory(path)

    def test_real_alpine_mixed_case_package_name_is_preserved_exactly(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "installed.tsv"
            path.write_text("libX11\t1.8.12-r1\tx86_64\n")
            self.assertEqual(bi.inventory(path), [package("libX11", "1.8.12-r1")])
        value = example_manifest()
        value["roots"] = ["libX11=1.0-r0"]
        value["installed"][1]["name"] = "libX11"
        value["apks"][0].update(name="libX11", file="libX11-1.0-r0.apk")
        bi.validate_manifest(value)

    def test_clamav_manifest_binds_the_upstream_source_on_both_platforms(self):
        for arch in bi.ARCHES:
            value = example_manifest("clamav-builder", arch)
            value["source"] = bi.CLAMAV_SOURCE.copy()
            bi.validate_manifest(value, "clamav-builder", arch)
            value["source"]["sha256"] = "f" * 64
            with self.subTest(arch=arch), self.assertRaises(bi.InvalidInput):
                bi.validate_manifest(value, "clamav-builder", arch)

    def test_source_capture_and_retained_bytes_are_verified(self):
        raw = b"source archive fixture"
        source = {**bi.CLAMAV_SOURCE, "sha256": bi.sha(raw)}
        manifest = {"role": "clamav-builder", "source": source}
        with tempfile.TemporaryDirectory() as temp, mock.patch.object(bi, "CLAMAV_SOURCE", source), mock.patch.object(bi.urllib.request, "urlopen", return_value=io.BytesIO(raw)):
            directory = Path(temp)
            bi.capture_source(directory, source)
            bi.verify_source(directory, manifest)
            (directory / "source" / source["file"]).write_bytes(b"changed")
            with self.assertRaisesRegex(bi.InvalidInput, "source bytes mismatch"):
                bi.verify_source(directory, manifest)
        with tempfile.TemporaryDirectory() as temp, mock.patch.object(bi.urllib.request, "urlopen", return_value=io.BytesIO(b"wrong source")):
            with self.assertRaisesRegex(bi.InvalidInput, "downloaded ClamAV source bytes mismatch"):
                bi.capture_source(Path(temp), bi.CLAMAV_SOURCE)

    def test_builder_consumer_requires_locked_role_mount_and_roots(self):
        lock = bi.read_json(bi.LOCK)
        text = (bi.ROOT / 'deploy/allinone/Dockerfile').read_text()
        profile = lock['profiles']['clamav-builder']
        def verify_core(value):
            bi.verify_clamav_consumer(value, lock, required=True)
            bi.verify_dockerfile_roots(value, 'core', lock)
        verify_core(text)
        for changed in (text.replace(profile["ref"], bi.REGISTRY + "@sha256:" + "f" * 64),
                        text.replace("from=clamav-builder-inputs", "from=worker-runtime-inputs"),
                        text.replace("--network=none ", ""),
                        text.replace(bi.effective_roots(profile, 'amd64')[0], "invalid-pin=0-r0")):
            with self.assertRaises(bi.InvalidInput):
                verify_core(changed)
        with self.assertRaises(bi.InvalidInput):
            bi.verify_clamav_consumer(text, {"profiles": {}})
        with self.assertRaises(bi.InvalidInput):
            bi.verify_clamav_consumer("FROM alpine\n", lock, required=True)


class ProjectionTests(unittest.TestCase):
    def setUp(self):
        self.lock = {"profiles": {role: {"platforms": {"linux/" + arch: {"manifest_sha256": bi.sha((role + arch).encode()), "ref": bi.REGISTRY + "@sha256:" + "e" * 64} for arch in bi.ARCHES}} for role in bi.ROLES}}

    def test_other_roles_do_not_change_worker_binary_input(self):
        previous = bi.projection_bytes(self.lock)
        for role in ("core-runtime", "supercronic-builder", "clamav-builder"):
            for entry in self.lock["profiles"][role]["platforms"].values():
                entry["manifest_sha256"] = "f" * 64
        self.assertEqual(previous, bi.projection_bytes(self.lock))

    def test_each_worker_platform_input_changes_projection(self):
        previous = bi.projection_bytes(self.lock)
        for role in bi.WORKER_ROLES:
            for arch in bi.ARCHES:
                value = copy.deepcopy(self.lock)
                value["profiles"][role]["platforms"]["linux/" + arch]["manifest_sha256"] = "f" * 64
                self.assertNotEqual(previous, bi.projection_bytes(value))

    def test_storage_and_provenance_are_not_worker_content_identity(self):
        previous = bi.projection_bytes(self.lock)
        for profile in self.lock["profiles"].values():
            for entry in profile["platforms"].values():
                entry["ref"] = "docker.io/example/mirror@sha256:" + "9" * 64
                entry["captured_at"] = "later"
        self.assertEqual(previous, bi.projection_bytes(self.lock))

    def test_projection_is_exact_compact_four_item_protocol(self):
        raw = bi.projection_bytes(self.lock)
        parsed = json.loads(raw)
        self.assertEqual(list(parsed), ["schema_version", "inputs"])
        self.assertEqual(len(parsed["inputs"]), 4)
        self.assertEqual([(x["role"], x["platform"]) for x in parsed["inputs"]], [(role, "linux/" + arch) for role in bi.WORKER_ROLES for arch in bi.ARCHES])
        self.assertNotIn(b" ", raw)


class RuntimeNormalizationTests(unittest.TestCase):
    def test_core_adoption_preserves_normalization_for_platform_specific_roots(self):
        previous = bi.read_json(bi.LOCK)
        candidate = copy.deepcopy(previous)
        candidate["schema_version"] = 2
        profile = candidate["profiles"]["core-runtime"]
        name, version = profile["roots"][0].split("=", 1)
        profile["platform_overrides"] = {"linux/arm64": {name: version + ".1"}}
        original = (bi.ROOT / "deploy/allinone/Dockerfile").read_text()
        updated = bi.rewrite_dockerfile_roots(original, "core", previous, candidate)
        bi.verify_dockerfile_roots(updated, "core", candidate)
        self.assertIn('sh /tmp/normalize-runtime.sh begin &&', updated)
        self.assertIn('sh /tmp/normalize-runtime.sh core', updated)
        self.assertEqual(bi.rewrite_dockerfile_roots(updated, "core", candidate, previous), original)

    def test_transactions_preserve_accounts_and_normalize_inert_tree(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            for name in ("tmp", "etc", "usr/share/fonts", "var/log", "var/cache/fontconfig", "bin"):
                (root / name).mkdir(parents=True, exist_ok=True)
            shadow = root / "etc/shadow"
            shadow.write_text("root:!:18000:0:99999:7:::\nexisting:*:17000:1:2:3:4:5:6\n")
            shadow.chmod(0o640)
            inherited_fonts = root / "usr/share/fonts/inherited"
            inherited_fonts.mkdir()
            os.utime(inherited_fonts, (1000000000, 1000000000))
            old = root / "usr/share/fonts/unchanged"
            old.write_text("original")
            os.utime(old, (1000000000, 1000000000))
            old_stat = old.stat()
            script = bi.ROOT / "scripts/normalize-runtime.sh"
            subprocess.run(["sh", str(script), "begin", str(root)], check=True)
            with shadow.open("a") as output:
                output.write("newlocked:!:20000:1:2:3:4:5:6\nnewopen:hash:20000:1:2:3:4:5:6\n")
            (root / "etc/shadow-").write_text("backup")
            (root / "var/log/apk.log").write_text("variable log")
            (root / "var/cache/fontconfig/old.cache-9").write_text("old cache")
            target = root / "usr/share/fonts/target"
            target.write_text("new font")
            link = root / "usr/share/fonts/link"
            link.symlink_to("unchanged")
            mounted = root / "etc/resolv.conf"
            mounted.write_text("injected mount")
            mounted_mtime = mounted.stat().st_mtime_ns
            fc_cache = root / "bin/fc-cache"
            fc_cache.write_text('#!/bin/sh\nset -eu\ntest "$(stat -c %Y "$FIXTURE_ROOT/usr/share/fonts")" = 946684800\nprintf cache > "$FIXTURE_ROOT/var/cache/fontconfig/new.cache-9"\n')
            fc_cache.chmod(0o755)
            env = {**os.environ, "PATH": str(root / "bin") + os.pathsep + os.environ["PATH"], "FIXTURE_ROOT": str(root)}
            subprocess.run(["sh", str(script), "worker", str(root)], env=env, check=True)
            self.assertEqual(shadow.read_text(), "root:!:18000:0:99999:7:::\nexisting:*:17000:1:2:3:4:5:6\nnewlocked:!::1:2:3:4:5:6\nnewopen:hash:20000:1:2:3:4:5:6\n")
            self.assertEqual(shadow.stat().st_mode & 0o777, 0o640)
            self.assertEqual((old.stat().st_mtime_ns, old.stat().st_ctime_ns), (old_stat.st_mtime_ns, old_stat.st_ctime_ns))
            self.assertEqual(mounted.stat().st_mtime_ns, mounted_mtime)
            dangling = root / "dangling"
            dangling.symlink_to("missing")
            hidden = root / ".hidden"
            hidden.touch()
            os.utime(hidden, (2200000000, 2200000000))
            zone = root / "zone"
            zone.write_text("tzdata")
            os.utime(zone, (1000000000, 1000000000))
            os.link(zone, root / "alias")
            with tempfile.NamedTemporaryFile() as external:
                outside = Path(external.name)
                before = outside.stat().st_mtime_ns
                (root / "external").symlink_to(outside)
                subprocess.run(["sh", str(script), "tree", str(root)], check=True)
                self.assertEqual(outside.stat().st_mtime_ns, before)
            self.assertTrue(zone.samefile(root / "alias"))
            self.assertEqual(zone.stat().st_mtime, 946684800)
            for path in (root, hidden, mounted, old, target, link, dangling, inherited_fonts, root / "usr/share/fonts", root / "var/cache/fontconfig/new.cache-9", root / "tmp"):
                self.assertEqual(path.lstat().st_mtime_ns, 946684800_000000000, str(path))
            self.assertFalse((root / "etc/shadow-").exists())
            self.assertFalse((root / "var/log/apk.log").exists())
            self.assertFalse((root / "var/cache/fontconfig/old.cache-9").exists())

    def test_user_normalization_leaves_other_accounts_and_unlocked_user_unchanged(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            for name in ("tmp", "etc", "home/xirang"):
                (root / name).mkdir(parents=True, exist_ok=True)
            shadow = root / "etc/shadow"
            shadow.write_text("root:!:111:0:99999:7:::\nxirang:!:222:0:99999:7:::\n")
            script = bi.ROOT / "scripts/normalize-runtime.sh"
            subprocess.run(["sh", str(script), "user", str(root)], check=True)
            self.assertEqual(shadow.read_text(), "root:!:111:0:99999:7:::\nxirang:!::0:99999:7:::\n")
            shadow.write_text("root:!:111:0:99999:7:::\nxirang:hash:222:0:99999:7:::\n")
            subprocess.run(["sh", str(script), "user", str(root)], check=True)
            self.assertIn("xirang:hash:222:", shadow.read_text())


class BundledTransactionTests(unittest.TestCase):
    def run_merge(self, *, initial=None, result=None, worker_version="2-r0", worker_arch="x86_64", bad_signature=False, role="worker-runtime", base_pin="base=1-r0"):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            core, worker, binaries = (root / name for name in ("core", "worker", "bin"))
            core.mkdir()
            (worker / "apks").mkdir(parents=True)
            binaries.mkdir()
            initial = initial or "base\t1-r0\tx86_64\nshared\t1-r0\tx86_64\n"
            if result is None:
                result = f"base\t1-r0\tx86_64\nextra\t1-r0\tnoarch\nshared\t{worker_version}\tx86_64\n"
            (root / "state").write_text(initial)
            (root / "result").write_text(result)
            for directory, input_role in ((core, "core-runtime"), (worker, role)):
                for name, value in (("role.txt", input_role), ("platform.txt", "linux/amd64"),
                                    ("alpine-arch.txt", "x86_64"), ("apk-tools.txt", "fixture apk")):
                    (directory / name).write_text(value + "\n")
            (core / "installed.tsv").write_text("base\t1-r0\tx86_64\nshared\t1-r0\tx86_64\n")
            (core / "install.sh").write_text('#!/bin/sh\ncat "$TEST_STATE"\n')
            files = ["extra-1-r0.apk", f"shared-{worker_version}.apk"]
            (worker / "apks.files").write_text("".join(name + "\n" for name in files))
            (worker / "roots.txt").write_text(f"{base_pin}\nextra=1-r0\nshared={worker_version}\n")
            base_row = base_pin.replace("=", "\t") + "\tx86_64\n"
            (worker / "installed.tsv").write_text(base_row + f"extra\t1-r0\tnoarch\nshared\t{worker_version}\t{worker_arch}\n")
            for name in files:
                (worker / "apks" / name).write_text("fixture " + name)
            for directory in (core, worker):
                paths = sorted(path for path in directory.rglob("*") if path.is_file())
                (directory / "files.sha256").write_text("".join(bi.sha(path.read_bytes()) + "  " + str(path.relative_to(directory)) + "\n" for path in paths))
            apk = binaries / "apk"
            apk.write_text('''#!/bin/sh
case "$*" in
  --print-arch) echo x86_64 ;;
  --version) echo 'fixture apk' ;;
  'version -t 1-r0 2-r0') echo '<' ;;
  'version -t 1-r0 1-r0') echo '=' ;;
  'version -t 1-r0 0-r0') echo '>' ;;
  '--no-network verify '*) [ "$BAD_SIGNATURE" = 0 ] ;;
  '--no-network --no-cache --repositories-file /dev/null add '*) cp "$TEST_RESULT" "$TEST_STATE" ;;
  *) exit 1 ;;
esac
''')
            apk.chmod(0o755)
            env = {**os.environ, "PATH": str(binaries) + os.pathsep + os.environ["PATH"],
                   "TEST_STATE": str(root / "state"), "TEST_RESULT": str(root / "result"),
                   "BAD_SIGNATURE": "1" if bad_signature else "0"}
            return subprocess.run(["sh", str(bi.ROOT / "scripts/install-bundled-worker-inputs.sh"), "amd64", str(core), str(worker)], env=env, text=True, capture_output=True)

    def test_bundled_base_provided_worker_root_must_match(self):
        for pin in ("base=2-r0", "absent=1-r0"):
            with self.subTest(pin=pin):
                result = self.run_merge(base_pin=pin)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("missing Worker root: " + pin, result.stderr)

    def test_same_version_noarch_apk_retains_installed_native_identity(self):
        self.assertEqual(self.run_merge(worker_version="1-r0", worker_arch="noarch").returncode, 0)
        result = "base\t1-r0\tx86_64\nextra\t1-r0\tnoarch\nshared\t1-r0\tnoarch\n"
        outcome = self.run_merge(worker_version="1-r0", worker_arch="noarch", result=result)
        self.assertNotEqual(outcome.returncode, 0)
        self.assertIn("combined installed package inventory mismatch", outcome.stderr)

    def test_merge_accepts_only_the_exact_expected_union(self):
        self.assertEqual(self.run_merge().returncode, 0)
        for result in ("base\t1-r0\tx86_64\nshared\t2-r0\tx86_64\n",
                       "base\t1-r0\tx86_64\nextra\t1-r0\tnoarch\nshared\t2-r0\tx86_64\nunexpected\t1-r0\tx86_64\n",
                       "base\t1-r0\tx86_64\nextra\t1-r0\tnoarch\nshared\t1-r0\tx86_64\n"):
            with self.subTest(result=result):
                outcome = self.run_merge(result=result)
                self.assertNotEqual(outcome.returncode, 0)
                self.assertIn("combined installed package inventory mismatch", outcome.stderr)

    def test_merge_rejects_wrong_core_role_signature_and_downgrade(self):
        for arguments, message in (({"initial": "base\t1-r0\tx86_64\n"}, "Core installed inventory mismatch"),
                                   ({"role": "core-runtime"}, "Worker input role mismatch"),
                                   ({"bad_signature": True}, "signature verification"),
                                   ({"worker_version": "0-r0"}, "would downgrade")):
            with self.subTest(arguments=arguments):
                outcome = self.run_merge(**arguments)
                self.assertNotEqual(outcome.returncode, 0)
                self.assertIn(message, outcome.stderr)


class ArchiveBoundaryTests(unittest.TestCase):
    def test_runtime_cannot_bypass_the_verified_installation(self):
        text = (bi.ROOT / 'deploy/allinone/Dockerfile').read_text()
        lock = bi.read_json(bi.LOCK)
        bi.verify_runtime_stages(text, lock)
        for old, new in [('FROM bundled-runtime\n', 'FROM runtime-installed\n'),
                         ('COPY --from=runtime-installed / /rootfs/', 'COPY --from=web-builder / /rootfs/'),
                         ('COPY --link --from=scanner-seed /daily/ /', 'COPY --link --from=scanner-seed /main/ /')]:
            with self.subTest(old=old), self.assertRaises(bi.InvalidInput):
                bi.verify_runtime_stages(text.replace(old, new), lock)

    def test_bundled_consumer_requires_a_regular_normalizer(self):
        text = (bi.ROOT / "deploy/allinone/Dockerfile").read_text()
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            (root / "scripts").mkdir()
            shutil.copyfile(bi.ROOT / "scripts/install-bundled-worker-inputs.sh", root / "scripts/install-bundled-worker-inputs.sh")
            with mock.patch.object(bi, "ROOT", root):
                with self.assertRaises(bi.InvalidInput):
                    bi.verify_bundled_consumer(text)
                (root / "scripts/normalize-runtime.sh").symlink_to(root / "scripts/install-bundled-worker-inputs.sh")
                with self.assertRaises(bi.InvalidInput):
                    bi.verify_bundled_consumer(text)

    def test_bundled_consumer_binds_both_locked_inputs_and_helper(self):
        text = (bi.ROOT / "deploy/allinone/Dockerfile").read_text()
        bi.verify_bundled_consumer(text)
        for old, new in (("--network=none --mount=from=core-runtime-inputs,source=/inputs,target=/core-inputs", "--mount=from=core-runtime-inputs,source=/inputs,target=/core-inputs"),
                         ("from=worker-runtime-inputs,source=/inputs,target=/worker-inputs", "from=core-runtime-inputs,source=/inputs,target=/worker-inputs"),
                         ("source=scripts/install-bundled-worker-inputs.sh", "source=scripts/install-apk-inputs.sh"),
                         ("source=scripts/normalize-runtime.sh", "source=scripts/install-apk-inputs.sh"),
                         ("sh /tmp/normalize-runtime.sh worker", "true"),
                         ('sh /tmp/install-bundled-worker-inputs.sh "$TARGETARCH" /core-inputs /worker-inputs', 'sh /tmp/install-bundled-worker-inputs.sh "$TARGETARCH" /worker-inputs /core-inputs')):
            with self.subTest(old=old), self.assertRaises(bi.InvalidInput):
                bi.verify_bundled_consumer(text.replace(old, new))

    def test_bundled_archives_map_apks_to_worker_installed_rows_for_both_platforms(self):
        for arch, alpine_arch in bi.ARCHES.items():
            with self.subTest(arch=arch):
                manifest_path = bi.LOCK.parent / "manifests" / bi.manifest_name("worker-runtime", arch)
                manifest = bi.validate_manifest(bi.read_json(manifest_path), "worker-runtime", arch)
                installed = {row["name"]: row for row in manifest["installed"]}
                for apk in manifest["apks"]:
                    self.assertEqual(apk["file"], apk["name"] + "-" + apk["version"] + ".apk")
                    self.assertEqual({key: apk[key] for key in ("name", "version", "arch")}, installed[apk["name"]])
                    self.assertIn(apk["arch"], (alpine_arch, "noarch"))

    def test_capture_fetches_missing_metadata_packages_and_upgrades_only(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            before = directory / "before.tsv"
            installed = directory / "installed.tsv"
            downloaded = directory / "downloaded.tsv"
            before.write_text("base\t1-r0\tx86_64\nlibrary\t1-r0\tx86_64\n")
            installed.write_text("base\t1-r0\tx86_64\nlibrary\t2-r0\tx86_64\nlibreoffice\t25.8.1.1-r5\tx86_64\n")
            downloaded.write_text("library-2-r0.hash.apk\tlibrary\t2-r0\tx86_64\n")
            command = ["sh", str(bi.CAPTURE), "--missing-packages", str(before), str(installed), str(downloaded)]
            self.assertEqual(subprocess.check_output(command, text=True).splitlines(), ["libreoffice=25.8.1.1-r5"])
            downloaded.write_text("library-1-r0.hash.apk\tlibrary\t1-r0\tx86_64\n")
            self.assertEqual(subprocess.check_output(command, text=True).splitlines(), ["library=2-r0", "libreoffice=25.8.1.1-r5"])
            downloaded.write_text("")
            self.assertEqual(subprocess.check_output(command, text=True).splitlines(), ["library=2-r0", "libreoffice=25.8.1.1-r5"])

    def test_consumer_cannot_add_online_apk_fallback_with_global_options(self):
        for instruction in ("RUN apk add foo", "RUN apk --no-cache add foo", "RUN apk --update-cache add foo", "RUN /sbin/apk --no-cache add foo", "RUN sh -c 'apk update'", "RUN set -eu;apk fetch foo", 'RUN ["apk", "--no-cache", "add", "foo"]', "RUN /tmp/apk.static --update-cache add foo"):
            with self.subTest(instruction=instruction), self.assertRaises(bi.InvalidInput):
                bi.reject_direct_apk_commands(instruction)
        bi.reject_direct_apk_commands("# apk add appears only in historical commentary\nRUN rm -rf /var/cache/apk/*\nRUN sh /build-inputs/install.sh cgo-builder amd64 -- gcc=1-r0")

    def test_cache_name_is_normalized_from_native_apk_metadata_without_changing_bytes(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / "apks").mkdir()
            (directory / "apks/pkg.with.dots-1.2-r0.aabbccdd.apk").write_bytes(b"signed original")
            (directory / "downloaded.tsv").write_text("pkg.with.dots-1.2-r0.aabbccdd.apk\tpkg.with.dots\t1.2-r0\tx86_64\n")
            bi.normalize_cached_apks(directory, [package("pkg.with.dots", "1.2-r0")], "x86_64")
            self.assertEqual((directory / "apks/pkg.with.dots-1.2-r0.apk").read_bytes(), b"signed original")
            self.assertEqual(len(list((directory / "apks").iterdir())), 1)

    def test_cache_metadata_must_match_installed_identity_and_cover_every_file(self):
        rows = ["pkg.hash.apk\tpkg\t2-r0\tx86_64\n", "pkg.hash.apk\tpkg\t1.0-r0\taarch64\n", "../pkg.hash.apk\tpkg\t1.0-r0\tx86_64\n", "", "pkg.hash.apk\tpkg\t1.0-r0\tx86_64\npkg.hash.apk\tpkg\t1.0-r0\tx86_64\n"]
        for row in rows:
            with self.subTest(row=row), tempfile.TemporaryDirectory() as temp:
                directory = Path(temp)
                (directory / "apks").mkdir()
                (directory / "apks/pkg.hash.apk").write_bytes(b"original")
                (directory / "downloaded.tsv").write_text(row)
                with self.assertRaises(bi.InvalidInput):
                    bi.normalize_cached_apks(directory, [package("pkg")], "x86_64")

    def test_signed_noarch_identity_is_preserved_for_local_replay(self):
        for arch in ("x86_64", "aarch64"):
            with self.subTest(arch=arch), tempfile.TemporaryDirectory() as temp:
                directory = Path(temp)
                (directory / "apks").mkdir()
                (directory / "apks/git-init-template-2.54.0-r0.aabbccdd.apk").write_bytes(b"signed noarch package")
                (directory / "downloaded.tsv").write_text("git-init-template-2.54.0-r0.aabbccdd.apk\tgit-init-template\t2.54.0-r0\tnoarch\n")
                online = [package("base", arch=arch), package("git-init-template", "2.54.0-r0", arch)]
                offline = bi.normalize_cached_apks(directory, online, arch)
                self.assertEqual(online[1]["arch"], arch)
                self.assertEqual(offline, [package("base", arch=arch), package("git-init-template", "2.54.0-r0", "noarch")])

    def test_noarch_cannot_hide_foreign_native_online_inventory(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / "apks").mkdir()
            (directory / "apks/pkg.hash.apk").write_bytes(b"signed noarch")
            (directory / "downloaded.tsv").write_text("pkg.hash.apk\tpkg\t1.0-r0\tnoarch\n")
            with self.assertRaisesRegex(bi.InvalidInput, "different native architecture"):
                bi.normalize_cached_apks(directory, [package("pkg", arch="aarch64")], "x86_64")

    def test_payload_identity_detects_byte_replacement_and_additional_files(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / "pkg.apk").write_bytes(b"original")
            original = bi.snapshot_payload_digest(directory)
            (directory / "pkg.apk").write_bytes(b"replaced")
            self.assertNotEqual(original, bi.snapshot_payload_digest(directory))
            (directory / "pkg.apk").write_bytes(b"original")
            (directory / "extra.apk").write_bytes(b"extra")
            self.assertNotEqual(original, bi.snapshot_payload_digest(directory))

    def test_archive_symlinks_are_rejected(self):
        with tempfile.TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / "bad.apk").symlink_to("/etc/passwd")
            with self.assertRaises(bi.InvalidInput):
                bi.snapshot_payload_digest(directory)

    def test_original_index_requires_one_exact_native_platform(self):
        index = {"manifests": [{"digest": "sha256:" + "a" * 64, "platform": {"os": "linux", "architecture": "amd64"}}, {"digest": "sha256:" + "b" * 64, "platform": {"os": "linux", "architecture": "arm64", "variant": "v8"}}]}
        self.assertEqual(bi.select_platform(index, "arm64"), "sha256:" + "b" * 64)
        index["manifests"].append(copy.deepcopy(index["manifests"][0]))
        with self.assertRaises(bi.InvalidInput):
            bi.select_platform(index, "amd64")

    def test_registry_reference_parsing_does_not_change_source_digest(self):
        ref = "golang:1.27.3-alpine3.24@sha256:" + "a" * 64
        self.assertEqual(bi.Registry.split(ref), ("library/golang", "sha256:" + "a" * 64))
        self.assertEqual(bi.Registry.split(bi.REGISTRY + ":inputs-test"), ("linnea7171/xirang", "inputs-test"))
        for value in ("https://example.com/data", "evil.example/repo/image@sha256:" + "a" * 64):
            with self.assertRaises(bi.InvalidInput):
                bi.Registry.split(value)

    def test_retained_refs_cannot_point_to_a_product_tag_or_other_registry(self):
        for value in (bi.REGISTRY + ":latest", "docker.io/example/inputs@sha256:" + "a" * 64):
            with self.assertRaises(bi.InvalidInput):
                bi.retained_ref(value)


class RegistryTransportTests(unittest.TestCase):
    @staticmethod
    def response(value):
        response = io.BytesIO(json.dumps(value).encode())
        response.headers = {}
        return response

    def test_redirect_does_not_send_registry_headers_to_signed_download(self):
        registry = bi.Registry()
        registry.tokens["linnea7171/xirang"] = "fixture"
        value = {"architecture": "amd64", "os": "linux"}
        digest = "sha256:" + bi.sha(json.dumps(value).encode())
        location = "https://download.example.test/config?signature=fixture"

        for blob in (True, False):
            with self.subTest(blob=blob):
                def redirect(request, **kwargs):
                    self.assertEqual(request.get_header("Authorization"), "Bearer fixture")
                    self.assertEqual(request.get_header("Accept"), None if blob else bi.ACCEPT)
                    download = urllib.request.HTTPRedirectHandler().redirect_request(
                        request, None, 307, "Temporary Redirect", {}, location)
                    self.assertEqual(download.full_url, location)
                    self.assertFalse(download.has_header("Authorization"))
                    self.assertFalse(download.has_header("Accept"))
                    return self.response(value)

                with mock.patch.object(urllib.request, "urlopen", side_effect=redirect):
                    self.assertEqual(registry.get(bi.REGISTRY + "@" + digest, blob=blob)["value"], value)

    def test_expired_token_is_refreshed_once_without_changing_digest_verification(self):
        registry = bi.Registry()
        registry.tokens["linnea7171/xirang"] = "expired-fixture"
        value = {"schemaVersion": 2, "manifests": []}
        expected = "sha256:" + bi.sha(json.dumps(value).encode())
        expired = urllib.error.HTTPError("https://registry-1.docker.io", 401, "expired", {}, None)
        self.addCleanup(expired.close)
        with mock.patch.object(bi.urllib.request, "urlopen", side_effect=[expired, self.response({"token": "renewed-fixture"}), self.response(value)]) as transport:
            self.assertEqual(registry.get(bi.REGISTRY + "@" + expected)["digest"], expected)
        self.assertEqual(transport.call_count, 3)
        self.assertEqual(registry.tokens["linnea7171/xirang"], "renewed-fixture")

    def test_second_unauthorized_response_is_not_hidden_or_retried_forever(self):
        registry = bi.Registry()
        registry.tokens["linnea7171/xirang"] = "expired-fixture"
        denied = urllib.error.HTTPError("https://registry-1.docker.io", 401, "denied", {}, None)
        self.addCleanup(denied.close)
        with mock.patch.object(bi.urllib.request, "urlopen", side_effect=[denied, self.response({"token": "renewed-fixture"}), denied]) as transport:
            with self.assertRaises(urllib.error.HTTPError):
                registry.get(bi.REGISTRY + ":test", missing=True)
        self.assertEqual(transport.call_count, 3)

    def test_only_404_is_an_absent_content_addressed_tag(self):
        for code in (403, 429, 500):
            registry = bi.Registry()
            registry.tokens["linnea7171/xirang"] = "fixture"
            error = urllib.error.HTTPError("https://registry-1.docker.io", code, "error", {}, None)
            try:
                with mock.patch.object(bi.urllib.request, "urlopen", side_effect=error):
                    with self.assertRaises(urllib.error.HTTPError):
                        registry.get(bi.REGISTRY + ":test", missing=True)
            finally:
                error.close()


class PublishedIdentityTests(unittest.TestCase):
    def test_published_platform_record_cannot_swap_base_references(self):
        spec = synthetic_v1_spec()
        record = {"schema_version": 1, "arch": "amd64", "bases": {}, "profiles": {}}
        for key, source in spec["bases"].items():
            child = "sha256:" + bi.sha(key.encode())
            raw = json.dumps({"manifests": [{"digest": child, "platform": {"os": "linux", "architecture": "amd64"}}]})
            spec["bases"][key] = source.split("@")[0] + "@sha256:" + bi.sha(raw.encode())
            record["bases"][key] = {"source": spec["bases"][key], "source_index": raw, "digest": child, "source_platform_ref": source.split(":")[0] + "@" + child, "ref": bi.REGISTRY + "@" + child}
        record["spec_sha256"] = bi.sha(bi.canonical(spec))
        for role in bi.ROLES:
            record["profiles"][role] = {**spec["profiles"][role], "replayed": True, "manifest_sha256": "a" * 64, "payload_sha256": "b" * 64, "ref": bi.REGISTRY + "@sha256:" + "c" * 64}
        bi.require_platform(record, spec, "amd64", published=True)
        swapped = copy.deepcopy(record)
        swapped["bases"]["go"]["ref"] = record["bases"]["nginx"]["ref"]
        with self.assertRaisesRegex(bi.InvalidInput, "published base reference"):
            bi.require_platform(swapped, spec, "amd64", published=True)
        wrong_source = copy.deepcopy(record)
        wrong_source["bases"]["go"]["source_platform_ref"] = record["bases"]["go"]["ref"]
        with self.assertRaisesRegex(bi.InvalidInput, "source platform reference"):
            bi.require_platform(wrong_source, spec, "amd64", published=True)

    def test_remote_carrier_config_binds_platform_role_and_both_content_hashes(self):
        profile = {"manifest_sha256": "a" * 64, "payload_sha256": "b" * 64}
        config = {"os": "linux", "architecture": "amd64", "config": {"Labels": {"io.xirang.build-inputs.role": "cgo-builder", "io.xirang.build-inputs.manifest-sha256": "a" * 64, "io.xirang.build-inputs.payload-sha256": "b" * 64}}}
        manifest = {"value": {"config": {"digest": "sha256:" + "c" * 64}}}
        for field in (None, "architecture", "role", "manifest-sha256", "payload-sha256"):
            value = copy.deepcopy(config)
            if field == "architecture":
                value[field] = "arm64"
            elif field:
                value["config"]["Labels"]["io.xirang.build-inputs." + field] = "wrong"
            transport = mock.Mock()
            transport.get.side_effect = [manifest, {"value": value}]
            if field:
                with self.subTest(field=field), self.assertRaises(bi.InvalidInput):
                    bi.verify_carrier(transport, bi.REGISTRY + "@sha256:" + "d" * 64, "cgo-builder", "amd64", profile)
            else:
                bi.verify_carrier(transport, bi.REGISTRY + "@sha256:" + "d" * 64, "cgo-builder", "amd64", profile)


class ScannerInputTests(unittest.TestCase):
    def test_only_pinned_official_data_stage_and_mount_are_permitted(self):
        stage = "FROM --platform=linux/amd64 docker.io/clamav/clamav@sha256:" + "a" * 64 + " AS scanner-definitions\n"
        mount = "RUN --network=none --mount=from=scanner-definitions,source=/var/lib/clamav,target=/run/xirang-build/cvd true\n"
        bi.verify_scanner_consumer(stage + mount)
        for text in (stage.replace("@sha256:" + "a" * 64, ":latest") + mount,
                     stage + mount + "COPY --from=scanner-definitions /bin/sh /bin/sh\n",
                     stage + mount.replace("/var/lib/clamav", "/etc")):
            with self.subTest(text=text), self.assertRaises(bi.InvalidInput):
                bi.verify_scanner_consumer(text)


if __name__ == "__main__":
    unittest.main()
