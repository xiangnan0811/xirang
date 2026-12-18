#!/usr/bin/env python3
"""Exercise Git event binding and authenticated image package inheritance."""
import importlib.util
import json
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("image_baseline", HERE / "image_baseline.py")
baseline = importlib.util.module_from_spec(spec)
spec.loader.exec_module(baseline)


class BaselineTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.patch = mock.patch.object(baseline, "ROOT", self.root)
        self.patch.start()
        self.addCleanup(self.patch.stop)
        shutil.copytree(HERE.parent / "deploy/build-inputs", self.root / "deploy/build-inputs")
        (self.root / "scripts").mkdir()
        shutil.copyfile(HERE / "install-apk-inputs.sh", self.root / "scripts/install-apk-inputs.sh")
        (self.root / ".release-please-manifest.json").write_text('{".": "1.0.0"}\n')
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "test@example.invalid")
        self.git("config", "user.name", "test")
        self.git("add", ".")
        self.git("commit", "-qm", "baseline")
        self.base = self.git("rev-parse", "HEAD")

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
                    self.assertEqual(context["alpine"], "3.23")
                    lock = json.loads((self.root / "deploy/build-inputs/lock.json").read_text())
                    expected = lock["bases"]["alpine"]["platforms"]["linux/" + arch]["digest"]
                    self.assertEqual(context["trusted_image"], "docker.io/linnea7171/xirang@" + expected)
                    self.assertIn("musl", context["inherited"])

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


if __name__ == "__main__":
    unittest.main()
