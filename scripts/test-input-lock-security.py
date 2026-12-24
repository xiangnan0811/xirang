#!/usr/bin/env python3
"""Security receipt and development-only lock boundaries."""
import copy
import importlib.util
import os
from pathlib import Path
import shutil
import tempfile
import types
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("build_inputs_security", Path(__file__).with_name("build-inputs.py"))
bi = importlib.util.module_from_spec(spec)
spec.loader.exec_module(bi)


class InputSecurityTests(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.directory = Path(temp.name)
        self.arch = "amd64"
        self.role = "worker-runtime"
        self.manifest = "a" * 64
        self.record = {"profiles": {role: {"manifest_sha256": self.manifest} for role in bi.ROLES}}
        self.env = mock.patch.dict(os.environ, {"GITHUB_RUN_ID": "123", "GITHUB_RUN_ATTEMPT": "2"})
        self.env.start()
        self.addCleanup(self.env.stop)

    def receipt(self, role=None, decision="PASS"):
        findings = []
        if decision == "UPSTREAM_PENDING":
            findings = [{"VulnerabilityID": "CVE-2026-1", "Severity": "HIGH", "PkgName": "libc",
                         "InstalledVersion": "1-r0", "FixedVersion": "2-r0", "status": "UPSTREAM_PENDING",
                         "available": "1-r0", "index_sha256": "d" * 64}]
        return {"arch": self.arch, "role": role or self.role, "manifest_sha256": self.manifest,
                "image_id": "sha256:" + "b" * 64, "report_sha256": "c" * 64,
                "decision": decision, "findings": findings, "run_id": "123", "attempt": "2"}

    def write_receipt(self, role, receipt, *, candidate=False):
        path = self.directory / "security"
        if candidate:
            path /= self.arch
        path /= f"{role}.json"
        bi.write_json(path, receipt)
        return path

    def restrictions(self, path):
        return {"profiles": {self.role: {"platforms": {"linux/amd64": {"manifest_sha256": self.manifest}}}},
                "development_only": {"linux/amd64": {self.role: {"manifest_sha256": self.manifest,
                                                                    "evidence_sha256": bi.sha(path.read_bytes())}}}}

    def test_all_native_role_receipts_and_replay_images_are_required(self):
        for role in bi.ROLES:
            self.write_receipt(role, self.receipt(role))
        with mock.patch.object(bi, "run", return_value="sha256:" + "b" * 64) as run:
            result = bi.validate_platform_security(self.directory, self.record, self.arch, check_image=True)
            self.assertEqual(set(result), set(bi.ROLES))
            self.assertEqual(run.call_count, len(bi.ROLES))
        (self.directory / "security" / f"{bi.ROLES[-1]}.json").unlink()
        with self.assertRaises(bi.InvalidInput):
            bi.validate_platform_security(self.directory, self.record, self.arch)
        self.write_receipt(bi.ROLES[-1], self.receipt(bi.ROLES[-1]))
        with mock.patch.object(bi, "run", return_value="sha256:" + "e" * 64), self.assertRaises(bi.InvalidInput):
            bi.validate_platform_security(self.directory, self.record, self.arch, check_image=True)

    def test_receipt_rejects_stale_or_mismatched_evidence(self):
        receipt = self.receipt()
        for field, value in (("run_id", "124"), ("attempt", "1"), ("arch", "arm64"),
                             ("role", "core-runtime"), ("manifest_sha256", "f" * 64),
                             ("report_sha256", "G" * 64), ("image_id", "sha256:" + "0" * 64),
                             ("decision", "BLOCKED"), ("findings", [{}])):
            with self.subTest(field=field):
                bad = {**receipt, field: value}
                path = self.write_receipt(self.role, bad)
                with self.assertRaises(bi.InvalidInput):
                    bi.validate_security_receipt(path, self.role, self.arch, self.manifest, current_run=True)

    def test_pending_requires_complete_high_severity_supply_findings(self):
        receipt = self.receipt(decision="UPSTREAM_PENDING")
        path = self.write_receipt(self.role, receipt)
        bi.validate_security_receipt(path, self.role, self.arch, self.manifest, current_run=True)
        for key, value in (("Severity", "CRITICAL"), ("status", "UNKNOWN"),
                           ("index_sha256", "bad"), ("available", ""), ("FixedVersion", "")):
            with self.subTest(key=key):
                bad = copy.deepcopy(receipt)
                bad["findings"][0][key] = value
                self.write_receipt(self.role, bad)
                with self.assertRaises(bi.InvalidInput):
                    bi.validate_security_receipt(path, self.role, self.arch, self.manifest)
        self.write_receipt(self.role, {**receipt, "findings": []})
        with self.assertRaises(bi.InvalidInput):
            bi.validate_security_receipt(path, self.role, self.arch, self.manifest)

    def test_lock_restrictions_bind_exact_pending_receipt_bytes(self):
        path = self.write_receipt(self.role, self.receipt(decision="UPSTREAM_PENDING"), candidate=True)
        lock = self.restrictions(path)
        bi.validate_development_only(lock)
        bi.validate_development_evidence(lock, self.directory)
        path.write_bytes(path.read_bytes() + b" ")
        with self.assertRaises(bi.InvalidInput):
            bi.validate_development_evidence(lock, self.directory)
        path.unlink()
        with self.assertRaises(bi.InvalidInput):
            bi.validate_development_evidence(lock, self.directory)

    def test_lock_rejects_empty_unknown_and_unbound_restrictions(self):
        path = self.write_receipt(self.role, self.receipt(decision="UPSTREAM_PENDING"), candidate=True)
        lock = self.restrictions(path)
        clean = copy.deepcopy(lock)
        del clean["development_only"]
        bi.validate_development_only(clean)
        invalid = [{}, {"linux/amd64": {}}, {"linux/other": {}},
                   {"linux/amd64": {"unknown": {}}},
                   {"linux/amd64": {self.role: {"manifest_sha256": "f" * 64, "evidence_sha256": "d" * 64}}},
                   {"linux/amd64": {self.role: {"manifest_sha256": self.manifest, "evidence_sha256": "bad"}}}]
        for restriction in invalid:
            with self.subTest(restriction=restriction), self.assertRaises(bi.InvalidInput):
                bi.validate_development_only({**lock, "development_only": restriction})

    def test_pending_publication_requires_unchanged_selective_baseline(self):
        role = bi.ROLES[0]
        manifest = {"roots": [], "base_source_digest": "source", "identity": "current"}
        record = {"arch": self.arch, "profiles": {name: {} for name in bi.ROLES},
                  "bases": {name: {"digest": "source"} for name in bi.BASES.values()}}
        profile_spec = {"profiles": {name: {} for name in bi.ROLES}}
        receipts = {name: {"decision": "UPSTREAM_PENDING" if name == role else "PASS"} for name in bi.ROLES}
        bi.write_json(self.directory / "platform.json", record)
        bi.write_json(self.directory / "manifests" / bi.manifest_name(role, self.arch), manifest)
        plan = {"lock": {}, "updates": {}, "roles": {role: {self.arch: {"manifest": {**manifest, "identity": "changed"}}}}}
        args = types.SimpleNamespace(output=self.directory, baseline=None, updates=None)
        for baseline in (None, plan):
            with self.subTest(baseline=baseline), \
                 mock.patch.object(bi, "load_spec", return_value=profile_spec), \
                 mock.patch.object(bi, "require_platform"), \
                 mock.patch.object(bi, "refresh_plan", return_value=baseline), \
                 mock.patch.object(bi, "selective_identity", return_value=None), \
                 mock.patch.object(bi, "validate_platform_security", return_value=receipts), \
                 mock.patch.object(bi, "verify_snapshot", return_value=manifest), \
                 mock.patch.object(bi, "validate_manifest", side_effect=lambda value, *_: value), \
                 mock.patch.object(bi, "effective_roots", return_value=[]), \
                 mock.patch.object(bi, "verify_selective_manifest"), \
                 mock.patch.object(bi, "extract_retained", side_effect=AssertionError("unexpected carrier use")), \
                 self.assertRaises(bi.InvalidInput):
                bi.publish_platform(args)

    def test_pending_publication_reuses_verified_baseline_carrier(self):
        pending = bi.ROLES[0]
        manifest = {"roots": [], "base_source_digest": "sha256:" + "f" * 64}
        old_ref = bi.REGISTRY + "@sha256:" + "e" * 64
        plan = {"lock": {"profiles": {role: {"platforms": {"linux/amd64": {"ref": old_ref}}}
                                       for role in bi.ROLES}}, "updates": {},
                "roles": {role: {self.arch: {"manifest": manifest}} for role in bi.ROLES}}
        record = {"arch": self.arch, "selective": bi.selective_identity(plan),
                  "bases": {name: {"digest": "sha256:" + "f" * 64} for name in set(bi.BASES.values())},
                  "profiles": {role: {"manifest_sha256": self.manifest, "payload_sha256": "a" * 64}
                               for role in bi.ROLES}}
        profile_spec = {"profiles": {role: {} for role in bi.ROLES}}
        bi.write_json(self.directory / "platform.json", record)
        for role in bi.ROLES:
            bi.write_json(self.directory / "manifests" / bi.manifest_name(role, self.arch), manifest)
            self.write_receipt(role, self.receipt(role, "UPSTREAM_PENDING" if role == pending else "PASS"))
            snapshot = self.directory / "snapshots" / role
            (snapshot / "apks").mkdir(parents=True)
            (snapshot / "evidence").mkdir()
            if role == "clamav-builder":
                (snapshot / "source").mkdir()
        config = self.directory / "docker-config"
        config.mkdir()
        (config / "config.json").write_text("{}")
        image_id = "sha256:" + "b" * 64
        def remote(ref, **kwargs):
            if ":base-" in ref:
                return {"digest": "sha256:" + "f" * 64}
            return {"digest": "sha256:" + "c" * 64, "value": {"config": {"digest": image_id}}}
        def docker(command, *, capture=False, cwd=None):
            if command[:3] == ["docker", "image", "inspect"]:
                return image_id
            return None
        args = types.SimpleNamespace(output=self.directory, baseline=self.directory, updates=None)
        with mock.patch.dict(os.environ, {"DOCKER_CONFIG": str(config)}), \
             mock.patch.object(bi, "load_spec", return_value=profile_spec), \
             mock.patch.object(bi, "require_platform"), mock.patch.object(bi, "refresh_plan", return_value=plan), \
             mock.patch.object(bi, "verify_snapshot", return_value=manifest), \
             mock.patch.object(bi, "validate_manifest", side_effect=lambda value, *_: value), \
             mock.patch.object(bi, "effective_roots", return_value=[]), \
             mock.patch.object(bi, "verify_selective_manifest"), \
             mock.patch.object(bi, "extract_retained", return_value=manifest) as extract, \
             mock.patch.object(bi, "verify_carrier") as verify, \
             mock.patch.object(bi, "Registry") as registry, mock.patch.object(bi, "run", side_effect=docker) as run:
            registry.return_value.get.side_effect = remote
            bi.publish_platform(args)
        self.assertEqual(extract.call_count, 1)
        self.assertEqual(extract.call_args.args[2:4], (pending, self.arch))
        published = bi.read_json(self.directory / "platform.json")
        self.assertEqual(published["profiles"][pending]["ref"], old_ref)
        self.assertTrue(any(call.args[1] == old_ref and call.args[2] == pending for call in verify.call_args_list))
        builds = [call.args[0] for call in run.call_args_list if call.args[0][:3] == ["docker", "buildx", "build"]]
        self.assertEqual(len(builds), 2 * (len(bi.ROLES) - 1))
        self.assertTrue(all(f"inputs-{pending}-" not in " ".join(str(x) for x in command) for command in builds))

    def test_mixed_platform_assembly_adoption_and_strict_recapture(self):
        # Build the baseline spec from the adopted lock, not the checkout spec:
        # the maintenance workflow may already contain a different candidate spec.
        adopted = bi.read_json(bi.LOCK)
        baseline_spec = {"schema_version": adopted["schema_version"], "registry": adopted["registry"],
                         "bases": {name: base["source"] for name, base in adopted["bases"].items()},
                         "profiles": {role: {key: copy.deepcopy(value) for key, value in profile.items()
                                             if key not in ("ref", "platforms")}
                                      for role, profile in adopted["profiles"].items()}}
        bi.validate_spec(baseline_spec)
        baseline = self.directory / "baseline"
        baseline.mkdir()
        bi.write_json(baseline / "lock.json", adopted)
        bi.write_json(baseline / "spec.json", baseline_spec)
        shutil.copytree(bi.LOCK.parent / "manifests", baseline / "manifests")
        if "development_only" in adopted:
            shutil.copytree(bi.LOCK.parent / "security", baseline / "security")
        bi.validate_lock(adopted, baseline / "manifests", baseline_spec)
        bi.validate_development_evidence(adopted, baseline)

        candidate_spec = copy.deepcopy(baseline_spec)
        candidate_spec["schema_version"] = 2
        role = "worker-runtime"
        original = {arch: bi.read_json(baseline / "manifests" / bi.manifest_name(role, arch))
                    for arch in bi.ARCHES}
        common_apks = set.intersection(*({item["name"] for item in manifest["apks"]}
                                        for manifest in original.values()))
        root = next(pin.split("=", 1)[0] for pin in candidate_spec["profiles"][role]["roots"]
                    if pin.split("=", 1)[0] in common_apks)
        profile = candidate_spec["profiles"][role]
        old_version = dict(pin.split("=", 1) for pin in profile["roots"])[root]
        versions = {"amd64": old_version + ".101", "arm64": old_version + ".102"}
        profile["roots"] = sorted(root + "=" + versions["amd64"] if pin.split("=", 1)[0] == root else pin
                                  for pin in profile["roots"])
        overrides = profile.setdefault("platform_overrides", {})
        for platform in list(overrides):
            overrides[platform].pop(root, None)
            if not overrides[platform]:
                del overrides[platform]
        overrides.setdefault("linux/arm64", {})[root] = versions["arm64"]
        bi.validate_spec(candidate_spec)
        candidate_spec_path = self.directory / "candidate-spec.json"
        bi.write_json(candidate_spec_path, candidate_spec)
        plan = bi.refresh_plan(candidate_spec, baseline, None)
        inputs = self.directory / "published"
        pending = {"amd64": "clamav-builder", "arm64": "core-runtime"}
        for arch in bi.ARCHES:
            record = {"schema_version": 1, "arch": arch, "spec_sha256": bi.sha(bi.canonical(candidate_spec)),
                      "selective": bi.selective_identity(plan), "bases": {}, "profiles": {}}
            for name, base in adopted["bases"].items():
                child = base["platforms"][f"linux/{arch}"]["digest"]
                source_name, _ = bi.pinned_ref(base["source"])
                record["bases"][name] = {"source": base["source"], "source_index": base["source_index"],
                                         "digest": child, "source_platform_ref": source_name.split(":")[0] + "@" + child,
                                         "ref": bi.REGISTRY + "@" + child}
            identities = {}
            for name in bi.ROLES:
                manifest = bi.read_json(baseline / "manifests" / bi.manifest_name(name, arch))
                if name == role:
                    manifest["roots"] = bi.effective_roots(profile, arch)
                    next(item for item in manifest["installed"] if item["name"] == root)["version"] = versions[arch]
                    apk = next(item for item in manifest["apks"] if item["name"] == root)
                    apk.update(version=versions[arch], file=root + "-" + versions[arch] + ".apk",
                               sha256=bi.sha((root + versions[arch]).encode()))
                    manifest["apks"].sort(key=lambda item: item["file"])
                bi.validate_manifest(manifest, name, arch)
                bi.verify_selective_manifest(manifest, plan["roles"][name][arch])
                bi.write_json(inputs / arch / "manifests" / bi.manifest_name(name, arch), manifest)
                entry = adopted["profiles"][name]["platforms"][f"linux/{arch}"]
                identity = bi.sha(bi.canonical(manifest))
                ref = entry["ref"] if name == pending[arch] else bi.REGISTRY + "@sha256:" + bi.sha((name + arch + identity).encode())
                record["profiles"][name] = {"base": bi.BASES[name], "roots": manifest["roots"],
                                            "manifest_sha256": identity, "payload_sha256": bi.sha((name + arch).encode()),
                                            "compressed_apk_bytes": sum(item["size"] for item in manifest["apks"]),
                                            "package_count": len(manifest["apks"]), "replayed": True, "ref": ref}
                receipt = self.receipt(name, "UPSTREAM_PENDING" if name == pending[arch] else "PASS")
                receipt.update(arch=arch, manifest_sha256=identity)
                path = inputs / arch / "security" / f"{name}.json"
                bi.write_json(path, receipt)
                identities[name] = bi.sha(path.read_bytes())
            record["security_sha256"] = identities
            bi.write_json(inputs / arch / "platform.json", record)

        root_dir = self.directory / "checkout"
        lock_path = root_dir / "deploy/build-inputs/lock.json"
        bi.write_json(lock_path, adopted)
        projection = root_dir / "backend/production_apk_inputs.json"
        projection.parent.mkdir(parents=True)
        for image in ("allinone", "worker"):
            target = root_dir / "deploy" / image / "Dockerfile"
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes((bi.ROOT / "deploy" / image / "Dockerfile").read_bytes())
        unrelated = lock_path.parent / "security" / "unrelated.json"
        unrelated.parent.mkdir(parents=True)
        unrelated.write_text("keep")
        actual_load_spec = bi.load_spec
        def load_spec(path=bi.SPEC):
            return candidate_spec if path in (bi.SPEC, candidate_spec_path) else actual_load_spec(path)
        def index(_transport, category, name, children):
            return bi.REGISTRY + "@sha256:" + bi.sha(bi.canonical([category, name, children]))
        for helper in (Path("scripts/install-bundled-worker-inputs.sh"), Path("scripts/normalize-runtime.sh")):
            (root_dir / helper.parent).mkdir(parents=True, exist_ok=True)
            shutil.copyfile(bi.ROOT / helper, root_dir / helper)
        candidate = self.directory / "candidate"
        args = types.SimpleNamespace(input_dir=inputs, output=candidate, baseline=baseline, updates=None)
        with mock.patch.object(bi, "ROOT", root_dir), mock.patch.object(bi, "LOCK", lock_path), \
             mock.patch.object(bi, "WORKER_PROJECTION", projection), mock.patch.object(bi, "load_spec", side_effect=load_spec), \
             mock.patch.object(bi, "create_index", side_effect=index), mock.patch.object(bi, "verify_carrier"):
            bi.assemble(args)
            assembled = bi.read_json(candidate / "lock.json")
            self.assertEqual(assembled["schema_version"], 2)
            self.assertEqual({arch: set(assembled["development_only"][f"linux/{arch}"]) for arch in bi.ARCHES},
                             {arch: {pending[arch]} for arch in bi.ARCHES})
            release_args = types.SimpleNamespace(lock=lock_path, spec=candidate_spec_path, candidate=False, for_release=True)
            verify_args = types.SimpleNamespace(lock=candidate / "lock.json", spec=candidate_spec_path, candidate=True)
            bi.verify(verify_args)
            receipt_path = candidate / "security" / "amd64" / (pending["amd64"] + ".json")
            receipt_bytes = receipt_path.read_bytes()
            receipt_path.write_bytes(receipt_bytes + b" ")
            with self.assertRaises(bi.InvalidInput):
                bi.verify(verify_args)
            with self.assertRaises(bi.InvalidInput):
                bi.adopt(types.SimpleNamespace(candidate=candidate))
            receipt_path.write_bytes(receipt_bytes)
            bi.adopt(types.SimpleNamespace(candidate=candidate))
            with self.assertRaisesRegex(bi.InvalidInput, "development-only input lock"):
                bi.verify(release_args)
            for arch in bi.ARCHES:
                source = candidate / "security" / arch / (pending[arch] + ".json")
                target = lock_path.parent / "security" / arch / source.name
                self.assertEqual(target.read_bytes(), source.read_bytes())
            self.assertEqual(unrelated.read_text(), "keep")
            bi.verify(types.SimpleNamespace(lock=lock_path, spec=candidate_spec_path, candidate=False))
            adopted_receipt = lock_path.parent / "security" / "amd64" / receipt_path.name
            adopted_receipt.write_bytes(receipt_bytes + b" ")
            with self.assertRaises(bi.InvalidInput):
                bi.verify(types.SimpleNamespace(lock=lock_path, spec=candidate_spec_path, candidate=True))
            adopted_receipt.write_bytes(receipt_bytes)

            # A fresh full capture with ten passing reports drops the restriction.
            strict_inputs = self.directory / "strict-inputs"
            shutil.copytree(inputs, strict_inputs)
            for arch in bi.ARCHES:
                path = strict_inputs / arch / "platform.json"
                record = bi.read_json(path)
                record.pop("selective")
                for name in bi.ROLES:
                    receipt = self.receipt(name)
                    receipt.update(arch=arch, manifest_sha256=record["profiles"][name]["manifest_sha256"])
                    evidence = strict_inputs / arch / "security" / f"{name}.json"
                    bi.write_json(evidence, receipt)
                    record["security_sha256"][name] = bi.sha(evidence.read_bytes())
                bi.write_json(path, record)
            strict_candidate = self.directory / "strict-candidate"
            bi.assemble(types.SimpleNamespace(input_dir=strict_inputs, output=strict_candidate, baseline=None, updates=None))
            self.assertNotIn("development_only", bi.read_json(strict_candidate / "lock.json"))
            bi.adopt(types.SimpleNamespace(candidate=strict_candidate))
            self.assertNotIn("development_only", bi.read_json(lock_path))
            self.assertEqual(unrelated.read_text(), "keep")
            bi.verify(types.SimpleNamespace(lock=lock_path, spec=candidate_spec_path, candidate=False))
            bi.verify(release_args)

    def test_audit_verifies_receipts_before_replay_without_blocking_pending(self):
        path = self.write_receipt(self.role, self.receipt(decision="UPSTREAM_PENDING"), candidate=True)
        lock = self.restrictions(path)
        lock["bases"] = {}
        lock["profiles"][self.role]["base"] = "alpine"
        lock["bases"]["alpine"] = {"platforms": {"linux/amd64": {"digest": "sha256:" + "e" * 64}}}
        args = types.SimpleNamespace(lock=self.directory / "lock.json", spec=None, arch=self.arch,
                                     output=self.directory / "audit")
        bi.write_json(args.lock, lock)
        with mock.patch.object(bi, "load_spec"), mock.patch.object(bi, "validate_lock", return_value=lock), \
             mock.patch.object(bi, "run", return_value=self.arch), mock.patch.object(bi, "pull_retained_base"), \
             mock.patch.object(bi, "extract_retained"), mock.patch.object(bi, "replay") as replay:
            bi.audit(args)
            replay.assert_called_once()


if __name__ == "__main__":
    unittest.main()
