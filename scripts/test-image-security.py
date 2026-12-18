#!/usr/bin/env python3
"""Exercise image-security decisions and emitted CI evidence without network access."""

import copy
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("image_security", HERE / "image-security.py")
policy = importlib.util.module_from_spec(spec)
with mock.patch.object(sys, "path", [str(HERE), *sys.path]):
    spec.loader.exec_module(policy)

IMAGE_ID = "sha256:" + "a" * 64
SHA = "b" * 40
BASE_SHA = "c" * 40
INDEX_SHA = "d" * 64
TRUSTED_IMAGE = "docker.io/linnea7171/xirang@sha256:" + "e" * 64
EVENT = {"before": BASE_SHA, "after": SHA, "ref": "refs/heads/main"}


def vulnerability(name="musl", installed="1.2.5-r20", fixed="1.2.5-r21", **overrides):
    issue = {
        "VulnerabilityID": "CVE-2026-12345",
        "PkgID": f"{name}@{installed}",
        "PkgName": name,
        "InstalledVersion": installed,
        "FixedVersion": fixed,
        "Status": "fixed",
        "Severity": "HIGH",
        "DataSource": {"ID": "alpine", "Name": "Alpine Secdb", "URL": "https://secdb.alpinelinux.org/"},
        "Title": "Example issue",
        "Description": "Example scanner description",
        "PrimaryURL": "https://avd.aquasec.com/nvd/cve-2026-12345",
    }
    issue.update(overrides)
    return issue


def trivy_report(arch="amd64", issues=()):
    """Representative Trivy v0.70.0 container-image JSON with package inventory."""
    return {
        "SchemaVersion": 2,
        "CreatedAt": "2026-12-18T00:00:00Z",
        "ArtifactName": "xirang:ci",
        "ArtifactType": "container_image",
        "Metadata": {
            "OS": {"Family": "alpine", "Name": "3.23.2"},
            "ImageID": IMAGE_ID,
            "DiffIDs": ["sha256:" + "f" * 64],
            "ImageConfig": {"architecture": arch, "os": "linux"},
        },
        "Results": [{
            "Target": "xirang:ci (alpine 3.23.2)",
            "Class": "os-pkgs",
            "Type": "alpine",
            "Packages": [
                {"ID": "alpine-release@3.23.2-r0", "Name": "alpine-release", "Version": "3.23.2-r0"},
                {"ID": "musl@1.2.5-r20", "Name": "musl", "Version": "1.2.5-r20"},
                {"ID": "busybox@1.37.0-r0", "Name": "busybox", "Version": "1.37.0-r0"},
            ],
            "Vulnerabilities": list(issues),
        }],
    }


def context(strict=False, inherited=None):
    return {
        "base_sha": BASE_SHA,
        "development_only": False,
        "strict": strict,
        "alpine": "3.23",
        "trusted_image": TRUSTED_IMAGE,
        "inherited": {"musl": "1.2.5-r20"} if inherited is None else inherited,
    }


def supply(status="UPSTREAM_PENDING", available="1.2.5-r20", digest=INDEX_SHA):
    return {"status": status, "available": available, "index_sha256": digest}


def evidence(arch="amd64"):
    return {"image": "core", "arch": arch, "image_id": IMAGE_ID, "sha": SHA}


class DecisionTests(unittest.TestCase):
    def evaluate(self, report, baseline=None, decisions=None, arch="amd64", event_name="push"):
        result = evidence(arch)
        with mock.patch.object(policy, "clean_context", return_value=baseline or context()), \
             mock.patch.object(policy, "baseline_context", return_value=baseline or context()) as baseline_api, \
             mock.patch.object(policy, "check_supply", return_value=decisions or [supply()]) as supply_api:
            decision = policy.evaluate(report, result, event_name, EVENT)
        return decision, result, baseline_api, supply_api

    def test_strict_clean_image_passes_without_supply(self):
        report = trivy_report()
        report['Metadata']['OS']['Name'] = '3.24.4'
        decision, result, inheritance, supply_api = self.evaluate(report, context(strict=True), event_name="release")
        inheritance.assert_not_called()
        self.assertEqual(decision, "PASS")
        self.assertEqual(result["alpine"], "3.24")
        self.assertEqual(result["findings"], [])
        supply_api.assert_not_called()

    def test_clean_product_cannot_clear_pending_input_restriction(self):
        for strict, expected in [(True, "BLOCKED"), (False, "UPSTREAM_PENDING")]:
            with self.subTest(strict=strict):
                candidate = dict(context(strict=strict), development_only=True)
                result, proof, _, supply_api = self.evaluate(trivy_report(), candidate)
                self.assertEqual(result, expected)
                self.assertTrue(proof["development_only"])
                supply_api.assert_not_called()

    def test_inherited_pending_with_authenticated_index(self):
        decision, result, baseline_api, supply_api = self.evaluate(trivy_report(issues=[vulnerability()]))
        self.assertEqual(decision, "UPSTREAM_PENDING")
        baseline_api.assert_called_once_with("push", EVENT, SHA, "amd64", "core")
        supply_api.assert_called_once_with(TRUSTED_IMAGE, "3.23", "amd64", [("musl", "1.2.5-r20", "1.2.5-r21")])
        self.assertEqual(result["base_sha"], BASE_SHA)
        self.assertFalse(result["release"])
        self.assertEqual(result["findings"][0]["index_sha256"], INDEX_SHA)
        self.assertEqual(result["findings"][0]["status"], "UPSTREAM_PENDING")

    def test_strict_release_blocks_inherited_pending(self):
        decision, result, _, supply_api = self.evaluate(
            trivy_report(issues=[vulnerability()]), context(strict=True), event_name="release")
        self.assertEqual(decision, "BLOCKED")
        self.assertTrue(result["release"])
        self.assertEqual(result["findings"][0]["status"], "UPSTREAM_PENDING")
        supply_api.assert_called_once()

    def test_availability_is_checked_for_the_scanned_architecture(self):
        issue = vulnerability()
        for arch, decision_row, expected in (
            ("amd64", supply("FIX_AVAILABLE", "1.2.5-r21"), "BLOCKED"),
            ("arm64", supply(), "UPSTREAM_PENDING"),
        ):
            with self.subTest(arch=arch):
                decision, result, _, supply_api = self.evaluate(
                    trivy_report(arch, [issue]), decisions=[decision_row], arch=arch)
                self.assertEqual(decision, expected)
                self.assertEqual(result["findings"][0]["status"], decision_row["status"])
                supply_api.assert_called_once_with(
                    TRUSTED_IMAGE, "3.23", arch, [("musl", "1.2.5-r20", "1.2.5-r21")])

    def test_changed_and_pending_findings_block_together(self):
        changed = vulnerability("busybox", "1.37.0-r0", "1.37.0-r1", VulnerabilityID="CVE-2026-23456")
        decision, result, _, supply_api = self.evaluate(trivy_report(issues=[vulnerability(), changed]))
        self.assertEqual(decision, "BLOCKED")
        self.assertEqual([row["status"] for row in result["findings"]],
                         ["UPSTREAM_PENDING", "NEW_OR_CHANGED"])
        supply_api.assert_called_once_with(TRUSTED_IMAGE, "3.23", "amd64", [("musl", "1.2.5-r20", "1.2.5-r21")])

    def test_critical_and_unknown_fixed_evidence_block(self):
        cases = [
            (vulnerability(Severity="CRITICAL"), "CRITICAL"),
            (vulnerability(FixedVersion=""), "UNKNOWN"),
            (vulnerability(Status="affected"), "UNKNOWN"),
            (vulnerability(DataSource={"ID": "nvd"}), "UNKNOWN"),
            (vulnerability(InstalledVersion="1.2.5-r19"), "UNKNOWN"),
        ]
        for issue, status in cases:
            with self.subTest(issue=issue):
                decision, result, _, supply_api = self.evaluate(trivy_report(issues=[issue]))
                self.assertEqual(decision, "BLOCKED")
                self.assertEqual(result["findings"][0]["status"], status)
                supply_api.assert_not_called()

    def test_non_os_vulnerability_blocks(self):
        report = trivy_report()
        report["Results"].append({"Target": "usr/local/bin/server", "Class": "lang-pkgs", "Type": "gobinary",
                                  "Vulnerabilities": [vulnerability()]})
        decision, result, _, supply_api = self.evaluate(report)
        self.assertEqual(decision, "BLOCKED")
        self.assertEqual(result["findings"][0]["status"], "NON_ALPINE")
        supply_api.assert_not_called()

    def test_invalid_or_incomplete_supply_evidence_cannot_be_pending(self):
        for decisions in ([], [supply(digest="")], [supply(digest="a" * 63)],
                          [supply(digest="G" * 64)], [{"status": "UPSTREAM_PENDING", "available": "1.2.5-r20"}]):
            with self.subTest(decisions=decisions):
                with mock.patch.object(policy, "baseline_context", return_value=context()), \
                     mock.patch.object(policy, "check_supply", return_value=decisions):
                    with self.assertRaises((ValueError, KeyError)):
                        policy.evaluate(trivy_report(issues=[vulnerability()]), evidence(), "push", EVENT)

    def test_alpine_series_must_match_baseline(self):
        baseline = context()
        baseline["alpine"] = "3.22"
        with mock.patch.object(policy, "baseline_context", return_value=baseline), \
             mock.patch.object(policy, "check_supply") as supply_api:
            with self.assertRaises(ValueError):
                policy.evaluate(trivy_report(issues=[vulnerability()]), evidence(), "push", EVENT)
        supply_api.assert_not_called()


class CLIEvidenceTests(unittest.TestCase):
    def invoke(self, report, *, baseline=None, decisions=None, baseline_error=None, supply_error=None):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            data = report if isinstance(report, bytes) else json.dumps(report).encode()
            (root / "trivy-image.json").write_bytes(data)
            (root / "event.json").write_text(json.dumps(EVENT))
            env = {
                "RUNNER_TEMP": directory,
                "GITHUB_SHA": SHA,
                "GITHUB_RUN_ID": "1234",
                "GITHUB_RUN_ATTEMPT": "2",
                "GITHUB_EVENT_PATH": str(root / "event.json"),
                "GITHUB_EVENT_NAME": "push",
                "GITHUB_STEP_SUMMARY": str(root / "summary"),
                "GITHUB_OUTPUT": str(root / "output"),
            }
            stdout, stderr = io.StringIO(), io.StringIO()
            with mock.patch.dict(os.environ, env), \
                 mock.patch.object(sys, "argv", ["image-security.py", "core", "amd64", IMAGE_ID]), \
                 mock.patch.object(policy, "clean_context", return_value=baseline or context(), side_effect=baseline_error), \
                 mock.patch.object(policy, "baseline_context", return_value=baseline or context(), side_effect=baseline_error), \
                 mock.patch.object(policy, "check_supply", return_value=decisions if decisions is not None else [supply()],
                                   side_effect=supply_error), \
                 mock.patch("sys.stdout", stdout), mock.patch("sys.stderr", stderr):
                exit_code = policy.main()
            return (exit_code, json.loads((root / "image-security.json").read_text()),
                    (root / "summary").read_text(), (root / "output").read_text(),
                    stdout.getvalue(), stderr.getvalue(), data)

    def test_pending_cli_emits_bound_evidence(self):
        code, result, summary, output, stdout, stderr, data = self.invoke(trivy_report(issues=[vulnerability()]))
        self.assertEqual(code, 0)
        self.assertEqual(result["decision"], "UPSTREAM_PENDING")
        self.assertEqual(result["report_sha256"], hashlib.sha256(data).hexdigest())
        self.assertEqual((result["image"], result["arch"], result["image_id"]), ("core", "amd64", IMAGE_ID))
        self.assertEqual((result["sha"], result["run_id"], result["attempt"]), (SHA, "1234", "2"))
        self.assertEqual(result["base_sha"], BASE_SHA)
        self.assertEqual(result["findings"][0]["index_sha256"], INDEX_SHA)
        self.assertIn("UPSTREAM_PENDING", summary)
        self.assertIn("CVE-2026-12345", summary)
        self.assertEqual(output, "decision=UPSTREAM_PENDING\n")
        self.assertIn("CVE-2026-12345", stdout)
        self.assertEqual(stderr, "")

    def test_clean_and_strict_release_cli_decisions(self):
        code, result, summary, output, _, _, data = self.invoke(trivy_report())
        self.assertEqual(code, 0)
        self.assertEqual(result["decision"], "PASS")
        self.assertEqual(result["report_sha256"], hashlib.sha256(data).hexdigest())
        self.assertEqual(output, "decision=PASS\n")
        self.assertIn("PASS", summary)

        code, result, summary, output, _, _, _ = self.invoke(
            trivy_report(issues=[vulnerability()]), baseline=context(strict=True))
        self.assertEqual(code, 1)
        self.assertTrue(result["release"])
        self.assertEqual(result["decision"], "BLOCKED")
        self.assertEqual(result["findings"][0]["status"], "UPSTREAM_PENDING")
        self.assertEqual(output, "decision=BLOCKED\n")
        self.assertIn("BLOCKED", summary)

    def test_missing_report_identity_or_inventory_fails_closed(self):
        missing_id = trivy_report()
        del missing_id["Metadata"]["ImageID"]
        wrong_id = trivy_report()
        wrong_id["Metadata"]["ImageID"] = "sha256:" + "1" * 64
        wrong_arch = trivy_report("arm64")
        missing_inventory = trivy_report()
        del missing_inventory["Results"][0]["Packages"]
        incomplete_inventory = trivy_report()
        incomplete_inventory["Results"][0]["Packages"] = [{"Name": "musl", "Version": "1.2.5-r20"}]
        ambiguous_inventory = trivy_report()
        ambiguous_inventory["Results"][0]["Packages"].append({"Name": "musl", "Version": "1.2.5-r21"})
        for report in (missing_id, wrong_id, wrong_arch, missing_inventory, incomplete_inventory, ambiguous_inventory):
            with self.subTest(report=report):
                code, result, _, output, _, _, _ = self.invoke(report)
                self.assertEqual(code, 1)
                self.assertEqual(result["decision"], "UNKNOWN")
                self.assertEqual(output, "decision=UNKNOWN\n")

    def test_failed_baseline_or_signed_index_cannot_authorize_pending(self):
        report = trivy_report(issues=[vulnerability()])
        incomplete_baseline = context()
        del incomplete_baseline["base_sha"]
        for options in ({"baseline_error": ValueError("invalid baseline")},
                        {"baseline": incomplete_baseline},
                        {"supply_error": ValueError("unable to verify Alpine package supply")},
                        {"decisions": []}, {"decisions": [supply(digest="bad")]},
                        {"decisions": [{"status": "UPSTREAM_PENDING", "available": "1.2.5-r20"}]}):
            with self.subTest(options=options):
                code, result, _, output, _, stderr, _ = self.invoke(report, **options)
                self.assertEqual(code, 1)
                self.assertEqual(result["decision"], "UNKNOWN")
                self.assertEqual(output, "decision=UNKNOWN\n")
                self.assertIn("evidence incomplete", stderr)

    def test_duplicate_json_fields_are_rejected_at_any_depth(self):
        encoded = json.dumps(trivy_report()).encode()
        reports = [encoded.replace(b'"SchemaVersion": 2', b'"SchemaVersion": 2, "SchemaVersion": 2', 1),
                   encoded.replace(b'"architecture": "amd64"',
                                   b'"architecture": "amd64", "architecture": "arm64"', 1)]
        for report in reports:
            with self.subTest(report=report):
                code, result, _, output, _, stderr, data = self.invoke(report)
                self.assertEqual(code, 1)
                self.assertEqual(result["decision"], "UNKNOWN")
                self.assertEqual(result["report_sha256"], hashlib.sha256(data).hexdigest())
                self.assertEqual(output, "decision=UNKNOWN\n")
                self.assertIn("duplicate JSON field", stderr)

    def test_secret_matches_and_scanner_descriptions_do_not_leak(self):
        secret = "sensitive-token-that-must-not-appear"
        report = trivy_report(issues=[vulnerability(Description=secret, Title=secret)])
        code, result, summary, output, stdout, stderr, _ = self.invoke(report)
        self.assertEqual(code, 0)
        self.assertNotIn(secret, json.dumps(result) + summary + output + stdout + stderr)
        with_secret = copy.deepcopy(report)
        with_secret["Results"].append({"Target": "/etc/config", "Class": "secret", "Type": "text",
                                       "Secrets": [{"RuleID": "generic-secret", "Match": secret,
                                                    "Code": {"Lines": [{"Content": secret}]}}]})
        code, result, summary, output, stdout, stderr, _ = self.invoke(with_secret)
        self.assertEqual(code, 1)
        self.assertEqual(result["decision"], "UNKNOWN")
        self.assertNotIn(secret, json.dumps(result) + summary + output + stdout + stderr)


if __name__ == "__main__":
    unittest.main()
