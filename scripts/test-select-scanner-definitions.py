#!/usr/bin/env python3
"""Regression tests for the immutable scanner definition selector."""
import contextlib
import datetime as dt
import importlib.util
import io
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("selector", Path(__file__).with_name("select-scanner-definitions.py"))
selector = importlib.util.module_from_spec(spec)
spec.loader.exec_module(selector)


class SelectorTests(unittest.TestCase):
    def setUp(self):
        self.now = dt.datetime(2026, 12, 14, tzinfo=dt.timezone.utc)
        self.baseline = {name: (1, self.now - dt.timedelta(days=3), name) for name in selector.NAMES}

    def test_rejects_stale_future_rollback_and_same_version_replacement(self):
        self.assertTrue(selector.eligible(self.baseline, self.baseline, self.now))
        stale = dict(self.baseline, daily=(1, self.now - dt.timedelta(days=7), "daily"))
        self.assertFalse(selector.eligible(stale, stale, self.now))
        fresh = dict(self.baseline, daily=(1, self.now - dt.timedelta(days=7) + dt.timedelta(seconds=1), "daily"))
        self.assertTrue(selector.eligible(fresh, fresh, self.now))
        future = dict(self.baseline, daily=(2, self.now + dt.timedelta(seconds=1), "new"))
        self.assertFalse(selector.eligible(future, self.baseline, self.now))
        for name in selector.NAMES:
            with self.subTest(name=name):
                self.assertFalse(selector.eligible(dict(self.baseline, **{name: (0, self.now, "old")}), self.baseline, self.now))
                self.assertFalse(selector.eligible(dict(self.baseline, **{name: (1, self.now, "different")}), self.baseline, self.now))
                self.assertFalse(selector.eligible(dict(self.baseline, **{name: (2, self.now - dt.timedelta(days=4), "new")}), self.baseline, self.now))

    def test_header_compares_actual_utc_build_date_with_timestamp(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "daily.cvd"
            data = b"ClamAV-VDB:11 Dec 2026 06-28 +0000:28208:355835:90:abc:sig:builder:1796970484"
            path.write_bytes(data.ljust(512, b" ") + b"body")
            version, built, _ = selector.header(path)
            self.assertEqual(version, 28208)
            self.assertEqual(built, dt.datetime(2026, 12, 11, 6, 28, 4, tzinfo=dt.timezone.utc))
            path.write_bytes(data.replace(b"06-28", b"06-29").ljust(512, b" ") + b"body")
            with self.assertRaises(ValueError):
                selector.header(path)

    def test_rejects_single_platform_image_for_wrong_architecture(self):
        registry = mock.Mock()
        config = "sha256:" + "a" * 64
        registry.get.side_effect = [
            {"digest": "sha256:" + "b" * 64, "value": {"config": {"digest": config}}},
            {"value": {"os": "linux", "architecture": "arm64"}},
        ]
        with self.assertRaises(selector.InvalidCandidate):
            selector.image_digest(registry, selector.VERIFIER)

    def test_signature_verification_must_report_success(self):
        selector.require_verified("Verification OK.\n", "daily")
        for output in ("", "Verification: FAILED\n", "Verification OK. but corrupted\n"):
            with self.subTest(output=output), self.assertRaises(ValueError):
                selector.require_verified(output, "daily")

    def test_legacy_source_and_unpinned_stage(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "Dockerfile"
            path.write_text("FROM alpine\n")
            self.assertEqual(selector.select(path), "")
            path.write_text("FROM docker.io/clamav/clamav:latest AS scanner-definitions\n")
            with self.assertRaises(ValueError):
                selector.baseline_ref(path)

    def test_expired_seed_does_not_block_new_official_set(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "Dockerfile"
            path.write_text("FROM --platform=linux/amd64 " + selector.VERIFIER + " AS scanner-definitions\n")
            stale = dict(self.baseline, daily=(1, self.now - dt.timedelta(days=8), "daily"))
            fresh = dict(stale, daily=(2, self.now - dt.timedelta(hours=1), "new"))
            refs = {selector.VERIFIER: "base", selector.REPOSITORY + ":1.4": "fresh"}
            with mock.patch.object(selector, "image_digest", side_effect=lambda registry, ref: refs[ref]), \
                 mock.patch.object(selector, "inspect", side_effect=lambda ref, directory: {"base": stale, "fresh": fresh}[ref]), \
                 mock.patch.object(selector, "run"), \
                 mock.patch.object(selector.dt, "datetime", wraps=dt.datetime) as clock:
                clock.now.return_value = self.now
                self.assertEqual(selector.select(path), "scanner-definitions=docker-image://fresh")

    def test_debian_fallback_requires_verified_fresh_non_downgraded_data(self):
        stale = dict(self.baseline, daily=(1, self.now - dt.timedelta(days=8), "daily"))
        fresh = dict(stale, daily=(2, self.now - dt.timedelta(hours=1), "new"))
        downgraded = dict(fresh, bytecode=(0, self.now, "old"))
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "Dockerfile"
            path.write_text("FROM --platform=linux/amd64 " + selector.VERIFIER + " AS scanner-definitions\n")
            refs = {selector.REPOSITORY + ":unstable-debian": "first",
                    selector.REPOSITORY + ":stable-debian": "second"}
            for first, second, expected in (
                (fresh, fresh, "first"),
                (ValueError("bad signature"), fresh, "second"),
                (downgraded, stale, None),
            ):
                def inspect(ref, directory):
                    result = {"first": first, "second": second, "base": stale}[ref]
                    if isinstance(result, ValueError):
                        raise result
                    return result

                with self.subTest(expected=expected), \
                     mock.patch.object(selector, "image_digest", side_effect=lambda registry, ref: refs.get(ref, "base")), \
                     mock.patch.object(selector, "inspect", side_effect=inspect), \
                     mock.patch.object(selector, "run"), \
                     mock.patch.object(selector.dt, "datetime", wraps=dt.datetime) as clock:
                    clock.now.return_value = self.now
                    if expected is None:
                        with self.assertRaisesRegex(ValueError, "no fresh signed official CVD set"):
                            selector.select(path)
                    else:
                        self.assertEqual(selector.select(path), "scanner-definitions=docker-image://" + expected)

    def test_selected_candidate_supplies_expiry_and_default_context(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "Dockerfile"
            path.write_text("FROM --platform=linux/amd64 " + selector.VERIFIER + " AS scanner-definitions\n")
            fresh = dict(self.baseline, daily=(2, self.now - dt.timedelta(hours=1), "new"))
            selected_ref = selector.REPOSITORY + "@sha256:" + "a" * 64
            with mock.patch.object(selector, "choose", return_value=((selected_ref, fresh), iter(()))):
                context, expiry = selector.select_details(path)
                self.assertEqual(context, "scanner-definitions=docker-image://" + selected_ref)
                self.assertEqual(expiry, str(int((fresh["daily"][1] + selector.MAX_AGE).timestamp())))
                self.assertEqual(selector.select(path), context)
                output = io.StringIO()
                with mock.patch.object(sys, "argv", ["selector", "--dockerfile", str(path), "--actions-output"]), \
                     contextlib.redirect_stdout(output):
                    self.assertEqual(selector.main(), 0)
                fields = dict(line.split("=", 1) for line in output.getvalue().splitlines())
                self.assertEqual(fields, {"context": context, "expires_at": expiry})
                self.assertEqual(selector.choose.call_count, 3)  # One selection per invocation.

    def test_freshness_requires_valid_evidence_and_strict_deadline(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "Dockerfile"
            path.write_text("FROM --platform=linux/amd64 " + selector.VERIFIER + " AS scanner-definitions\n")
            context = "scanner-definitions=docker-image://" + selector.VERIFIER
            now = int(self.now.timestamp())
            selector.check_freshness(path, context, str(now + 1), now)
            for bad_context, expiry in (("", str(now + 1)), (context + "x", str(now + 1)),
                                        (context, ""), (context, "01"), (context, "invalid"),
                                        (context, str(now)), (context, str(now - 1)),
                                        (context, str(now + int(selector.MAX_AGE.total_seconds()) + 1))):
                with self.subTest(context=bad_context, expiry=expiry), self.assertRaises(ValueError):
                    selector.check_freshness(path, bad_context, expiry, now)
            path.write_text("FROM alpine\n")
            selector.check_freshness(path, "", "", now)
            with self.assertRaises(ValueError):
                selector.check_freshness(path, context, str(now + 1), now)
            path.write_text("FROM docker.io/clamav/clamav:latest AS scanner-definitions\n")
            with self.assertRaises(ValueError):
                selector.check_freshness(path, "", "", now)

    def test_external_command_has_deadline(self):
        with mock.patch.object(selector.subprocess, "run") as command:
            selector.run("docker", "pull", "pinned")
            self.assertEqual(command.call_args.kwargs["timeout"], 300)

    def test_selects_freshest_valid_distinct_digest(self):
        with tempfile.TemporaryDirectory() as temp:
            path = Path(temp) / "Dockerfile"
            path.write_text("FROM --platform=linux/amd64 " + selector.VERIFIER + " AS scanner-definitions\n")
            fresh = dict(self.baseline, daily=(2, self.now - dt.timedelta(hours=1), "new"))
            rejected = dict(fresh, main=(0, self.now, "old"))
            refs = {selector.VERIFIER: "base", selector.REPOSITORY + ":1.4": "fresh",
                    selector.REPOSITORY + ":stable": "base", selector.REPOSITORY + ":latest": "fresh",
                    selector.REPOSITORY + ":unstable": "rejected"}
            databases = {"base": self.baseline, "fresh": fresh, "rejected": rejected}
            with mock.patch.object(selector, "image_digest", side_effect=lambda registry, ref: refs[ref]), \
                 mock.patch.object(selector, "inspect", side_effect=lambda ref, directory: databases[ref]), \
                 mock.patch.object(selector, "run"), \
                 mock.patch.object(selector.dt, "datetime", wraps=dt.datetime) as clock:
                clock.now.return_value = self.now
                self.assertEqual(selector.select(path), "scanner-definitions=docker-image://fresh")


if __name__ == "__main__":
    unittest.main()
