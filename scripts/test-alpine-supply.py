#!/usr/bin/env python3
"""Offline supply decisions using synthetic signed-index substitutes.

These tests exercise index parsing and decision logic with a fake apk process;
only the live acceptance check can verify Alpine signatures and transport.
"""

import hashlib
import importlib.util
import io
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest
from unittest import mock

spec = importlib.util.spec_from_file_location("alpine_supply", Path(__file__).with_name("alpine_supply.py"))
supply = importlib.util.module_from_spec(spec)
spec.loader.exec_module(supply)

IMAGE = "docker.io/linnea7171/xirang@sha256:" + "1" * 64
REAL_RUN = subprocess.run


def record(name, version, arch="x86_64"):
    return f"P:{name}\nV:{version}\nA:{arch}\n\n"


FAKE_APK = r'''#!/bin/sh
set -eu
case "$1" in
    --print-arch) printf '%s\n' "$FAKE_ARCH" ;;
    --arch)
        [ "$2" = "$FAKE_TARGET" ] && [ "$3" = --keys-dir ] && [ "$4" = "/usr/share/apk/keys/$2" ] || exit 1
        shift 4
        exec apk "$@" ;;
    --repositories-file)
        [ "$3" = --cache-dir ] || exit 1
        [ "$5" = --update-cache ] && [ "$6" = update ] || exit 1
        [ "$(cat "$2")" = "https://dl-cdn.alpinelinux.org/alpine/v$FAKE_SERIES/main" ] || exit 1
        [ "${FAKE_FAIL:-0}" = 0 ] || exit 1
        cp "$FAKE_INDEXES"/* "$4"/
        ;;
    version)
        case "$2" in
            -c) case "$3" in [0-9]*-r[0-9]*) exit 0 ;; *) exit 1 ;; esac ;;
            -t)
                if [ "$3" = "$4" ]; then echo '='
                elif [ "$(printf '%s\n%s\n' "$3" "$4" | sort -V | head -n 1)" = "$3" ]; then echo '<'
                else echo '>'; fi ;;
            *) exit 1 ;;
        esac ;;
    *) exit 1 ;;
esac
'''


class SupplyTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.indexes = self.root / "indexes"
        self.indexes.mkdir()
        (self.root / "apk").write_text(FAKE_APK)
        (self.root / "apk").chmod(0o755)
        (self.root / "alpine-release").write_text("3.23.2\n")
        self.write_index("main", record("base", "1.0-r0"))
        self.calls = []

    def write_index(self, name, data):
        with tarfile.open(self.indexes / f"APKINDEX.{name}.tar.gz", "w:gz") as archive:
            raw = data.encode()
            entry = tarfile.TarInfo("APKINDEX")
            entry.size = len(raw)
            archive.addfile(entry, io.BytesIO(raw))

    def run_fake(self, command, **kwargs):
        self.calls.append(command)
        self.assertEqual(command[:6], ["docker", "run", "--rm", "--platform", command[4], "--entrypoint"])
        self.assertEqual(command[6:9], ["sh", IMAGE, "-c"])
        script = command[9].replace("/etc/alpine-release", str(self.root / "alpine-release"))
        script = script.replace("/etc/apk/repositories.d", str(self.root / "base-repositories.d"))
        env = dict(os.environ, PATH=str(self.root) + ":" + os.environ["PATH"],
                   FAKE_INDEXES=str(self.indexes), FAKE_SERIES=command[11],
                   FAKE_ARCH=os.environ.get("FAKE_APK_ARCH", "aarch64" if command[4].endswith("arm64") else "x86_64"))
        return REAL_RUN(["sh", "-c", script, *command[10:]], env=env, **kwargs)

    def check(self, requests, arch="amd64", series="3.23"):
        with mock.patch.object(supply.subprocess, "run", side_effect=self.run_fake):
            decisions = supply.check_supply(IMAGE, series, arch, requests)
        for decision in decisions:
            self.assertEqual(decision["index_sha256"], hashlib.sha256(
                (self.indexes / "APKINDEX.main.tar.gz").read_bytes()).hexdigest())
        return [{"status": d["status"], "available": d["available"]} for d in decisions]

    def test_multiple_pins_share_lookup_and_use_highest_real_package_version(self):
        self.write_index("main", record("base", "1.0-r0") + record("base", "1.1-r0") + record("new", "2.0-r0", "noarch") + record("base", "1.2-r0") + record("new", "2.1-r0", "noarch"))
        self.assertEqual(self.check([("base", "1.0-r0", "2.0-r0"), ("new", "2.0-r0", "2.1-r0")]), [
            {"status": "UPSTREAM_PENDING", "available": "1.2-r0"},
            {"status": "FIX_AVAILABLE", "available": "2.1-r0"},
        ])
        self.assertEqual(len(self.calls), 1)

    def test_monitor_uses_target_keys_and_compares_all_thresholds_on_host(self):
        self.write_index('main', record('base', '1.0-r10', 'aarch64'))
        with mock.patch.dict(os.environ, FAKE_TARGET='aarch64'), \
             mock.patch.object(supply.subprocess, 'run', side_effect=self.run_fake):
            rows = supply.monitor_supply(IMAGE, '3.24', 'arm64', [
                ('base', '1.0-r1', '1.0-r9'), ('base', '1.0-r1', '1.0-r11')])
        self.assertEqual(self.calls[0][4], 'linux/amd64')
        self.assertEqual([r['status'] for r in rows], ['FIX_AVAILABLE', 'UPSTREAM_PENDING'])

    def test_newer_fixed_package_is_found_when_installed_version_was_removed(self):
        self.write_index("main", record("base", "2.1-r0"))
        self.assertEqual(self.check([("base", "1.0-r0", "2.0-r0")]), [
            {"status": "FIX_AVAILABLE", "available": "2.1-r0"},
        ])

    def test_missing_or_only_older_version_cannot_prove_pending(self):
        self.write_index("main", record("base", "1.0-r0"))
        self.assertEqual(self.check([("missing", "1.0-r0", "2.0-r0"), ("base", "1.1-r0", "2.0-r0")]), [
            {"status": "UNKNOWN", "available": ""}, {"status": "UNKNOWN", "available": ""},
        ])

    def test_installed_at_or_above_fixed_is_unknown(self):
        self.assertEqual(self.check([("base", "1.0-r0", "1.0-r0"), ("base", "1.0-r0", "0.9-r0")]), [
            {"status": "UNKNOWN", "available": ""}, {"status": "UNKNOWN", "available": ""},
        ])

    def test_arm64_and_noarch_are_accepted(self):
        self.write_index("main", record("base", "1.1-r0", "aarch64") + record("other", "1.0-r0", "noarch"))
        self.assertEqual(self.check([("base", "1.0-r0", "1.1-r0")], "arm64"), [
            {"status": "FIX_AVAILABLE", "available": "1.1-r0"},
        ])

    def test_324_uses_matching_signed_index_and_checks_base_series(self):
        (self.root / "alpine-release").write_text("3.24.1\n")
        self.assertEqual(self.check([("base", "1.0-r0", "2.0-r0")], series="3.24"), [
            {"status": "UPSTREAM_PENDING", "available": "1.0-r0"},
        ])
        (self.root / "alpine-release").write_text("3.23.5\n")
        with self.assertRaises(ValueError):
            self.check([("base", "1.0-r0", "2.0-r0")], series="3.24")

    def test_324_rejects_wrong_index_architecture(self):
        (self.root / "alpine-release").write_text("3.24.1\n")
        self.write_index("main", record("base", "1.0-r0", "aarch64"))
        with self.assertRaises(ValueError):
            self.check([("base", "1.0-r0", "2.0-r0")], series="3.24")

    def test_324_rejects_wrong_base_architecture(self):
        (self.root / "alpine-release").write_text("3.24.1\n")
        with mock.patch.dict(os.environ, {"FAKE_APK_ARCH": "aarch64"}):
            with self.assertRaises(ValueError):
                self.check([("base", "1.0-r0", "2.0-r0")], series="3.24")

    def test_wrong_index_architecture_and_invalid_index_versions_fail(self):
        for text in (record("base", "1.1-r0", "aarch64"), record("base", "invalid"), "P:base\nV:1.0-r0\n\n"):
            with self.subTest(text=text):
                self.write_index("main", text)
                with self.assertRaises(ValueError):
                    self.check([("base", "1.0-r0", "2.0-r0")])

    def test_missing_or_empty_index_fails_closed(self):
        (self.indexes / "APKINDEX.main.tar.gz").unlink()
        with self.assertRaises(ValueError):
            self.check([("base", "1.0-r0", "2.0-r0")])
        self.write_index("main", "")
        with self.assertRaises(ValueError):
            self.check([("base", "1.0-r0", "2.0-r0")])

    def test_virtual_provider_does_not_count_as_a_real_package(self):
        self.write_index("main", record("provider", "1.0-r0") + "P:another\nV:1.0-r0\nA:x86_64\np:virtual=1.0-r0\n\n")
        self.assertEqual(self.check([("virtual", "1.0-r0", "2.0-r0")]), [
            {"status": "UNKNOWN", "available": ""},
        ])

    def test_incomplete_or_failed_update_never_proves_pending(self):
        (self.indexes / "APKINDEX.main.tar.gz").write_bytes(b"not an archive")
        with self.assertRaises(ValueError):
            self.check([("base", "1.0-r0", "2.0-r0")])
        with mock.patch.dict(os.environ, {"FAKE_FAIL": "1"}):
            with self.assertRaises(ValueError):
                self.check([("base", "1.0-r0", "2.0-r0")])

    def test_bad_baseline_architecture_and_versions_fail(self):
        (self.root / "alpine-release").write_text("3.22.0\n")
        with self.assertRaises(ValueError):
            self.check([("base", "1.0-r0", "2.0-r0")])
        (self.root / "alpine-release").write_text("3.23.2\n")
        with self.assertRaises(ValueError):
            self.check([("base", "invalid", "2.0-r0")])

    def test_validation_rejects_unsupported_and_untrusted_inputs(self):
        for image, alpine, arch, requests in (
            ("alpine:3.23", "3.23", "amd64", []),
            (IMAGE, "3.22", "amd64", []),
            (IMAGE, "3.23", "386", []),
            (IMAGE, "3.23", "amd64", [("x;bad", "1.0-r0", "2.0-r0")]),
            (IMAGE, "3.23", "amd64", [("x", "1.0-r0", "")]),
        ):
            with self.subTest(image=image, alpine=alpine, arch=arch, requests=requests):
                with self.assertRaises(ValueError):
                    supply.check_supply(image, alpine, arch, requests)

    def test_empty_requests_do_not_start_docker(self):
        self.assertEqual(self.check([]), [])
        self.assertEqual(self.calls, [])

    def test_expired_series_is_rejected(self):
        for series in ("3.23", "3.24"):
            with self.subTest(series=series), mock.patch.object(supply, "date") as clock:
                clock.today.return_value = supply.SUPPORTED_UNTIL[series]
                with self.assertRaises(ValueError):
                    supply.check_supply(IMAGE, series, "amd64", [])

    def test_docker_failure_and_malformed_output_raise_value_error(self):
        for result in (OSError("no docker"), subprocess.CalledProcessError(1, "docker"),
                       subprocess.TimeoutExpired("docker", 120),
                       subprocess.CompletedProcess([], 0, stdout="UPSTREAM_PENDING\t\n", stderr="")):
            with self.subTest(result=result):
                with mock.patch.object(supply.subprocess, "run", side_effect=result if isinstance(result, Exception) else None,
                                       return_value=None if isinstance(result, Exception) else result):
                    with self.assertRaises(ValueError):
                        supply.check_supply(IMAGE, "3.23", "amd64", [("base", "1.0-r0", "2.0-r0")])


if __name__ == "__main__":
    unittest.main()
