# Retained bases and complete APK inputs are pinned by deploy/build-inputs/lock.json.
FROM docker.io/linnea7171/xirang@sha256:d6a12939babbd8b3366d5b08bd54d24ed08a61e6119d98c56c90e36c6abc3357 AS cgo-builder-inputs
FROM docker.io/linnea7171/xirang@sha256:0bbae070fe99776637bb0297dabc2c5e01b07d968cb543c5595a0da6f85de2d2 AS worker-runtime-inputs

# Retained golang:1.27.5-alpine3.24 platform images; upstream identities are in the lock.
FROM docker.io/linnea7171/xirang@sha256:a9170311b242da49b47c49bb92271436e180db03ce3d14c606a3226092e7291b AS worker-builder

WORKDIR /src/backend
ARG TARGETOS
ARG TARGETARCH

COPY backend/go.mod backend/go.sum ./
RUN --network=none --mount=from=cgo-builder-inputs,source=/inputs,target=/build-inputs \
    case "$TARGETARCH" in \
      amd64) set -- busybox-binsh=1.37.0-r35 busybox=1.37.0-r35 gcc=15.2.0-r5 libcrypto3=3.5.10-r0 libssl3=3.5.10-r0 musl-dev=1.2.6-r3 musl-utils=1.2.6-r3 musl=1.2.6-r3 ssl_client=1.37.0-r35 zlib=1.4-r0 ;; \
      arm64) set -- busybox-binsh=1.37.0-r32 busybox=1.37.0-r32 gcc=15.2.0-r5 libcrypto3=3.5.10-r0 libssl3=3.5.10-r0 musl-dev=1.2.6-r3 musl-utils=1.2.6-r3 musl=1.2.6-r3 ssl_client=1.37.0-r32 zlib=1.4-r0 ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    sh /build-inputs/install.sh cgo-builder "$TARGETARCH" -- "$@"
RUN go mod download

COPY backend/ ./
RUN set -eux; \
    target_os="${TARGETOS:-$(go env GOOS)}"; \
    target_arch="${TARGETARCH:-$(go env GOARCH)}"; \
    CGO_ENABLED=1 GOOS="$target_os" GOARCH="$target_arch" \
      go build -trimpath -ldflags='-s -w' -o /out/asset-worker ./cmd/asset-worker; \
    CGO_ENABLED=1 GOOS="$target_os" GOARCH="$target_arch" \
      go build -trimpath -ldflags='-s -w' -o /out/asset-tool-sandbox ./cmd/asset-tool-sandbox; \
    CGO_ENABLED=1 GOOS="$target_os" GOARCH="$target_arch" \
      go build -trimpath -ldflags='-s -w' -o /out/asset-worker-updater ./cmd/asset-worker-updater

# Retained alpine:3.23 platform images; upstream identities are in the lock.
FROM docker.io/linnea7171/xirang@sha256:f918df6f5dc296d250d2f59bfb8a40ec16933df94c6894a91085f4ad7added8d
ARG TARGETARCH

# Keep the complete APK transaction outside the final filesystem. Its retained
# manifest and explicit roots are checked before an offline installation.
RUN --network=none --mount=from=worker-runtime-inputs,source=/inputs,target=/build-inputs \
    case "$TARGETARCH" in \
      amd64) set -- bash=5.3.3-r1 busybox-binsh=1.37.0-r34 busybox=1.37.0-r34 clamav=1.4.4-r0 ffmpeg=8.0.1-r1 font-noto-cjk=0_git20220127-r1 font-noto=2026.11.01-r0 gzip=1.14-r3 libcrypto3=3.5.10-r0 libexpat=2.11.0-r0 libreoffice=25.8.1.1-r5 libssl3=3.5.10-r0 musl-utils=1.2.5-r24 musl=1.2.5-r24 poppler-utils=25.12.0-r0 python3=3.12.16-r0 ssl_client=1.37.0-r34 tesseract-ocr-data-chi_sim=5.5.1-r0 tesseract-ocr-data-eng=5.5.1-r0 tesseract-ocr=5.5.1-r0 vips-tools=8.17.3-r1 xz=5.8.5-r0 zlib=1.4-r0 zstd=1.6.0-r1 ;; \
      arm64) set -- bash=5.3.3-r1 busybox-binsh=1.37.0-r31 busybox=1.37.0-r31 clamav=1.4.4-r0 ffmpeg=8.0.1-r1 font-noto-cjk=0_git20220127-r1 font-noto=2026.11.01-r0 gzip=1.14-r3 libcrypto3=3.5.10-r0 libexpat=2.11.0-r0 libreoffice=25.8.1.1-r5 libssl3=3.5.10-r0 musl-utils=1.2.5-r24 musl=1.2.5-r24 poppler-utils=25.12.0-r0 python3=3.12.16-r0 ssl_client=1.37.0-r31 tesseract-ocr-data-chi_sim=5.5.1-r0 tesseract-ocr-data-eng=5.5.1-r0 tesseract-ocr=5.5.1-r0 vips-tools=8.17.3-r1 xz=5.8.5-r0 zlib=1.4-r0 zstd=1.6.0-r1 ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    sh /build-inputs/install.sh worker-runtime "$TARGETARCH" -- "$@"

RUN addgroup -S -g 10000 asset-worker && \
	    adduser -S -D -H -u 10000 -G asset-worker -s /sbin/nologin asset-worker && \
	    addgroup -S -g 10002 asset-updater && \
	    adduser -S -D -H -u 10002 -G asset-updater -s /sbin/nologin asset-updater && \
	    sed -i -E 's/^(clamav|asset-worker|asset-updater):([^:]*):[^:]*/\1:\2:/' /etc/shadow && \
	    chown 0:42 /etc/shadow && \
	    chmod 0640 /etc/shadow && \
	    test "$(stat -c '%a:%u:%g' /etc/shadow)" = "640:0:42" && \
	    test -z "$(awk -F: '$1 == "clamav" || $1 == "asset-worker" || $1 == "asset-updater" { if ($3 != "") print $1 }' /etc/shadow)" && \
	    mkdir -p /run/xirang/worker /run/xirang/asset-jobs /var/lib/xirang/asset-worker-bundles /var/lib/xirang/asset-worker-inbox && \
    touch /etc/ld.so.cache && \
    chown 10000:10000 /run/xirang/worker /run/xirang/asset-jobs && \
    chown 10002:10000 /var/lib/xirang/asset-worker-bundles && \
	    chmod 0700 /run/xirang/worker /run/xirang/asset-jobs && \
	    chmod 02750 /var/lib/xirang/asset-worker-bundles && \
	    chmod 0555 /var/lib/xirang/asset-worker-inbox && \
	    chmod 0444 /etc/ld.so.cache && \
	    chmod 0755 /etc/network/if-up.d/dad && \
	    rm -f /etc/crontabs/root /etc/shadow- /lib/apk/db/lock && \
	    rm -f /var/cache/fontconfig/*.cache-* /var/log/apk.log

COPY --from=worker-builder /out/asset-worker /usr/local/bin/asset-worker
COPY --from=worker-builder /out/asset-tool-sandbox /usr/local/bin/asset-tool-sandbox
COPY --from=worker-builder /out/asset-worker-updater /usr/local/bin/asset-worker-updater
COPY deploy/worker/entrypoint.sh /usr/local/bin/asset-worker-entrypoint

RUN chmod 0555 \
      /usr/local/bin/asset-worker \
      /usr/local/bin/asset-tool-sandbox \
      /usr/local/bin/asset-worker-updater \
      /usr/local/bin/asset-worker-entrypoint

RUN ! find / -xdev -type f -perm /022 -print -quit | grep -q . && \
	    mkdir -p /usr/local/share/xirang && \
    /usr/local/bin/asset-worker write-runtime-closure-manifest && \
    test "$(stat -c '%a:%u:%g' /usr/local/share/xirang/runtime-closure.v1.json)" = "444:0:0"

ENV HOME=/nonexistent
ENV LANG=C.UTF-8
ENV LC_ALL=C.UTF-8
ENV TZ=UTC

USER 10000:10000
ENTRYPOINT ["/usr/local/bin/asset-worker-entrypoint"]
CMD ["worker"]
