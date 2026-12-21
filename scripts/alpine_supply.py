#!/usr/bin/env python3
"""Check exact package versions against fresh, signed Alpine repositories.

The caller must obtain ``trusted_image`` from the independently verified retained
baseline. This module checks its identity, but cannot establish its provenance.
"""

from __future__ import annotations

from datetime import date
import re
import subprocess


# Restrict the exception to a qualified release and expire it conservatively.
# Alpine main support dates: https://alpinelinux.org/releases/
SUPPORTED_UNTIL = {"3.23": date(2027, 11, 1), "3.24": date(2028, 6, 1)}
IMAGE = re.compile(r"docker\.io/linnea7171/xirang@sha256:(?!0{64}$)[a-f0-9]{64}\Z")
NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9+_.-]*\Z")
VERSION = re.compile(r"[A-Za-z0-9][A-Za-z0-9+_.~-]*\Z")

# One container and one fresh signed index update serve all the requests. The
# installed database is never queried: package versions come only from the
# verified main APKINDEX archive downloaded in this invocation.
_HEADER = r'''
set -eu
export LC_ALL=C
series=$1
expected_arch=$2
shift 2
'''
_LOOKUP = r'''
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT HUP INT TERM
mkdir "$tmp/cache"
printf '%s\n' "https://dl-cdn.alpinelinux.org/alpine/v$series/main" > "$tmp/repositories"
# Ignore any extra repositories configured in the retained base.
if [ -d /etc/apk/repositories.d ]; then mv /etc/apk/repositories.d "$tmp/base-repositories.d"; fi
update_index --repositories-file "$tmp/repositories" --cache-dir "$tmp/cache" \
    --update-cache update >&2
set -- "$@" # Preserve all requested triples while checking the cache separately.
count=0
for archive in "$tmp"/cache/APKINDEX.*.tar.gz; do
    [ -f "$archive" ] || continue
    count=$((count + 1))
    index_sha256=$(sha256sum "$archive")
    index_sha256=${index_sha256%% *}
    tar -xOf "$archive" APKINDEX > "$tmp/index.$count"
    [ -s "$tmp/index.$count" ] || exit 12
done
[ "$count" -eq 1 ] || exit 13
while [ "$#" -gt 0 ]; do
    name=$1 installed=$2 fixed=$3
    shift 3
    apk version -c "$installed" >/dev/null || exit 14
    apk version -c "$fixed" >/dev/null || exit 14
    order=$(apk version -t "$installed" "$fixed") || exit 15
    case "$order" in '<'|'='|'>') ;; *) exit 15 ;; esac
    if [ "$order" != '<' ]; then
        printf 'UNKNOWN\t\t%s\n' "$index_sha256"
        continue
    fi
    # APKINDEX fields are records separated by blank lines. Only real package
    # names and target/noarch records count; provides/virtual names do not.
    awk -v wanted="$name" -v arch="$expected_arch" '
        BEGIN { RS=""; FS="\n" }
        {
            n=v=a=""; np=nv=na=0
            for (i=1; i<=NF; i++) {
                if (substr($i,1,2)=="P:") { n=substr($i,3); np++ }
                if (substr($i,1,2)=="V:") { v=substr($i,3); nv++ }
                if (substr($i,1,2)=="A:") { a=substr($i,3); na++ }
            }
            if (n==wanted) {
                if (np!=1 || nv!=1 || na!=1 || v=="" || (a!=arch && a!="noarch")) exit 1
                print v
            }
        }
    ' "$tmp/index.1" > "$tmp/versions" || exit 16
    best=
    while IFS= read -r candidate; do
        apk version -c "$candidate" >/dev/null || exit 17
        order=$(apk version -t "$candidate" "$installed") || exit 18
        case "$order" in '<') continue ;; '='|'>') ;; *) exit 18 ;; esac
        if [ -n "$best" ]; then
            order=$(apk version -t "$candidate" "$best") || exit 18
            case "$order" in '<'|'=') continue ;; '>') ;; *) exit 18 ;; esac
        fi
        best=$candidate
    done < "$tmp/versions"
    if [ -z "$best" ]; then
        printf 'UNKNOWN\t\t%s\n' "$index_sha256"
        continue
    fi
    order=$(apk version -t "$best" "$fixed") || exit 19
    case "$order" in
        '<') printf 'UPSTREAM_PENDING\t%s\t%s\n' "$best" "$index_sha256" ;;
        '='|'>') printf 'FIX_AVAILABLE\t%s\t%s\n' "$best" "$index_sha256" ;;
        *) exit 19 ;;
    esac
done
'''


_NATIVE = r'''
case "$(cat /etc/alpine-release)" in "$series"|"$series".*) ;; *) exit 10 ;; esac
[ "$(apk --print-arch)" = "$expected_arch" ] || exit 11
update_index() { apk "$@"; }
'''

# The read-only watcher runs on one x86 runner. Fetch metadata with the target
# architecture's Alpine keys. Never install or execute target packages here.
_MONITOR = r'''
update_index() {
    apk --arch "$expected_arch" --keys-dir "/usr/share/apk/keys/$expected_arch" "$@"
}
'''


def monitor_supply(trusted_image, alpine, arch, requests):
    """Advisory supply only. Native qualification must use check_supply."""
    return _lookup(trusted_image, alpine, arch, requests, 'amd64', _MONITOR)


def check_supply(trusted_image, alpine, arch, requests):
    """Return one supply decision per (package, installed, fixed) request.

    Docker may pull the retained digest. An inaccessible, incomplete or
    unverifiable source is an error, never evidence that a fix is pending.
    """
    return _lookup(trusted_image, alpine, arch, requests, arch, _NATIVE)


def _lookup(trusted_image, alpine, arch, requests, runner, setup):
    if not isinstance(trusted_image, str) or not IMAGE.fullmatch(trusted_image):
        raise ValueError("invalid retained baseline image")
    if not isinstance(alpine, str) or alpine not in SUPPORTED_UNTIL or date.today() >= SUPPORTED_UNTIL[alpine]:
        raise ValueError("unsupported or expired Alpine series")
    arches = {"amd64": "x86_64", "arm64": "aarch64"}
    if not isinstance(arch, str) or arch not in arches:
        raise ValueError("unsupported architecture")
    if not isinstance(requests, list):
        raise ValueError("requests must be a list")
    args = []
    for request in requests:
        if not isinstance(request, tuple) or len(request) != 3:
            raise ValueError("invalid package request")
        name, installed, fixed = request
        if (not isinstance(name, str) or not NAME.fullmatch(name)
                or not isinstance(installed, str) or not VERSION.fullmatch(installed)
                or not isinstance(fixed, str) or not VERSION.fullmatch(fixed)):
            raise ValueError("invalid package name or version")
        args.extend(request)
    if not args:
        return []
    command = ["docker", "run", "--rm", "--platform", "linux/" + runner,
               "--entrypoint", "sh", trusted_image, "-c", _HEADER + setup + _LOOKUP, "supply",
               alpine, arches[arch], *args]
    try:
        result = subprocess.run(command, check=True, text=True, capture_output=True, timeout=120)
    except (OSError, subprocess.SubprocessError) as exc:
        raise ValueError("unable to verify Alpine package supply") from exc
    rows = result.stdout.splitlines()
    if len(rows) != len(requests):
        raise ValueError("incomplete Alpine package supply result")
    decisions = []
    for row in rows:
        parts = row.split("\t")
        if len(parts) != 3 or parts[0] not in ("UPSTREAM_PENDING", "FIX_AVAILABLE", "UNKNOWN"):
            raise ValueError("invalid Alpine package supply result")
        status, available, index_sha256 = parts
        if (status == "UNKNOWN" and available) or (status != "UNKNOWN" and not VERSION.fullmatch(available)):
            raise ValueError("invalid available package version")
        if not re.fullmatch(r"[a-f0-9]{64}", index_sha256):
            raise ValueError("invalid Alpine index digest")
        decisions.append({"status": status, "available": available, "index_sha256": index_sha256})
    return decisions
