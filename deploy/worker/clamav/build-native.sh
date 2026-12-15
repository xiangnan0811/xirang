#!/bin/sh
set -eu

# ClamAV's release tarball includes its locked, vendored Rust dependencies.
# Source: https://www.clamav.net/downloads/production/clamav-1.4.4.tar.gz
# Alpine 3.23 vendor patches and their upstream checksums are in:
# https://github.com/alpinelinux/aports/blob/eba845f35859c4d78b1b36eadee3ffa8427638cf/community/clamav/APKBUILD

if [ "$#" -ne 2 ]; then
    echo "usage: $0 <clamav-1.4.4.tar.gz> <new-work-directory>" >&2
    exit 2
fi

source_archive=$1
work_directory=$2
adapter_directory=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
fts_patch="$adapter_directory/alpine-link-fts.patch"
config_patch="$adapter_directory/alpine-clamd-freshclam-conf.patch"

printf '%s  %s\n' \
    1f3c2401af7b388a13ffed7e6f72b5e70f1bed7c82c34c218379d0ee45595616 "$source_archive" \
    45f759027202406d12c20e99639a0ed983a090156f922942157c15db16256413 "$fts_patch" \
    3afe37627e1ea2b7a09bd942cb160bfd440ebe9b28e8b61739af4fb7be672911 "$config_patch" | sha256sum -c -

mkdir "$work_directory"
work_directory=$(CDPATH= cd -- "$work_directory" && pwd)
mkdir "$work_directory/tmp" "$work_directory/cargo"
export TMPDIR="$work_directory/tmp"
export CARGO_HOME="$work_directory/cargo"
export CARGO_NET_OFFLINE=true

tar -xzf "$source_archive" -C "$work_directory"
source_directory="$work_directory/clamav-1.4.4"
for patch_file in \
    "$fts_patch" \
    "$config_patch" \
    "$adapter_directory/0001-anonymous-gzip-tar-zip.patch" \
    "$adapter_directory/0002-anonymous-compressed-streams-7z.patch" \
    "$adapter_directory/0002a-anonymous-scan-incomplete.patch" \
    "$adapter_directory/0002ab-concatenated-streams.patch" \
    "$adapter_directory/0003-anonymous-cab-chm.patch" \
    "$adapter_directory/0004-anonymous-rar-egg-arj.patch" \
    "$adapter_directory/0005-anonymous-disk-images.patch" \
    "$adapter_directory/0006-anonymous-document-objects.patch" \
    "$adapter_directory/0007-anonymous-mail-objects.patch" \
    "$adapter_directory/0008-anonymous-unpackers.patch" \
    "$adapter_directory/0008a-anonymous-executable-extractors.patch" \
    "$adapter_directory/0008b-anonymous-html-normalization.patch" \
    "$adapter_directory/0009-embedded-arj-header-probe.patch"; do
    patch --fuzz=0 -d "$source_directory" -p1 < "$patch_file"
done

cmake -S "$source_directory" -B "$work_directory/build" -G Ninja \
    -DCMAKE_BUILD_TYPE=Release \
    -DCMAKE_INSTALL_PREFIX=/usr \
    -DCMAKE_INSTALL_LIBDIR=/usr/lib \
    -DCMAKE_SKIP_INSTALL_RPATH=ON \
    -DCMAKE_SKIP_RPATH=ON \
    -DAPP_CONFIG_DIRECTORY=/etc/clamav \
    -DDATABASE_DIRECTORY=/var/lib/clamav \
    -DENABLE_SYSTEMD=OFF \
    -DENABLE_TESTS=OFF \
    -DENABLE_CLAMONACC=OFF \
    -DENABLE_MILTER=OFF \
    -DENABLE_UNRAR=ON \
    -DENABLE_EXTERNAL_MSPACK=ON \
    -DENABLE_EXAMPLES=OFF \
    -DHAVE_SYSTEM_LFS_FTS=ON \
    -DENABLE_JSON_SHARED=ON \
    -DENABLE_MAN_PAGES=OFF \
    -DENABLE_STATIC_LIB=OFF
cmake --build "$work_directory/build" --target clamscan clamunrar_iface -j 4

for library in clamav clamunrar clamunrar_iface; do
    file="$work_directory/build/lib$library/lib$library.so.12.0.3"
    test -f "$file"
    readelf -d "$file" | grep -F "Library soname: [lib$library.so.12]" >/dev/null
    if readelf -d "$file" | grep -E '[(](RPATH|RUNPATH)[)]' >/dev/null; then
        echo "unexpected build path in lib$library" >&2
        exit 1
    fi
done
LD_LIBRARY_PATH="$work_directory/build/libclamunrar:$work_directory/build/libclamunrar_iface:$work_directory/build/libclamav"
export LD_LIBRARY_PATH
ldd "$work_directory/build/libclamav/libclamav.so.12.0.3"
ldd "$work_directory/build/libclamunrar_iface/libclamunrar_iface.so.12.0.3"
