#!/usr/bin/env python3
"""Exercise Git event binding and authenticated image package inheritance."""
import importlib.util
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("image_baseline", HERE / "image_baseline.py")
baseline = importlib.util.module_from_spec(spec)
spec.loader.exec_module(baseline)


def fixture_environment():
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
    env.update(GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
    return env


class BaselineTests(unittest.TestCase):
    def setUp(self):
        # Cover both fixture writes and the Git reads made by image_baseline.
        environment = mock.patch.dict(os.environ, fixture_environment(), clear=True)
        environment.start()
        self.addCleanup(environment.stop)
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.patch = mock.patch.object(baseline, "ROOT", self.root)
        self.patch.start()
        self.addCleanup(self.patch.stop)
        shutil.copytree(HERE.parent / "deploy/build-inputs", self.root / "deploy/build-inputs")
        self.normalize_fixture()
        (self.root / "scripts").mkdir()
        shutil.copyfile(HERE / "install-apk-inputs.sh", self.root / "scripts/install-apk-inputs.sh")
        (self.root / ".release-please-manifest.json").write_text('{".": "1.0.0"}\n')
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "test@example.invalid")
        self.git("config", "user.name", "test")
        self.git("add", ".")
        self.git("commit", "-qm", "baseline")
        self.base = self.git("rev-parse", "HEAD")

    def normalize_fixture(self):
        """Build a strict v1 fixture even after a v2 or restricted adoption."""
        directory = self.root / "deploy/build-inputs"
        spec_path = directory / "spec.json"
        lock_path = directory / "lock.json"
        lock = json.loads(lock_path.read_text())
        lock.pop("development_only", None)
        lock["schema_version"] = 1
        # Only the 3.23 policy grants inherited-pending eligibility. Keep the
        # synthetic reference independent of future production base upgrades.
        alpine = lock["bases"]["alpine"]
        alpine["source"] = "alpine:3.23@sha256:" + baseline._inputs.sha(alpine["source_index"].encode())
        for role, profile in lock["profiles"].items():
            profile.pop("platform_overrides", None)
            roots = profile["roots"]
            root_versions = dict(pin.split("=", 1) for pin in roots)
            for arch in ("amd64", "arm64"):
                path = directory / f"manifests/{role}-{arch}.json"
                manifest = json.loads(path.read_text())
                manifest["roots"] = roots
                apks = {row["name"]: row for row in manifest["apks"]}
                for row in manifest["installed"]:
                    version = root_versions.get(row["name"])
                    if version is None or row["version"] == version:
                        continue
                    row["version"] = version
                    apk = apks.get(row["name"])
                    if apk is None:
                        apk = {"name": row["name"], "arch": row["arch"], "size": 1}
                        manifest["apks"].append(apk)
                    apk.update(version=version, file=f'{row["name"]}-{version}.apk', sha256="e" * 64)
                manifest["apks"].sort(key=lambda row: row["file"])
                path.write_text(json.dumps(manifest))
                entry = profile["platforms"]["linux/" + arch]
                entry["manifest_sha256"] = baseline._inputs.sha(baseline._inputs.canonical(manifest))
                entry["package_count"] = len(manifest["apks"])
                entry["compressed_apk_bytes"] = sum(row["size"] for row in manifest["apks"])
        spec = {"schema_version": 1, "registry": lock["registry"],
                "bases": {name: base["source"] for name, base in lock["bases"].items()},
                "profiles": {role: {key: value for key, value in profile.items() if key not in ("ref", "platforms")}
                             for role, profile in lock["profiles"].items()}}
        lock["spec_sha256"] = baseline._inputs.sha(baseline._inputs.canonical(spec))
        spec_path.write_text(json.dumps(spec))
        lock_path.write_text(json.dumps(lock))

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.root, check=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True).stdout.strip()

    def commit(self):
        self.git("add", ".")
        self.git("commit", "-qm", "candidate")
        return self.git("rev-parse", "HEAD")

    def candidate(self):
        (self.root / "candidate.txt").write_text("candidate\n")
        return self.commit()

    def push(self, head):
        return {"before": self.base, "after": head, "ref": "refs/heads/main"}

    def change_manifest(self, role, arch, mutate):
        path = self.root / f"deploy/build-inputs/manifests/{role}-{arch}.json"
        manifest = json.loads(path.read_text())
        mutate(manifest)
        path.write_text(json.dumps(manifest))
        lock_path = self.root / "deploy/build-inputs/lock.json"
        lock = json.loads(lock_path.read_text())
        entry = lock["profiles"][role]["platforms"]["linux/" + arch]
        entry["manifest_sha256"] = baseline._inputs.sha(baseline._inputs.canonical(manifest))
        entry["package_count"] = len(manifest["apks"])
        entry["compressed_apk_bytes"] = sum(p["size"] for p in manifest["apks"])
        lock_path.write_text(json.dumps(lock))
        return manifest

    def test_push_inherits_both_native_platforms_and_images(self):
        head = self.candidate()
        for arch in ("amd64", "arm64"):
            for image in ("core", "worker"):
                with self.subTest(arch=arch, image=image):
                    context = baseline.baseline_context("push", self.push(head), head, arch, image)
                    self.assertEqual(context["base_sha"], self.base)
                    self.assertFalse(context["strict"])
                    self.assertFalse(context["development_only"])
                    self.assertEqual(context["alpine"], "3.23")
                    lock = json.loads((self.root / "deploy/build-inputs/lock.json").read_text())
                    expected = lock["bases"]["alpine"]["platforms"]["linux/" + arch]["digest"]
                    self.assertEqual(context["trusted_image"], "docker.io/linnea7171/xirang@" + expected)
                    self.assertIn("musl", context["inherited"])

    def test_v2_override_preserves_unchanged_native_inheritance(self):
        spec_path = self.root / "deploy/build-inputs/spec.json"
        lock_path = self.root / "deploy/build-inputs/lock.json"
        spec = json.loads(spec_path.read_text())
        lock = json.loads(lock_path.read_text())
        manifest_path = self.root / "deploy/build-inputs/manifests/worker-runtime-amd64.json"
        manifest = json.loads(manifest_path.read_text())
        apk_names = {apk["name"] for apk in manifest["apks"]}
        root = next(pin for pin in manifest["roots"] if pin.split("=")[0] in apk_names)
        name, _ = root.split("=")
        version = "999.0-r0"
        overrides = {"linux/amd64": {name: version}}
        spec["schema_version"] = lock["schema_version"] = 2
        spec["profiles"]["worker-runtime"]["platform_overrides"] = overrides
        lock["profiles"]["worker-runtime"]["platform_overrides"] = overrides
        lock["spec_sha256"] = baseline._inputs.sha(baseline._inputs.canonical(spec))
        manifest["roots"] = baseline._inputs.effective_roots(spec["profiles"]["worker-runtime"], "amd64")
        next(row for row in manifest["installed"] if row["name"] == name)["version"] = version
        apk = next(row for row in manifest["apks"] if row["name"] == name)
        apk.update(version=version, file=f"{name}-{version}.apk", sha256="e" * 64)
        manifest["apks"].sort(key=lambda row: row["file"])
        lock["profiles"]["worker-runtime"]["platforms"]["linux/amd64"]["manifest_sha256"] = baseline._inputs.sha(baseline._inputs.canonical(manifest))
        spec_path.write_text(json.dumps(spec))
        lock_path.write_text(json.dumps(lock))
        manifest_path.write_text(json.dumps(manifest))
        head = self.commit()
        event = self.push(head)
        arm = baseline.baseline_context("push", event, head, "arm64", "worker")
        amd = baseline.baseline_context("push", event, head, "amd64", "worker")
        self.assertIn(name, arm["inherited"])
        self.assertNotIn(name, amd["inherited"])
        self.assertIn("musl", arm["inherited"])

    def test_lock_schema_and_overrides_must_match_specification(self):
        lock_path = self.root / "deploy/build-inputs/lock.json"
        original = json.loads(lock_path.read_text())
        for change in ("schema", "override", "base", "unknown"):
            with self.subTest(change=change):
                lock = json.loads(json.dumps(original))
                if change == "schema":
                    lock["schema_version"] = 3
                elif change == "override":
                    root = lock["profiles"]["worker-runtime"]["roots"][0].split("=")[0]
                    lock["profiles"]["worker-runtime"]["platform_overrides"] = {"linux/amd64": {root: "999-r0"}}
                elif change == "base":
                    lock["bases"]["node"]["platforms"]["linux/arm64"]["digest"] = "sha256:" + "f" * 64
                else:
                    lock["unexpected"] = True
                lock_path.write_text(json.dumps(lock))
                head = self.commit()
                with self.assertRaises(ValueError):
                    baseline.baseline_context("push", self.push(head), head, "amd64", "worker")

    def test_development_only_comes_from_candidate_and_is_validated(self):
        lock_path = self.root / "deploy/build-inputs/lock.json"
        lock = json.loads(lock_path.read_text())
        digest = lock["profiles"]["worker-runtime"]["platforms"]["linux/arm64"]["manifest_sha256"]
        lock["development_only"] = {"linux/arm64": {"worker-runtime": {"manifest_sha256": digest, "evidence_sha256": "a" * 64}}}
        lock_path.write_text(json.dumps(lock))
        head = self.commit()
        self.assertTrue(baseline.clean_context("push", self.push(head), head)["development_only"])
        for arch in ("amd64", "arm64"):
            self.assertTrue(baseline.baseline_context("push", self.push(head), head, arch, "worker")["development_only"])
        self.base = head
        del lock["development_only"]
        lock_path.write_text(json.dumps(lock))
        head = self.commit()
        self.assertFalse(baseline.baseline_context("push", self.push(head), head, "arm64", "worker")["development_only"])
        self.assertFalse(baseline.clean_context("push", self.push(head), head)["development_only"])
        lock["development_only"] = {"linux/arm64": {"worker-runtime": {"manifest_sha256": "f" * 64, "evidence_sha256": "a" * 64}}}
        lock_path.write_text(json.dumps(lock))
        head = self.commit()
        with self.assertRaises(ValueError):
            baseline.baseline_context("push", self.push(head), head, "arm64", "worker")
        with self.assertRaises(ValueError):
            baseline.clean_context("push", self.push(head), head)

    def test_clean_context_accepts_runtime_base_transitions(self):
        directory = self.root / "deploy/build-inputs"
        spec_path = directory / "spec.json"
        lock_path = directory / "lock.json"
        original_spec = spec_path.read_text()
        original_lock = lock_path.read_text()
        spec = json.loads(original_spec)
        lock = json.loads(original_lock)
        index = {"manifests": [
            {"digest": "sha256:" + digit * 64, "platform": {"os": "linux", "architecture": arch}}
            for arch, digit in (("amd64", "a"), ("arm64", "b"))
        ]}
        source_index = json.dumps(index, separators=(",", ":"))
        source = "alpine:3.24@sha256:" + baseline._inputs.sha(source_index.encode())
        spec["bases"]["alpine"] = source
        lock["bases"]["alpine"].update(source=source, source_index=source_index,
                                      platforms={"linux/amd64": {"digest": "sha256:" + "a" * 64},
                                                 "linux/arm64": {"digest": "sha256:" + "b" * 64}})
        lock["spec_sha256"] = baseline._inputs.sha(baseline._inputs.canonical(spec))
        spec_path.write_text(json.dumps(spec))
        lock_path.write_text(json.dumps(lock))
        upgraded = self.commit()
        self.assertEqual(baseline.clean_context("push", self.push(upgraded), upgraded),
                         {"base_sha": self.base, "strict": False, "development_only": False})
        with self.assertRaises(ValueError):
            baseline.baseline_context("push", self.push(upgraded), upgraded, "amd64", "worker")
        self.base = upgraded
        spec_path.write_text(original_spec)
        lock_path.write_text(original_lock)
        restored = self.commit()
        self.assertEqual(baseline.clean_context("push", self.push(restored), restored)["base_sha"], upgraded)
        with self.assertRaises(ValueError):
            baseline.clean_context("push", {**self.push(restored), "after": upgraded}, restored)

    def test_clean_context_does_not_read_previous_input_lock(self):
        lock_path = self.root / "deploy/build-inputs/lock.json"
        original = lock_path.read_text()
        lock_path.write_text("{}")
        self.base = self.commit()
        lock_path.write_text(original)
        head = self.commit()
        self.assertEqual(baseline.clean_context("push", self.push(head), head)["base_sha"], self.base)
        with self.assertRaises(ValueError):
            baseline.baseline_context("push", self.push(head), head, "amd64", "worker")

    def test_package_with_changed_bytes_is_not_inherited(self):
        manifest = self.change_manifest("worker-runtime", "amd64", lambda m: m["apks"][0].update(sha256="e" * 64))
        name = manifest["apks"][0]["name"]
        head = self.commit()
        context = baseline.baseline_context("push", self.push(head), head, "amd64", "worker")
        self.assertNotIn(name, context["inherited"])
        self.assertIn("musl", context["inherited"])

    def test_invalid_manifest_digest_is_rejected(self):
        path = self.root / "deploy/build-inputs/manifests/worker-runtime-amd64.json"
        value = json.loads(path.read_text())
        value["apks"][0]["sha256"] = "e" * 64
        path.write_text(json.dumps(value))
        head = self.commit()
        with self.assertRaises(ValueError):
            baseline.baseline_context("push", self.push(head), head, "amd64", "worker")

    def test_wrong_manifest_platform_is_rejected(self):
        self.change_manifest("worker-runtime", "amd64", lambda m: m.update(platform="linux/arm64"))
        head = self.commit()
        with self.assertRaises(ValueError):
            baseline.baseline_context("push", self.push(head), head, "amd64", "worker")

    def test_pull_request_requires_exact_merge_parents_and_release_branch_is_strict(self):
        self.git("checkout", "-qb", "feature")
        head = self.candidate()
        self.git("checkout", "-q", "main")
        self.git("merge", "--no-ff", "-qm", "merge", head)
        merge = self.git("rev-parse", "HEAD")
        event = {"pull_request": {"base": {"sha": self.base, "ref": "main"},
                                  "head": {"sha": head, "ref": "release-please--branches--main"}}}
        context = baseline.baseline_context("pull_request", event, merge, "amd64", "worker")
        self.assertTrue(context["strict"])
        event["pull_request"]["head"]["sha"] = self.base
        with self.assertRaises(ValueError):
            baseline.baseline_context("pull_request", event, merge, "amd64", "worker")

    def test_pull_request_uses_actual_first_parent_when_event_base_is_stale(self):
        self.git("checkout", "-qb", "feature")
        head = self.candidate()
        self.git("checkout", "-q", "main")
        (self.root / ".release-please-manifest.json").write_text('{".": "1.0.1"}\n')
        actual_base = self.commit()
        self.git("merge", "--no-ff", "-qm", "merge", head)
        merge = self.git("rev-parse", "HEAD")
        event = {"pull_request": {"base": {"sha": self.base, "ref": "main"},
                                  "head": {"sha": head, "ref": "feature"}}}
        context = baseline.baseline_context("pull_request", event, merge, "amd64", "worker")
        self.assertEqual(context["base_sha"], actual_base)
        self.assertFalse(context["strict"])
        event["pull_request"]["base"]["sha"] = "0" * 40
        with self.assertRaises(ValueError):
            baseline.baseline_context("pull_request", event, merge, "amd64", "worker")

    def test_release_manifest_change_forces_strict(self):
        (self.root / ".release-please-manifest.json").write_text('{".": "1.0.1"}\n')
        head = self.commit()
        self.assertTrue(baseline.baseline_context("push", self.push(head), head, "arm64", "core")["strict"])

    def test_bad_event_or_missing_committed_evidence_is_rejected(self):
        head = self.candidate()
        good = self.push(head)
        for changes in ({"before": "0" * 40}, {"after": self.base}, {"ref": "refs/heads/feature"}):
            with self.subTest(changes=changes), self.assertRaises(ValueError):
                baseline.baseline_context("push", {**good, **changes}, head, "amd64", "worker")
        with self.assertRaises(ValueError):
            baseline.baseline_context("push", good, self.base, "amd64", "worker")
        (self.root / "deploy/build-inputs/manifests/worker-runtime-amd64.json").unlink()
        self.git("add", "-u")
        missing = self.commit()
        with self.assertRaises(ValueError):
            baseline.baseline_context("push", self.push(missing), missing, "amd64", "worker")

    def test_core_overlay_inherits_unchanged_equal_version_sources(self):
        head = self.candidate()
        for arch in ("amd64", "arm64"):
            core = json.loads((self.root / f"deploy/build-inputs/manifests/core-runtime-{arch}.json").read_text())
            worker = json.loads((self.root / f"deploy/build-inputs/manifests/worker-runtime-{arch}.json").read_text())
            core_apks = {p["name"]: p for p in core["apks"]}
            shared = next(p["name"] for p in worker["apks"]
                          if p["name"] in core_apks and p["version"] == core_apks[p["name"]]["version"])
            with self.subTest(arch=arch):
                context = baseline.baseline_context("push", self.push(head), head, arch, "core")
                self.assertEqual(context["inherited"][shared], core_apks[shared]["version"])

    def test_core_overlay_requires_unchanged_worker_bytes_for_equal_versions(self):
        core = json.loads((self.root / "deploy/build-inputs/manifests/core-runtime-amd64.json").read_text())
        worker = json.loads((self.root / "deploy/build-inputs/manifests/worker-runtime-amd64.json").read_text())
        core_apks = {p["name"]: p for p in core["apks"]}
        worker_apks = {p["name"]: p for p in worker["apks"]}
        shared = next(name for name in core_apks.keys() & worker_apks.keys()
                      if core_apks[name]["version"] == worker_apks[name]["version"])
        def mutate(manifest):
            apk = next(p for p in manifest["apks"] if p["name"] == shared)
            apk["sha256"] = "e" * 64 if apk["sha256"] != "e" * 64 else "f" * 64
        self.change_manifest("worker-runtime", "amd64", mutate)
        head = self.commit()
        event = self.push(head)
        self.assertNotIn(shared, baseline.baseline_context("push", event, head, "amd64", "worker")["inherited"])
        self.assertNotIn(shared, baseline.baseline_context("push", event, head, "amd64", "core")["inherited"])

    def test_core_overlay_requires_unchanged_worker_architecture(self):
        core = json.loads((self.root / "deploy/build-inputs/manifests/core-runtime-amd64.json").read_text())
        worker = json.loads((self.root / "deploy/build-inputs/manifests/worker-runtime-amd64.json").read_text())
        core_rows = {p["name"]: p for p in core["installed"]}
        shared = next(p["name"] for p in worker["apks"]
                      if p["name"] in core_rows and p["version"] == core_rows[p["name"]]["version"]
                      and p["arch"] == core_rows[p["name"]]["arch"] == "x86_64")
        def mutate(manifest):
            next(p for p in manifest["apks"] if p["name"] == shared)["arch"] = "noarch"
            next(p for p in manifest["installed"] if p["name"] == shared)["arch"] = "noarch"
        self.change_manifest("worker-runtime", "amd64", mutate)
        head = self.commit()
        event = self.push(head)
        self.assertNotIn(shared, baseline.baseline_context("push", event, head, "amd64", "worker")["inherited"])
        self.assertNotIn(shared, baseline.baseline_context("push", event, head, "amd64", "core")["inherited"])

    def test_core_overlay_requires_both_equal_version_sources(self):
        core = json.loads((self.root / "deploy/build-inputs/manifests/core-runtime-amd64.json").read_text())
        worker = json.loads((self.root / "deploy/build-inputs/manifests/worker-runtime-amd64.json").read_text())
        core_apks = {p["name"]: p for p in core["apks"]}
        shared = next(p["name"] for p in worker["apks"]
                      if p["name"] in core_apks and p["version"] == core_apks[p["name"]]["version"])
        def mutate(manifest):
            apk = next(p for p in manifest["apks"] if p["name"] == shared)
            apk["sha256"] = "e" * 64 if apk["sha256"] != "e" * 64 else "f" * 64
        self.change_manifest("core-runtime", "amd64", mutate)
        head = self.commit()
        event = self.push(head)
        self.assertIn(shared, baseline.baseline_context("push", event, head, "amd64", "worker")["inherited"])
        self.assertNotIn(shared, baseline.baseline_context("push", event, head, "amd64", "core")["inherited"])

    def test_changed_version_is_not_inherited(self):
        worker = json.loads((self.root / "deploy/build-inputs/manifests/worker-runtime-amd64.json").read_text())
        roots = {root.split("=")[0] for root in worker["roots"]}
        name = next(p["name"] for p in worker["apks"] if p["name"] not in roots)
        def mutate(manifest):
            apk = next(p for p in manifest["apks"] if p["name"] == name)
            apk["version"] = "999.0-r0"
            apk["file"] = name + "-999.0-r0.apk"
            next(p for p in manifest["installed"] if p["name"] == name)["version"] = "999.0-r0"
            manifest["apks"].sort(key=lambda p: p["file"])
        self.change_manifest("worker-runtime", "amd64", mutate)
        head = self.commit()
        self.assertNotIn(name, baseline.baseline_context("push", self.push(head), head, "amd64", "worker")["inherited"])


class HookIsolationTests(unittest.TestCase):
    def test_parent_and_linked_checkout_are_unchanged(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            main, linked = root / "main", root / "linked"
            env = fixture_environment()

            def git(cwd, *args):
                return subprocess.check_output(["git", *args], cwd=cwd, env=env).strip()

            git(root, "init", "-q", "-b", "main", str(main))
            git(main, "config", "user.name", "Parent")
            git(main, "config", "user.email", "parent@example.invalid")
            git(main, "commit", "-qm", "initial", "--allow-empty")
            git(main, "worktree", "add", "-q", "--detach", str(linked))
            for checkout in (main, linked):
                with self.subTest(checkout=checkout.name):
                    gitdir = Path(os.fsdecode(git(checkout, "rev-parse", "--absolute-git-dir")))
                    (checkout / "pending").write_text("staged")
                    git(checkout, "add", "pending")
                    index = gitdir / "index"
                    config = main / ".git/config"
                    before = config.read_bytes(), index.read_bytes(), git(checkout, "rev-parse", "HEAD")
                    hook = dict(env, GIT_DIR=str(gitdir), GIT_COMMON_DIR=str(main / ".git"),
                                GIT_INDEX_FILE=str(index), GIT_WORK_TREE=str(checkout))
                    subprocess.run([sys.executable, "-B", str(Path(__file__).resolve()),
                                    "BaselineTests.test_push_inherits_both_native_platforms_and_images"],
                                   cwd=checkout, env=hook, check=True, stdout=subprocess.DEVNULL)
                    self.assertEqual(before, (config.read_bytes(), index.read_bytes(), git(checkout, "rev-parse", "HEAD")))


if __name__ == "__main__":
    unittest.main()
