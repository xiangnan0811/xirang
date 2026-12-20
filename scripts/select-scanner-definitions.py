#!/usr/bin/env python3
"""Select one immutable official ClamAV image for both native builds.

Only the pinned verifier image is executed. Candidate images are created but
never started; the three architecture-independent CVDs are copied out.
"""
import argparse
import datetime as dt
import hashlib
import importlib.util
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

SPEC = importlib.util.spec_from_file_location("build_inputs", Path(__file__).with_name("build-inputs.py"))
bi = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(bi)
REPOSITORY = "docker.io/clamav/clamav"
VERIFIER = REPOSITORY + "@sha256:da28621f5977713cba8a53d0e06e7dd53320a06fa9532d9c780c888a2b673eb1"
NAMES = ("main", "daily", "bytecode")
STAGE = re.compile(r"^FROM --platform=linux/amd64 (docker\.io/clamav/clamav@sha256:[a-f0-9]{64}) AS scanner-definitions\s*$", re.M)
MAX_AGE = dt.timedelta(days=7)


def run(*args, capture=False):
    return subprocess.run(args, check=True, text=True, timeout=300,
                          stdout=subprocess.PIPE if capture else sys.stderr).stdout


def baseline_ref(dockerfile):
    text = dockerfile.read_text()
    matches = STAGE.findall(text)
    if not matches and not re.search(r"(?im)^FROM\s+.*\s+AS\s+scanner-definitions\s*$", text):
        return None  # A historical source with no bundled definitions.
    if len(matches) != 1:
        raise ValueError("scanner-definitions must have one pinned official amd64 source")
    return matches[0]


def image_digest(registry, ref):
    image = registry.get(ref)
    value = image["value"]
    if "manifests" in value:
        digest = bi.select_platform(value, "amd64")
        value = registry.get(REPOSITORY + "@" + digest)["value"]
    else:
        digest = image["digest"]
    config_digest = value.get("config", {}).get("digest", "")
    if not re.fullmatch(r"sha256:[a-f0-9]{64}", config_digest):
        raise ValueError("invalid image configuration digest")
    config = registry.get(REPOSITORY + "@" + config_digest, blob=True)["value"]
    if config.get("os") != "linux" or config.get("architecture") != "amd64":
        raise ValueError("scanner image is not linux/amd64")
    return REPOSITORY + "@" + digest


def header(path):
    with path.open("rb") as stream:
        raw = stream.read(512)
        digest = hashlib.sha256()
        digest.update(raw)
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            digest.update(block)
    fields = raw.rstrip(b" \0").decode("ascii").split(":")
    if len(fields) != 9 or fields[0] != "ClamAV-VDB" or not fields[2].isdigit() or not fields[8].isdigit():
        raise ValueError("invalid CVD header")
    timestamp = dt.datetime.fromtimestamp(int(fields[8]), dt.timezone.utc)
    # The signed CVD metadata contains both representations. Compare them at
    # minute precision; the human-readable field intentionally omits seconds.
    human = dt.datetime.strptime(fields[1], "%d %b %Y %H-%M %z")
    if human.replace(second=0, microsecond=0) != timestamp.replace(second=0, microsecond=0):
        raise ValueError("inconsistent CVD build time")
    return (int(fields[2]), timestamp, digest.hexdigest())


def require_verified(output, name):
    if not re.search(r"(?m)^Verification OK\.\s*$", output):
        raise ValueError(f"{name} CVD signature verification failed")


def inspect(ref, directory):
    run("docker", "pull", "--platform", "linux/amd64", ref)
    cid = run("docker", "create", "--platform", "linux/amd64", "--entrypoint", "/bin/true", ref, capture=True).strip()
    try:
        for name in NAMES:
            run("docker", "cp", f"{cid}:/var/lib/clamav/{name}.cvd", str(directory / f"{name}.cvd"))
    finally:
        run("docker", "rm", "-v", cid)
    result = {}
    for name in NAMES:
        path = directory / f"{name}.cvd"
        if not path.is_file() or path.is_symlink() or path.stat().st_size <= 512:
            raise ValueError(f"invalid {name} CVD")
        path.chmod(0o644)
        output = run("docker", "run", "--rm", "--network=none", "--read-only", "--platform=linux/amd64",
                     "--user=65534:65534", "--cap-drop=ALL", "--security-opt=no-new-privileges",
                     "--entrypoint=/usr/bin/sigtool", "--mount", f"type=bind,src={directory},dst=/cvd,readonly",
                     VERIFIER, "--info=/cvd/" + name + ".cvd", capture=True)
        require_verified(output, name)
        result[name] = header(path)
    return result


def eligible(candidate, baseline, now):
    for name in NAMES:
        version, timestamp, digest = candidate[name]
        old_version, old_time, old_digest = baseline[name]
        if version < old_version or timestamp < old_time:
            return False
        if version == old_version and digest != old_digest:
            return False
        if timestamp > now:
            return False
    return now - candidate["daily"][1] < MAX_AGE


def select(dockerfile):
    source = baseline_ref(dockerfile)
    if source is None:
        return ""
    registry = bi.Registry()
    baseline_image = image_digest(registry, source)
    run("docker", "pull", "--platform", "linux/amd64", VERIFIER)
    with tempfile.TemporaryDirectory(prefix="scanner-definitions-") as temp:
        root = Path(temp)
        os.chmod(root, 0o755)
        baseline_dir = root / "baseline"
        baseline_dir.mkdir()
        baseline_dir.chmod(0o755)
        baseline = inspect(baseline_image, baseline_dir)
        now = dt.datetime.now(dt.timezone.utc)
        candidates = [(baseline_image, baseline)]
        seen = {baseline_image}
        for tag in ("1.4", "stable", "latest", "unstable", "unstable-debian", "stable-debian"):
            try:
                ref = image_digest(registry, REPOSITORY + ":" + tag)
                if ref in seen:
                    continue
                seen.add(ref)
                directory = root / tag
                directory.mkdir()
                directory.chmod(0o755)
                value = inspect(ref, directory)
                candidates.append((ref, value))
                # Stop after the first fresh, non-downgraded newer set. Most
                # runs therefore download at most one distinct upstream image.
                if eligible(value, baseline, now) and any(value[name][0] > baseline[name][0] for name in NAMES):
                    break
            except (OSError, ValueError, subprocess.SubprocessError) as error:
                print(f"Ignoring unavailable or invalid official tag {tag}: {error}", file=sys.stderr)
        now = dt.datetime.now(dt.timezone.utc)
        valid = [(ref, value) for ref, value in candidates if eligible(value, baseline, now)]
        if not valid:
            raise ValueError("no fresh signed official CVD set is available")
        ref, value = max(valid, key=lambda pair: (pair[1]["daily"][0], pair[1]["daily"][1]))
        print(f"Selected daily version {value['daily'][0]}, built {value['daily'][1].isoformat()}: {ref}", file=sys.stderr)
        return "scanner-definitions=docker-image://" + ref


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dockerfile", type=Path, required=True)
    args = parser.parse_args()
    try:
        print(select(args.dockerfile))
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"scanner definition selection failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
