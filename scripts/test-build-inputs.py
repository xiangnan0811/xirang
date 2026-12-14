#!/usr/bin/env python3
"""Failure boundaries for the build-input trust and identity contracts."""
import copy
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import subprocess
import unittest
from unittest import mock
import urllib.error
import urllib.request

module_spec = importlib.util.spec_from_file_location("build_inputs", Path(__file__).with_name("build-inputs.py"))
bi = importlib.util.module_from_spec(module_spec)
module_spec.loader.exec_module(bi)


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
            value = copy.deepcopy(bi.load_spec())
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

    def test_four_role_lock_uses_its_historical_spec(self):
        lock = bi.read_json(bi.LOCK)
        legacy_spec = {
            "schema_version": 1,
            "registry": lock["registry"],
            "bases": {key: value["source"] for key, value in lock["bases"].items()},
            "profiles": {role: {key: value[key] for key in ("base", "roots", "source") if key in value}
                         for role, value in lock["profiles"].items()},
        }
        manifests = bi.LOCK.parent / "manifests"
        bi.validate_spec(legacy_spec)
        bi.validate_lock(lock, manifests, legacy_spec)
        if "clamav-builder" in lock["profiles"]:
            del lock["profiles"]["clamav-builder"]
            del legacy_spec["profiles"]["clamav-builder"]
            lock["spec_sha256"] = bi.sha(bi.canonical(legacy_spec))
            bi.validate_lock(lock, manifests, legacy_spec)
        changed_spec = copy.deepcopy(legacy_spec)
        roots = changed_spec["profiles"]["worker-runtime"]["roots"]
        roots[roots.index(next(root for root in roots if root.startswith("xz=")))] = "xz=0-r0"
        with self.assertRaisesRegex(bi.InvalidInput, "input requirements changed"):
            bi.validate_lock(lock, manifests, changed_spec)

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
        profile = {"ref": bi.REGISTRY + "@sha256:" + "e" * 64, "roots": ["build-base=0.5-r3"]}
        lock = {"profiles": {"clamav-builder": profile}}
        text = ('FROM ' + profile["ref"] + ' AS clamav-builder-inputs\n'
                'RUN --network=none --mount=from=clamav-builder-inputs,source=/inputs,target=/build-inputs '
                'sh /build-inputs/install.sh clamav-builder "$TARGETARCH" -- build-base=0.5-r3\n')
        bi.verify_clamav_consumer(text, lock, required=True)
        for changed in (text.replace(profile["ref"], bi.REGISTRY + "@sha256:" + "f" * 64),
                        text.replace("from=clamav-builder-inputs", "from=worker-runtime-inputs"),
                        text.replace("--network=none ", ""),
                        text.replace("build-base=0.5-r3", "build-base=0.5-r4")):
            with self.assertRaises(bi.InvalidInput):
                bi.verify_clamav_consumer(changed, lock, required=True)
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


class BundledTransactionTests(unittest.TestCase):
    def run_merge(self, *, initial=None, result=None, worker_version="2-r0", worker_arch="x86_64", bad_signature=False, role="worker-runtime"):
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
            (worker / "installed.tsv").write_text(f"extra\t1-r0\tnoarch\nshared\t{worker_version}\t{worker_arch}\n")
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
    def test_bundled_consumer_binds_both_locked_inputs_and_helper(self):
        text = (bi.ROOT / "deploy/allinone/Dockerfile").read_text()
        bi.verify_bundled_consumer(text)
        for old, new in (("--network=none --mount=from=core-runtime-inputs,source=/inputs,target=/core-inputs", "--mount=from=core-runtime-inputs,source=/inputs,target=/core-inputs"),
                         ("from=worker-runtime-inputs,source=/inputs,target=/worker-inputs", "from=core-runtime-inputs,source=/inputs,target=/worker-inputs"),
                         ("source=scripts/install-bundled-worker-inputs.sh", "source=scripts/install-apk-inputs.sh"),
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
        with mock.patch.object(bi.urllib.request, "urlopen", side_effect=[expired, self.response({"token": "renewed-fixture"}), self.response(value)]) as transport:
            self.assertEqual(registry.get(bi.REGISTRY + "@" + expected)["digest"], expected)
        self.assertEqual(transport.call_count, 3)
        self.assertEqual(registry.tokens["linnea7171/xirang"], "renewed-fixture")

    def test_second_unauthorized_response_is_not_hidden_or_retried_forever(self):
        registry = bi.Registry()
        registry.tokens["linnea7171/xirang"] = "expired-fixture"
        denied = urllib.error.HTTPError("https://registry-1.docker.io", 401, "denied", {}, None)
        with mock.patch.object(bi.urllib.request, "urlopen", side_effect=[denied, self.response({"token": "renewed-fixture"}), denied]) as transport:
            with self.assertRaises(urllib.error.HTTPError):
                registry.get(bi.REGISTRY + ":test", missing=True)
        self.assertEqual(transport.call_count, 3)

    def test_only_404_is_an_absent_content_addressed_tag(self):
        for code in (403, 429, 500):
            registry = bi.Registry()
            registry.tokens["linnea7171/xirang"] = "fixture"
            with mock.patch.object(bi.urllib.request, "urlopen", side_effect=urllib.error.HTTPError("https://registry-1.docker.io", code, "error", {}, None)):
                with self.assertRaises(urllib.error.HTTPError):
                    registry.get(bi.REGISTRY + ":test", missing=True)


class PublishedIdentityTests(unittest.TestCase):
    def test_published_platform_record_cannot_swap_base_references(self):
        spec = copy.deepcopy(bi.load_spec())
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
