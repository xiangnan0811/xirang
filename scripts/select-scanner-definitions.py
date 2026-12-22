#!/usr/bin/env python3
"""Select one immutable official ClamAV image for both native builds.

Only the pinned verifier image is executed. Candidate images are created but
never started; the three architecture-independent CVDs are copied out.
"""
import argparse
import datetime as dt
import hashlib
import http.client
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
TAGS = ("1.4", "stable", "latest", "unstable", "unstable-debian", "stable-debian")


def run(*args, capture=False):
    return subprocess.run(args, check=True, text=True, timeout=300,
                          stdout=subprocess.PIPE if capture else sys.stderr,
                          stderr=subprocess.PIPE if capture else sys.stderr).stdout


def baseline_ref(dockerfile):
    text = dockerfile.read_text()
    matches = STAGE.findall(text)
    if not matches and not re.search(r"(?im)^FROM\s+.*\s+AS\s+scanner-definitions\s*$", text):
        return None  # A historical source with no bundled definitions.
    if len(matches) != 1:
        raise ValueError("scanner-definitions must have one pinned official amd64 source")
    return matches[0]


class InvalidCandidate(ValueError):
    pass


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
        raise InvalidCandidate("invalid image configuration digest")
    config = registry.get(REPOSITORY + "@" + config_digest, blob=True)["value"]
    if config.get("os") != "linux" or config.get("architecture") != "amd64":
        raise InvalidCandidate("scanner image is not linux/amd64")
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
        raise InvalidCandidate(f"{name} CVD signature verification failed")


def verify_file(directory, name):
    try:
        output = run("docker", "run", "--rm", "--network=none", "--read-only", "--platform=linux/amd64",
                     "--user=65534:65534", "--cap-drop=ALL", "--security-opt=no-new-privileges",
                     "--entrypoint=/usr/bin/sigtool", "--mount", f"type=bind,src={directory},dst=/cvd,readonly",
                     VERIFIER, "--info=/cvd/" + name + ".cvd", capture=True)
    except subprocess.CalledProcessError as error:
        diagnostic = "ERROR: cvdinfo: Verification: Can't verify database integrity"
        if error.returncode == 1 and diagnostic in (error.stderr or '').splitlines():
            raise InvalidCandidate(f"{name} CVD signature rejected") from error
        raise
    require_verified(output, name)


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
            raise InvalidCandidate(f"invalid {name} CVD")
        path.chmod(0o644)
        verify_file(directory, name)
        try:
            result[name] = header(path)
        except (ValueError, OverflowError) as error:
            raise InvalidCandidate(f"invalid {name} CVD header") from error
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


def candidates(registry, baseline_image, root):
    """Yield verified sets once per digest, in the official selection order."""
    seen = {baseline_image}
    for tag in TAGS:
        ref = None
        try:
            ref = image_digest(registry, REPOSITORY + ":" + tag)
            if ref in seen:
                yield tag, ref, None, "duplicate"
                continue
            seen.add(ref)
            directory = root / tag
            directory.mkdir()
            directory.chmod(0o755)
            value = inspect(ref, directory)
        except (OSError, ValueError, subprocess.SubprocessError, http.client.HTTPException) as error:
            reason = "invalid" if isinstance(error, InvalidCandidate) else "error"
            print(f"Ignoring unavailable or invalid official tag {tag}: {reason}", file=sys.stderr)
            yield tag, ref, None, reason
        else:
            yield tag, ref, value, None


def choose(source, root, observed):
    registry = bi.Registry()
    baseline_image = image_digest(registry, source)
    run("docker", "pull", "--platform", "linux/amd64", VERIFIER)
    baseline_dir = root / "baseline"
    baseline_dir.mkdir()
    baseline_dir.chmod(0o755)
    baseline = inspect(baseline_image, baseline_dir)
    observed.append(("baseline", baseline_image, baseline, None))
    now = dt.datetime.now(dt.timezone.utc)
    remaining = candidates(registry, baseline_image, root)
    for row in remaining:
        observed.append(row)
        value = row[2]
        if value and eligible(value, baseline, now) and any(value[name][0] > baseline[name][0] for name in NAMES):
            break
    now = dt.datetime.now(dt.timezone.utc)
    valid = [(ref, value) for _, ref, value, _ in observed if value and eligible(value, baseline, now)]
    selected = max(valid, key=lambda pair: pair[1]["daily"][:2], default=None)
    return selected, remaining


def select_details(dockerfile):
    source = baseline_ref(dockerfile)
    if source is None:
        return "", ""
    with tempfile.TemporaryDirectory(prefix="scanner-definitions-") as temp:
        root = Path(temp)
        root.chmod(0o755)
        selected, _ = choose(source, root, [])
        if not selected:
            raise ValueError("no fresh signed official CVD set is available")
        ref, value = selected
        print(f"Selected daily version {value['daily'][0]}, built {value['daily'][1].isoformat()}: {ref}", file=sys.stderr)
        return "scanner-definitions=docker-image://" + ref, str(int((value["daily"][1] + MAX_AGE).timestamp()))


def select(dockerfile):
    return select_details(dockerfile)[0]


def check_freshness(dockerfile, context, expires_at, now):
    source = baseline_ref(dockerfile)
    if source is None:
        if context or expires_at:
            raise ValueError("historical source has unexpected scanner evidence")
        return
    pattern = r"scanner-definitions=docker-image://docker\.io/clamav/clamav@sha256:[a-f0-9]{64}"
    if not re.fullmatch(pattern, context):
        raise ValueError("missing or invalid scanner context")
    if not re.fullmatch(r"[1-9][0-9]*", expires_at):
        raise ValueError("missing or invalid scanner expiry")
    expiry = int(expires_at)
    if not now < expiry <= now + int(MAX_AGE.total_seconds()):
        raise ValueError("scanner definitions expired or have a future build time")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--dockerfile", type=Path, required=True)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--actions-output", action="store_true")
    mode.add_argument("--check-freshness", action="store_true")
    args = parser.parse_args()
    try:
        if args.check_freshness:
            check_freshness(args.dockerfile, os.environ.get("SCANNER_CONTEXT", ""),
                            os.environ.get("SCANNER_EXPIRES_AT", ""), dt.datetime.now(dt.timezone.utc).timestamp())
        elif args.actions_output:
            context, expires_at = select_details(args.dockerfile)
            print(f"context={context}\nexpires_at={expires_at}")
        else:
            print(select(args.dockerfile))
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"scanner definition selection failed: {error}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
