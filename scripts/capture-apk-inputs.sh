#!/bin/sh
# Runs only in a fresh native container of the exact upstream platform digest.
set -eu
export LC_ALL=C
missing_packages() {
    awk -F '\t' '
        FILENAME==ARGV[1] { before[$1]=$2; next }
        FILENAME==ARGV[2] { cached[$2 "=" $3]=1; next }
        { pin=$1 "=" $2; if (before[$1]!=$2 && !(pin in cached)) print pin }
    ' "$1" "$3" "$2"
}
if [ "${1:-}" = --missing-packages ]; then
    [ "$#" -eq 4 ] || exit 2
    missing_packages "$2" "$3" "$4"
    exit
fi
[ "$#" -gt 0 ] || exit 2
mkdir -p /output/apks /output/evidence/trusted-keys
apk --version > /output/apk-tools.txt
apk --print-arch > /output/alpine-arch.txt
printf '%s\n' "$@" | sort > /output/roots.txt
sh /input-install.sh --inventory > /output/before.unsorted
sort /output/before.unsorted > /output/before.tsv
rm /output/before.unsorted
if [ -f /etc/apk/repositories ]; then cp /etc/apk/repositories /output/evidence/repositories; fi
if [ -d /etc/apk/repositories.d ]; then cp -R /etc/apk/repositories.d /output/evidence/repositories.d; fi
# /etc keys shadow identically named /lib keys in apk-tools.
for dir in /lib/apk/keys /etc/apk/keys; do
    for key in "$dir"/*.pub; do
        [ ! -f "$key" ] || cp "$key" /output/evidence/trusted-keys/
    done
done
[ -n "$(find /output/evidence/trusted-keys -type f -print -quit)" ]
# apk index reads package metadata across supported APK formats. This temporary
# unsigned index is solely a metadata decoder, never an installation repository.
package_record() {
    apk index --no-warnings --output /tmp/input-metadata.tar.gz "$1" > /dev/null
    tar -xOf /tmp/input-metadata.tar.gz APKINDEX | awk '
        /^P:/ {name=substr($0,3); p++} /^V:/ {version=substr($0,3); v++} /^A:/ {arch=substr($0,3); a++}
        END { if (p!=1 || v!=1 || a!=1 || name=="" || version=="" || arch=="") exit 1;
              print name "\t" version "\t" arch }'
}
package_metadata() {
    : > /output/downloaded.tsv
    for file in /output/apks/*.apk; do
        [ -f "$file" ] || continue
        record=$(package_record "$file")
        printf '%s\t%s\n' "$(basename "$file")" "$record" >> /output/downloaded.tsv
    done
    rm -f /tmp/input-metadata.tar.gz
}

cache=/output/apks
offline=0
if [ -d /retained ]; then
    [ -d /retained/apks ] && [ -f /retained/solve.txt ] || {
        echo 'Retained APK capture requires apks/ and solve.txt' >&2; exit 1;
    }
    # Verify against the base's keys before the solver or an install can use
    # any retained bytes. The mount contains only the frozen transaction files.
    set --
    for file in /retained/apks/*.apk; do
        [ -f "$file" ] || continue
        set -- "$@" "$file"
    done
    if [ "$#" -gt 0 ]; then
        apk --no-network --keys-dir /output/evidence/trusted-keys verify "$@" || {
            echo 'Retained APK signature verification failed against base keys' >&2; exit 1;
        }
    fi
    while IFS= read -r pin; do
        [ -n "$pin" ] || { echo 'Empty retained solve pin' >&2; exit 1; }
        set -- "$@" "$pin"
    done < /retained/solve.txt
    [ "$#" -gt 0 ] || { echo 'Empty retained APK transaction; use full capture' >&2; exit 1; }
    if [ ! -s /retained/solve.txt ]; then
        offline=1
        apk --no-network --no-cache --repositories-file /dev/null add "$@" || {
            echo 'Frozen APK transaction cannot be installed offline; use full capture or update explicit pins' >&2; exit 1;
        }
    else
        # Keep the solver cache separate from retained bytes, so apk cannot
        # overwrite them and duplicate cache names can be reconciled safely.
        cache=/tmp/input-cache
        mkdir -p "$cache"
        rm -rf /etc/apk/cache
        ln -s "$cache" /etc/apk/cache
        apk --update-cache --cache-dir "$cache" add "$@" || {
            echo 'APK solver could not satisfy frozen packages and exact pins; update the conflicting pins explicitly or use full capture (no automatic unlock)' >&2; exit 1;
        }
    fi
    for file in /retained/apks/*.apk; do
        [ -f "$file" ] || continue
        cp "$file" /output/apks/
    done
    package_metadata
    if [ "$cache" != /output/apks ]; then
        for file in "$cache"/*.apk; do
            [ -f "$file" ] || continue
            record=$(package_record "$file")
            existing=$(awk -F '\t' -v record="$record" '$2 "\t" $3 "\t" $4 == record {print $1}' /output/downloaded.tsv)
            if [ -n "$existing" ]; then
                cmp -s "$file" "/output/apks/$existing" || {
                    echo "Cached APK differs from frozen package: $existing" >&2; exit 1;
                }
                rm "$file"
            else
                target=/output/apks/$(basename "$file")
                [ ! -e "$target" ] || { echo "APK cache filename collision: $target" >&2; exit 1; }
                mv "$file" "$target"
                printf '%s\t%s\n' "$(basename "$target")" "$record" >> /output/downloaded.tsv
            fi
        done
    fi
else
    rm -rf /etc/apk/cache
    ln -s /output/apks /etc/apk/cache
    apk --update-cache --cache-dir /output/apks add "$@"
fi
sh /input-install.sh --inventory > /output/installed.unsorted
sort /output/installed.unsorted > /output/installed.tsv
rm /output/installed.unsorted
if [ -d /retained ]; then
    awk -F '\t' 'FILENAME==ARGV[1] { installed[$1]=$2; next }
        { split($0, pin, "="); if (pin[2]=="" || installed[pin[1]]!=pin[2]) {
            print "Exact requested APK pin was not installed: " $0 > "/dev/stderr"; bad=1
        } } END { exit bad }' /output/installed.tsv /output/roots.txt /retained/solve.txt
fi
package_metadata
# apk can install metadata-only packages directly from its signed index without
# downloading their APK. Fetch every missing new/upgraded exact identity while
# the original verified indices are still present; do not refresh the indices.
missing_packages /output/before.tsv /output/installed.tsv /output/downloaded.tsv > /tmp/missing-input-packages
if [ "$offline" -eq 1 ] && [ -s /tmp/missing-input-packages ]; then
    echo 'Frozen offline transaction is missing installed APK bytes' >&2; exit 1
fi
mkdir -p /tmp/input-fetch
while IFS= read -r pin; do
    # apk-tools v3's nonrecursive query matches the full package field exactly;
    # the default name field does not correctly match name=version constraints.
    apk --cache-dir "$cache" fetch --match package --output /tmp/input-fetch "${pin%%=*}-${pin#*=}"
    set -- /tmp/input-fetch/*.apk
    [ "$#" -eq 1 ] && [ -f "$1" ] || { echo "Expected one APK for $pin" >&2; exit 1; }
    record=$(package_record "$1")
    actual=$(printf '%s\n' "$record" | awk -F '\t' '{print $1 "=" $2}')
    [ "$actual" = "$pin" ] || { echo "Fetched APK identity differs from $pin: $actual" >&2; exit 1; }
    target=/output/apks/$(basename "$1")
    [ ! -e "$target" ] || { echo "Fetched APK filename collision: $target" >&2; exit 1; }
    mv "$1" "$target"
done < /tmp/missing-input-packages
rm /tmp/missing-input-packages
set -- /output/apks/*.apk
[ -f "$1" ] || { echo 'APK transaction produced no package bytes' >&2; exit 1; }
apk --keys-dir /output/evidence/trusted-keys verify "$@"
package_metadata
missing_packages /output/before.tsv /output/installed.tsv /output/downloaded.tsv > /tmp/missing-input-packages
[ ! -s /tmp/missing-input-packages ] || { echo 'Exact installed APK is missing from capture' >&2; exit 1; }
rm /tmp/missing-input-packages
# Retain signed indices for audit, without making them an installation source.
for file in "$cache"/*; do
    [ -f "$file" ] || continue
    case "$file" in *.apk) ;; *) mv "$file" /output/evidence/ ;; esac
done
# The native runner owns its bind-mounted output after the root package install.
case "${INPUT_UID:-}:${INPUT_GID:-}" in *[!0-9:]*|:|:*) exit 2 ;; esac
[ -n "${INPUT_UID:-}" ] && [ -n "${INPUT_GID:-}" ]
chown -R "$INPUT_UID:$INPUT_GID" /output
