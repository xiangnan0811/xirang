#!/usr/bin/env python3
"""Offline Dockerfile root consumers and adoption behavior."""
import copy
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import types
import unittest
from unittest import mock

SCRIPT = Path(__file__).with_name("build-inputs.py").resolve()
spec = importlib.util.spec_from_file_location("build_inputs", SCRIPT)
bi = importlib.util.module_from_spec(spec)
spec.loader.exec_module(bi)


class PublishTests(unittest.TestCase):
    def test_push_exports_only_the_verified_build(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            # A pre-existing tag points at a development build. No real daemon or credentials.
            (root / "python3").write_text('''#!/bin/sh
[ "$*" = 'scripts/build-inputs.py verify --for-release' ] && [ "$STRICT" = yes ] || exit 1
touch verified
''')
            (root / "docker").write_text('''#!/bin/sh
case "$1" in
    version) echo arm64 ;;
    build) echo development > local ;;
    push) echo "$(cat local) $2" >> published ;;
    buildx)
        test -f verified && test "$2" = build && test "$BUILD" = ok || exit 1
        shift 2
        while [ "$#" -gt 0 ]; do
            case "$1" in
                --platform) platform=$2; shift 2 ;;
                -t) tags="$tags $2"; shift 2 ;;
                -f) file=$2; shift 2 ;;
                --push) push=yes; shift ;;
                .) break ;;
                *) exit 1 ;;
            esac
        done
        test "$push" = yes && test "$file" = deploy/allinone/Dockerfile && test "$1" = . || exit 1
        for tag in $tags; do echo "$platform $tag" >> published; done ;;
    *) exit 1 ;;
esac
''')
            for program in ("python3", "docker"):
                (root / program).chmod(0o755)
            published = root / "published"
            image = "docker.io/linnea7171/xirang:"

            def invoke(target, *, tag="v1", latest=0, strict="yes", build="ok", success=True):
                (root / "verified").unlink(missing_ok=True)
                published.unlink(missing_ok=True)
                result = subprocess.run(
                    ["make", "-f", bi.ROOT / "Makefile", target, f"DOCKER_TAG={tag}", f"TAG_LATEST={latest}"],
                    cwd=root, env={"PATH": temp + os.pathsep + os.defpath, "STRICT": strict, "BUILD": build},
                    capture_output=True, text=True, timeout=10)
                self.assertEqual(result.returncode == 0, success, result.stderr)
                if not success or target == "docker-build":
                    self.assertFalse(published.exists())
                else:
                    return published.read_text().splitlines()

            invoke("docker-build", strict="no", latest=1)
            self.assertEqual((root / "local").read_text().strip(), "development")
            for target, platform in (("docker-push", "linux/arm64"), ("docker-buildx", "linux/amd64,linux/arm64")):
                with self.subTest(target=target):
                    invoke(target, strict="no", success=False)
                    invoke(target, build="failed", success=False)
                    invoke(target, tag="latest", success=False)
                    version = f"{platform} {image}v1"
                    latest = f"{platform} {image}latest"
                    self.assertEqual(invoke(target), [version])
                    self.assertEqual(invoke(target, latest=1), [version, latest])
                    self.assertEqual(invoke(target, tag="latest", latest=1), [latest])


class ConsumerTests(unittest.TestCase):
    def setUp(self):
        # Keep real lock identities and projection records, but make root policy
        # independent of whichever release is currently being maintained.
        self.lock = copy.deepcopy(bi.read_json(bi.LOCK))
        self.lock.pop("development_only", None)
        self.lock["schema_version"] = 1
        for role, profile in self.lock["profiles"].items():
            profile.pop("platform_overrides", None)
            profile["roots"] = sorted([role + "=1-r0", "shared=2-r0"])
        self.split = copy.deepcopy(self.lock)
        self.split["schema_version"] = 2
        for role in self.split["profiles"]:
            profile = self.split["profiles"][role]
            name, version = profile["roots"][0].split("=", 1)
            profile["platform_overrides"] = {"linux/arm64": {name: version + ".1"}}
        self.files = {}
        for image in ("core", "worker"):
            blocks = []
            for role in bi.root_roles(image, self.lock):
                blocks.append("FROM alpine\nARG TARGETARCH\n" + bi.render_root_instruction(role, self.lock["profiles"][role]))
            self.files[image] = "\n\n".join(blocks) + "\n"

    def test_shared_split_shared_round_trip(self):
        for image, text in self.files.items():
            with self.subTest(image=image):
                bi.verify_dockerfile_roots(text, image, self.lock)
                divergent = bi.rewrite_dockerfile_roots(text, image, self.lock, self.split)
                bi.verify_dockerfile_roots(divergent, image, self.split)
                self.assertIn('case "$TARGETARCH" in', divergent)
                self.assertEqual(bi.rewrite_dockerfile_roots(divergent, image, self.split, self.lock), text)

    def test_split_shell_selects_only_its_native_roots(self):
        for image, original in self.files.items():
            text = bi.rewrite_dockerfile_roots(original, image, self.lock, self.split)
            for role, (start, end, _) in bi.root_instruction_spans(text, image, self.split).items():
                block = re.sub(r"\\\n\s*", " ", text[start:end])
                case = "case " + block.split(" case ", 1)[1].split(" esac;", 1)[0] + ' esac; printf "%s\\n" "$@"'
                for arch in (*bi.ARCHES, "riscv64"):
                    result = subprocess.run(["sh", "-c", case], env={**os.environ, "TARGETARCH": arch},
                                            capture_output=True, text=True)
                    with self.subTest(image=image, role=role, arch=arch):
                        if arch in bi.ARCHES:
                            self.assertEqual(result.returncode, 0, result.stderr)
                            self.assertEqual(result.stdout.splitlines(), bi.effective_roots(self.split["profiles"][role], arch))
                        else:
                            self.assertNotEqual(result.returncode, 0)
                            self.assertEqual(result.stdout, "")

    def test_wrong_arch_mount_duplicate_and_extra_commands_fail(self):
        image = "worker"
        text = bi.rewrite_dockerfile_roots(self.files[image], image, self.lock, self.split)
        span = bi.root_instruction_spans(text, image, self.split)["worker-runtime"]
        block = text[span[0]:span[1]]
        mutations = [
            text.replace("arm64) set --", "amd64) set --", 1),
            text.replace("from=worker-runtime-inputs,source=/inputs,target=/build-inputs", "from=cgo-builder-inputs,source=/inputs,target=/build-inputs", 1),
            text[:span[1]] + "\n" + block + text[span[1]:],
            text.replace('esac; \\\n    sh /build-inputs/install.sh', 'esac; echo unexpected; \\\n    sh /build-inputs/install.sh', 1),
            text.replace("ARG TARGETARCH", "ARG TARGETARCH\nARG TARGETARCH=amd64", 1),
            text.replace('*) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;;', '*) set -- ;;', 1),
        ]
        for mutated in mutations:
            with self.subTest(mutation=mutations.index(mutated)):
                with self.assertRaises(bi.InvalidInput):
                    bi.verify_dockerfile_roots(mutated, image, self.split)

    def test_invalid_root_policy_and_schema_are_rejected(self):
        name = self.split["profiles"]["worker-runtime"]["roots"][0].split("=", 1)[0]
        for override in ({"linux/arm64": {"not-a-root": "1-r0"}},
                         {"linux/arm64": {name: "3-r0"}, "linux/amd64": {name: "4-r0"}},
                         {"linux/riscv64": {name: "3-r0"}}):
            bad = copy.deepcopy(self.split)
            bad["profiles"]["worker-runtime"]["platform_overrides"] = override
            with self.subTest(override=override), self.assertRaises(bi.InvalidInput):
                bi.verify_dockerfile_roots(self.files["worker"], "worker", bad)
        bad = copy.deepcopy(self.split)
        bad["schema_version"] = 1
        with self.assertRaises(bi.InvalidInput):
            bi.verify_dockerfile_roots(self.files["worker"], "worker", bad)

    def test_cli_partial_lock_and_arbitrary_working_directory(self):
        text = bi.rewrite_dockerfile_roots(self.files["worker"], "worker", self.lock, self.split)
        partial = {"schema_version": 2, "profiles": {role: self.split["profiles"][role]
                   for role in ("cgo-builder", "worker-runtime")}}
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory)
            (path / "Dockerfile").write_text(text)
            (path / "lock.json").write_text(json.dumps(partial))
            command = [sys.executable, str(SCRIPT), "verify-dockerfile", "--dockerfile", "Dockerfile",
                       "--image", "worker", "--lock", "lock.json"]
            result = subprocess.run(command, cwd=path, capture_output=True, text=True)
            self.assertEqual(result.returncode, 0, result.stderr)
            (path / "Dockerfile").write_text(text.replace('arm64) set --', 'amd64) set --', 1))
            result = subprocess.run(command, cwd=path, capture_output=True, text=True)
            self.assertNotEqual(result.returncode, 0)

    def test_adopt_rewrites_both_dockerfiles_and_inventory(self):
        # The transaction verifier is isolated here: the retained manifests are
        # genuine current fixtures and cannot authenticate synthetic overrides.
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            for image, subdir in (("core", "allinone"), ("worker", "worker")):
                target = root / "deploy" / subdir / "Dockerfile"
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text(self.files[image])
            lock_path = root / "deploy/build-inputs/lock.json"
            lock_path.parent.mkdir(parents=True)
            bi.write_json(lock_path, self.lock)
            projection = root / "backend/production_apk_inputs.json"
            projection.parent.mkdir(parents=True)
            candidate = root / "candidate"
            candidate.mkdir()
            shutil.copytree(bi.LOCK.parent / "manifests", candidate / "manifests")
            args = types.SimpleNamespace(candidate=candidate)
            with mock.patch.object(bi, "ROOT", root), mock.patch.object(bi, "LOCK", lock_path), \
                 mock.patch.object(bi, "WORKER_PROJECTION", projection), \
                 mock.patch.object(bi, "load_spec", return_value={}), \
                 mock.patch.object(bi, "validate_lock", side_effect=lambda lock, *_: lock):
                for target_lock in (self.split, self.lock):
                    bi.write_json(candidate / "lock.json", target_lock)
                    (candidate / "worker-inputs.json").write_bytes(bi.projection_bytes(target_lock))
                    bi.adopt(args)
                    for image, subdir in (("core", "allinone"), ("worker", "worker")):
                        actual = (root / "deploy" / subdir / "Dockerfile").read_text()
                        bi.verify_dockerfile_roots(actual, image, target_lock)
                        if target_lock is self.lock:
                            self.assertEqual(actual, self.files[image])
                    inventory = json.loads(projection.with_name("production_apk_packages.json").read_bytes())
                    profile = target_lock["profiles"]["worker-runtime"]
                    name = profile["roots"][0].split("=", 1)[0]
                    row = next(row for row in inventory if row["name"] == name and row["runtime"])
                    amd = dict(pin.split("=", 1) for pin in bi.effective_roots(profile, "amd64"))[name]
                    arm = dict(pin.split("=", 1) for pin in bi.effective_roots(profile, "arm64"))[name]
                    if amd == arm:
                        self.assertEqual(row["version"], amd)
                        self.assertNotIn("platform_versions", row)
                    else:
                        self.assertEqual(row["version"], "")
                        self.assertEqual(row["platform_versions"], {"linux/amd64": amd, "linux/arm64": arm})


if __name__ == "__main__":
    unittest.main()
