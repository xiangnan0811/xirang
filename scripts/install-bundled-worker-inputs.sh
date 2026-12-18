#!/bin/sh
# Extend an already replayed Core transaction with the retained Worker APKs.
set -eu
export LC_ALL=C

fail() { printf 'Bundled APK input verification failed: %s\n' "$*" >&2; exit 1; }
[ "$#" -eq 3 ] || fail 'target architecture and Core and Worker input directories are required'
arch=$1
core=$2
worker=$3
case "$arch" in amd64) alpine_arch=x86_64 ;; arm64) alpine_arch=aarch64 ;; *) fail 'unsupported target architecture' ;; esac
[ "$(apk --print-arch)" = "$alpine_arch" ] || fail 'native APK architecture mismatch'
for input in "$core" "$worker"; do
    [ "$(cat "$input/platform.txt")" = "linux/$arch" ] || fail 'input platform mismatch'
    [ "$(cat "$input/alpine-arch.txt")" = "$alpine_arch" ] || fail 'declared APK architecture mismatch'
    [ "$(apk --version)" = "$(cat "$input/apk-tools.txt")" ] || fail 'apk-tools identity mismatch'
    (cd "$input" && sha256sum -c files.sha256) || fail 'input bytes mismatch'
done
[ "$(cat "$core/role.txt")" = core-runtime ] || fail 'Core input role mismatch'
[ "$(cat "$worker/role.txt")" = worker-runtime ] || fail 'Worker input role mismatch'

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT HUP INT TERM
sh "$core/install.sh" --inventory >"$tmp/before.unsorted"
sort "$tmp/before.unsorted" >"$tmp/before.tsv"
cmp -s "$tmp/before.tsv" "$core/installed.tsv" || fail 'Core installed inventory mismatch'

[ -z "$(find "$worker/apks" -mindepth 1 ! -type f -print -quit)" ] || fail 'non-regular Worker package input'
find "$worker/apks" -mindepth 1 -maxdepth 1 -type f -exec basename {} \; | sort >"$tmp/apks.files"
cmp -s "$tmp/apks.files" "$worker/apks.files" || fail 'missing or additional Worker APK'
set --
while IFS= read -r file; do
    case "$file" in ''|*[!a-zA-Z0-9+_.-]*|.*) fail 'invalid Worker APK filename' ;; esac
    set -- "$@" "$worker/apks/$file"
done <"$worker/apks.files"
[ "$#" -gt 0 ] || fail 'empty Worker APK transaction'
apk --no-network verify "$@" || fail 'Alpine package signature verification'

# Each archived APK's exact name/version is resolved against the signed-input
# snapshot's installed inventory, including its native or noarch identity.
awk -F '\t' '
    FILENAME==ARGV[1] { files[$0]=1; count++; next }
    { file=$1 "-" $2 ".apk"; if (file in files) { print; matched++ } }
    END { if (matched!=count) exit 1 }
' "$worker/apks.files" "$worker/installed.tsv" >"$tmp/worker-installed.tsv" || fail 'Worker APK inventory mismatch'
# apk keeps an already installed package at the same version, including its
# recorded architecture, even if the retained Worker APK has a noarch identity.
awk -F '\t' -v versions="$tmp/versions.tsv" '
    BEGIN { OFS="\t" }
    FILENAME==ARGV[1] { core[$1]=$0; version[$1]=$2; next }
    { if ($1 in core) { print $1, version[$1], $2 > versions; if (version[$1]==$2) next } core[$1]=$0 }
    END { for (name in core) print core[name] }
' "$core/installed.tsv" "$tmp/worker-installed.tsv" | sort >"$tmp/expected.tsv"
if [ -f "$tmp/versions.tsv" ]; then
    tab=$(printf '\t')
    while IFS="$tab" read -r name old new; do
        order=$(apk version -t "$old" "$new") || fail "cannot compare versions for $name"
        case "$order" in '<'|'=') ;; '>') fail "Worker APK would downgrade $name" ;; *) fail "invalid version comparison for $name" ;; esac
    done <"$tmp/versions.tsv"
fi
apk --no-network --no-cache --repositories-file /dev/null add "$@"
sh "$core/install.sh" --inventory >"$tmp/installed.unsorted"
sort "$tmp/installed.unsorted" >"$tmp/installed.tsv"
cmp -s "$tmp/installed.tsv" "$tmp/expected.tsv" || fail 'combined installed package inventory mismatch'
# A root supplied by the standalone Worker base has no archived APK to
# install over Core. It must still be present at the exact native version.
awk -F '\t' '
    FILENAME==ARGV[1] { installed[$1 "=" $2]=1; next }
    { if (!($0 in installed)) { print "missing Worker root: " $0 > "/dev/stderr"; exit 1 } roots++ }
    END { if (!roots) exit 1 }
' "$tmp/installed.tsv" "$worker/roots.txt" || fail 'combined inventory does not satisfy Worker roots'
