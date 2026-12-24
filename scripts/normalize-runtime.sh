#!/bin/sh
# Build-only normalization for the two verified All-in-One APK transactions.
set -eu
export LC_ALL=C TZ=UTC

operation=${1:-}
# An alternate root permits isolated filesystem fixtures; image builds use /.
root=${2:-}
state="$root/tmp/xirang-normalize-runtime"
shadow="$root/etc/shadow"
epoch=200001010000.00

normalize_shadow() {
    # Only accounts created by this transaction, and still locked, may have
    # their password-change day cleared. Keep the shadow inode and its mode.
    awk -F: 'BEGIN { OFS=":" }
        FILENAME == ARGV[1] { before[$1]=1; next }
        !($1 in before) && ($2 ~ /^[!*]/) { $3="" }
        { print }
    ' "$state/accounts" "$shadow" > "$state/shadow"
    cat "$state/shadow" > "$shadow"
}

case "$operation" in
    tree)
        # This is an inert COPY of the installed filesystem, outside all live
        # container mounts. Include old and future timestamps and dangling links.
        [ -n "$root" ] && [ "$root" != / ] && [ -d "$root" ] || exit 1
        find "$root" -xdev -exec touch -h -t "$epoch" {} +
        ;;
    begin)
        mkdir "$state"
        cut -d: -f1 "$shadow" > "$state/accounts"
        ;;
    core|worker)
        normalize_shadow
        rm -f "$root/var/log/apk.log" "$root/etc/shadow-" "$root"/var/cache/fontconfig/*.cache-*
        if [ "$operation" = worker ]; then
            # Fontconfig embeds directory timestamps and rejects caches older
            # than their directories, including directories inherited from Core.
            for fonts in "$root/usr/share/fonts" "$root/usr/local/share/fonts"; do
                if [ -d "$fonts" ]; then
                    find "$fonts" -xdev -type d -exec touch -h -t "$epoch" {} +
                fi
            done
            if [ -n "$root" ]; then
                "$root/bin/fc-cache" -f -s
            else
                fc-cache -f -s
            fi
        fi
        rm -rf "$state"
        touch -h -t "$epoch" "$root/tmp"
        ;;
    user)
        # This call immediately follows creation of the known service user.
        mkdir "$state"
        awk -F: '$1 != "xirang" { print $1 }' "$shadow" > "$state/accounts"
        normalize_shadow
        rm -f "$root/etc/shadow-"
        for path in etc etc/passwd etc/passwd- etc/group etc/group- etc/shadow etc/gshadow etc/gshadow- home; do
            if [ -e "$root/$path" ] || [ -L "$root/$path" ]; then
                touch -h -t "$epoch" "$root/$path"
            fi
        done
        if [ -d "$root/home/xirang" ]; then
            find "$root/home/xirang" -xdev -exec touch -h -t "$epoch" {} +
        fi
        rm -rf "$state"
        touch -h -t "$epoch" "$root/tmp"
        ;;
    *) echo 'usage: normalize-runtime.sh begin|core|worker|user|tree [root]' >&2; exit 1 ;;
esac
