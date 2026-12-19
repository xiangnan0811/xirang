# Retained bases and complete APK inputs are pinned by deploy/build-inputs/lock.json.
FROM docker.io/linnea7171/xirang@sha256:d6a12939babbd8b3366d5b08bd54d24ed08a61e6119d98c56c90e36c6abc3357 AS cgo-builder-inputs
FROM docker.io/linnea7171/xirang@sha256:60018dbb33bcbdfaa6889a29deb6142fa1973f85182cdd30ab16ff475dfc98a8 AS clamav-builder-inputs
FROM docker.io/linnea7171/xirang@sha256:f439a8dd9b63910c8e79254cd60781a6e266fbbd105c698771289681d551ebd9 AS supercronic-builder-inputs
FROM docker.io/linnea7171/xirang@sha256:0c652067ba0af220c50e269ebd2db3d380c0afe94bf8bda0263b06cd452bdfd0 AS core-runtime-inputs
FROM docker.io/linnea7171/xirang@sha256:0bbae070fe99776637bb0297dabc2c5e01b07d968cb543c5595a0da6f85de2d2 AS worker-runtime-inputs

# The signed CVD archives are architecture-independent. Only the archive
# files are consumed from this vendor image, including on arm64 builds. CI and
# release may override this named stage with one verified, immutable amd64 image.
FROM --platform=linux/amd64 docker.io/clamav/clamav@sha256:da28621f5977713cba8a53d0e06e7dd53320a06fa9532d9c780c888a2b673eb1 AS scanner-definitions

FROM docker.io/linnea7171/xirang@sha256:3e4c9ad8b3fd601ce93e5a8f7a77a639efe8d7d36846846c5179f89175f89d86 AS web-builder

WORKDIR /app/web
COPY web/package.json web/package-lock.json ./
COPY web/dependency-patches/ ./dependency-patches/
RUN npm ci

COPY web/ ./
RUN npm run check:dependency-patches
RUN npm run build

FROM docker.io/linnea7171/xirang@sha256:a9170311b242da49b47c49bb92271436e180db03ce3d14c606a3226092e7291b AS backend-builder

WORKDIR /app/backend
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
    CGO_ENABLED=1 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/xirang ./cmd/server; \
    CGO_ENABLED=1 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/xirang-recover-admin ./cmd/recover-admin; \
    CGO_ENABLED=1 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/xirang-recover-account ./cmd/recover-account; \
    CGO_ENABLED=1 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/xirang-rsync-confined ./cmd/rsync-confined; \
    CGO_ENABLED=1 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/xirang-cron-db-backup ./cmd/cron-db-backup; \
    CGO_ENABLED=1 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/asset-worker ./cmd/asset-worker; \
    CGO_ENABLED=1 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/asset-tool-sandbox ./cmd/asset-tool-sandbox; \
    CGO_ENABLED=1 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/asset-bundle-build ./cmd/asset-bundle-build; \
    CGO_ENABLED=1 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/xirang-bundled-worker-supervisor ./cmd/xirang-bundled-worker-supervisor; \
    CGO_ENABLED=0 GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -ldflags='-s -w' -o /out/xirang-bundled-worker-launcher ./cmd/xirang-bundled-worker-supervisor/launcher; \
    mkdir -p /out/recovery-target; \
    for arch in amd64 arm64; do \
      CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags='-s -w' -o "/out/recovery-target/$arch" ./cmd/recovery-target; \
    done

RUN --network=none \
    --mount=type=bind,source=deploy/allinone/bundled-office-bridge.c,target=/office-bridge.c \
    cc -std=c11 -O2 -Wall -Wextra -Werror -fPIC -shared \
      -o /out/bundled-office-bridge.so /office-bridge.c -ldl

# 自行使用与后端一致的 Go 工具链编译 supercronic，避免官方预编译二进制带入过期 stdlib 的 HIGH CVE，
# 并支持 linux/amd64 与 linux/arm64 交叉编译。
FROM docker.io/linnea7171/xirang@sha256:a9170311b242da49b47c49bb92271436e180db03ce3d14c606a3226092e7291b AS supercronic-builder
ARG TARGETOS
ARG TARGETARCH
ARG SUPERCRONIC_COMMIT=c14d35dd8bb0d34e984097d5613cef2eea4a675f
RUN --network=none --mount=from=supercronic-builder-inputs,source=/inputs,target=/build-inputs \
    case "$TARGETARCH" in \
      amd64) set -- busybox-binsh=1.37.0-r35 busybox=1.37.0-r35 git=2.54.1-r0 libcrypto3=3.5.10-r0 libssl3=3.5.10-r0 musl-utils=1.2.6-r3 musl=1.2.6-r3 ssl_client=1.37.0-r35 zlib=1.4-r0 ;; \
      arm64) set -- busybox-binsh=1.37.0-r32 busybox=1.37.0-r32 git=2.54.1-r0 libcrypto3=3.5.10-r0 libssl3=3.5.10-r0 musl-utils=1.2.6-r3 musl=1.2.6-r3 ssl_client=1.37.0-r32 zlib=1.4-r0 ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    sh /build-inputs/install.sh supercronic-builder "$TARGETARCH" -- "$@"
RUN set -eux; \
    git init /src; \
    git -C /src remote add origin https://github.com/aptible/supercronic.git; \
    git -C /src fetch --depth 1 origin "${SUPERCRONIC_COMMIT}"; \
    git -C /src checkout --detach FETCH_HEAD; \
    CGO_ENABLED=0 GOOS="${TARGETOS:-linux}" GOARCH="${TARGETARCH:-amd64}" \
        go -C /src build -trimpath -ldflags='-s -w' -o /out/supercronic

# Build the bundled scanner from verified source and the retained native APK transaction.
FROM docker.io/linnea7171/xirang@sha256:f918df6f5dc296d250d2f59bfb8a40ec16933df94c6894a91085f4ad7added8d AS clamav-native
ARG TARGETARCH
RUN --network=none --mount=from=clamav-builder-inputs,source=/inputs,target=/build-inputs \
    case "$TARGETARCH" in \
      amd64) set -- build-base=0.5-r3 busybox-binsh=1.37.0-r34 busybox=1.37.0-r34 bzip2-dev=1.0.8-r6 cargo=1.91.1-r2 cmake=4.1.3-r0 curl-dev=8.23.0-r0 json-c-dev=0.18-r1 libmspack-dev=0.11_alpha-r1 libxml2-dev=2.13.9-r2 linux-headers=6.16.12-r0 musl-dev=1.2.5-r24 musl-fts-dev=1.2.7-r7 musl-utils=1.2.5-r24 musl=1.2.5-r24 openssl-dev=3.5.10-r0 pcre2-dev=10.49-r0 samurai=1.2-r7 ssl_client=1.37.0-r34 zlib-dev=1.4-r0 ;; \
      arm64) set -- build-base=0.5-r3 busybox-binsh=1.37.0-r31 busybox=1.37.0-r31 bzip2-dev=1.0.8-r6 cargo=1.91.1-r2 cmake=4.1.3-r0 curl-dev=8.23.0-r0 json-c-dev=0.18-r1 libmspack-dev=0.11_alpha-r1 libxml2-dev=2.13.9-r2 linux-headers=6.16.12-r0 musl-dev=1.2.5-r24 musl-fts-dev=1.2.7-r7 musl-utils=1.2.5-r24 musl=1.2.5-r24 openssl-dev=3.5.10-r0 pcre2-dev=10.49-r0 samurai=1.2-r7 ssl_client=1.37.0-r31 zlib-dev=1.4-r0 ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    sh /build-inputs/install.sh clamav-builder "$TARGETARCH" -- "$@"
COPY deploy/worker/clamav/ /clamav-adapter/
RUN --network=none --mount=from=clamav-builder-inputs,source=/inputs/source,target=/source \
    CARGO_BUILD_JOBS=4 sh /clamav-adapter/build-native.sh /source/clamav-1.4.4.tar.gz /clamav-native

FROM docker.io/linnea7171/xirang@sha256:c8faeaa02d9794e17ce55d4fd646b89614c71cc1eafb4e187dc3d3ce8dd759e9
ARG TARGETARCH

# Replay the complete verified APK transaction from retained build inputs.
# The explicit roots must match deploy/build-inputs/lock.json exactly.
# Security-fixed transitive libraries remain direct pins.
# PostgreSQL client utilities provide pg_dump/pg_restore for DB_TYPE=postgres.
RUN --network=none --mount=from=core-runtime-inputs,source=/inputs,target=/build-inputs \
    case "$TARGETARCH" in \
      amd64) set -- bash=5.3.3-r1 brotli-libs=1.2.1-r0 busybox-binsh=1.37.0-r34 busybox=1.37.0-r34 c-ares=1.34.9-r0 curl=8.23.0-r0 libcrypto3=3.5.10-r0 libexpat=2.11.0-r0 libssl3=3.5.10-r0 libuuid=2.41.6-r1 libxml2=2.13.9-r2 libxslt=1.1.43-r4 mount=2.41.6-r1 musl-utils=1.2.5-r24 musl=1.2.5-r24 nghttp2-libs=1.69.0-r0 openssh-client-default=10.2_p1-r2 pcre2=10.49-r0 postgresql18-client=18.7-r0 rsync=3.5.2-r1 sqlite=3.54.1-r1 ssl_client=1.37.0-r34 tiff=4.7.2-r0 tzdata=2026f-r0 util-linux-misc=2.41.6-r1 zlib=1.4-r0 ;; \
      arm64) set -- bash=5.3.3-r1 brotli-libs=1.2.1-r0 busybox-binsh=1.37.0-r31 busybox=1.37.0-r31 c-ares=1.34.9-r0 curl=8.23.0-r0 libcrypto3=3.5.10-r0 libexpat=2.11.0-r0 libssl3=3.5.10-r0 libuuid=2.41.6-r1 libxml2=2.13.9-r2 libxslt=1.1.43-r4 mount=2.41.6-r1 musl-utils=1.2.5-r24 musl=1.2.5-r24 nghttp2-libs=1.69.0-r0 openssh-client-default=10.2_p1-r2 pcre2=10.49-r0 postgresql18-client=18.7-r0 rsync=3.5.2-r1 sqlite=3.53.4-r0 ssl_client=1.37.0-r31 tiff=4.7.2-r0 tzdata=2026f-r0 util-linux-misc=2.41.6-r1 zlib=1.4-r0 ;; \
      *) echo "unsupported TARGETARCH: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    sh /build-inputs/install.sh core-runtime "$TARGETARCH" -- "$@"

# Extend the verified Core inventory with the retained Worker APK transaction.
RUN --network=none --mount=from=core-runtime-inputs,source=/inputs,target=/core-inputs \
    --mount=from=worker-runtime-inputs,source=/inputs,target=/worker-inputs \
    --mount=type=bind,source=scripts/install-bundled-worker-inputs.sh,target=/tmp/install-bundled-worker-inputs.sh \
    sh /tmp/install-bundled-worker-inputs.sh "$TARGETARCH" /core-inputs /worker-inputs

COPY --from=clamav-native --chmod=0755 /clamav-native/build/clamscan/clamscan /usr/bin/clamscan
COPY --from=clamav-native --chmod=0644 /clamav-native/build/libclamav/libclamav.so.12.0.3 /usr/lib/libclamav.so.12.0.3
COPY --from=clamav-native --chmod=0644 /clamav-native/build/libclamunrar/libclamunrar.so.12.0.3 /usr/lib/libclamunrar.so.12.0.3
COPY --from=clamav-native --chmod=0644 /clamav-native/build/libclamunrar_iface/libclamunrar_iface.so.12.0.3 /usr/lib/libclamunrar_iface.so.12.0.3
COPY --from=clamav-native /clamav-native/clamav-1.4.4/COPYING/ /usr/share/licenses/xirang-clamav/
COPY --from=clamav-native /clamav-native/clamav-1.4.4/COPYING.txt /usr/share/licenses/xirang-clamav/COPYING.txt
COPY --from=clamav-native /clamav-native/clamav-1.4.4/libclamunrar/license.txt /usr/share/licenses/xirang-clamav/UnRAR-license.txt
RUN --network=none ln -sfn libclamav.so.12.0.3 /usr/lib/libclamav.so.12 && \
    ln -sfn libclamunrar.so.12.0.3 /usr/lib/libclamunrar.so.12 && \
    ln -sfn libclamunrar_iface.so.12.0.3 /usr/lib/libclamunrar_iface.so.12

COPY --from=supercronic-builder /out/supercronic /usr/local/bin/supercronic
RUN chmod +x /usr/local/bin/supercronic

# 创建非 root 用户
RUN addgroup -S -g 10000 xirang && adduser -S -u 10000 -G xirang -h /home/xirang -s /sbin/nologin xirang

# 配置 nginx 以非 root 运行：PID 文件和临时目录
RUN sed -i -e 's|/var/run/nginx.pid|/tmp/nginx.pid|g' -e 's| /run/nginx.pid| /tmp/nginx.pid|g' /etc/nginx/nginx.conf && \
    mkdir -p /tmp/client_temp /tmp/proxy_temp /tmp/fastcgi_temp /tmp/uwsgi_temp /tmp/scgi_temp && \
    chown -R xirang:xirang /var/cache/nginx /var/log/nginx /etc/nginx/conf.d /tmp/*_temp && \
    chmod -R 755 /var/cache/nginx /var/log/nginx

COPY --from=web-builder /app/web/dist /usr/share/nginx/html
COPY --from=backend-builder /out/xirang /usr/local/bin/xirang
COPY --from=backend-builder /out/xirang-recover-admin /usr/local/bin/xirang-recover-admin
COPY --from=backend-builder /out/xirang-recover-account /usr/local/bin/xirang-recover-account
COPY --from=backend-builder /out/xirang-rsync-confined /usr/local/bin/xirang-rsync-confined
COPY --from=backend-builder /out/xirang-cron-db-backup /usr/local/bin/xirang-cron-db-backup
COPY --from=backend-builder /out/asset-worker /usr/local/bin/asset-worker
COPY --from=backend-builder /out/asset-tool-sandbox /usr/local/bin/asset-tool-sandbox
COPY --from=backend-builder /out/xirang-bundled-worker-supervisor /usr/local/bin/xirang-bundled-worker-supervisor
COPY --from=backend-builder /out/xirang-bundled-worker-launcher /usr/local/libexec/xirang/bundled-worker-launcher
COPY --from=backend-builder /out/recovery-target/ /usr/local/libexec/xirang/recovery-target/
COPY --from=backend-builder --chmod=0444 /out/bundled-office-bridge.so /usr/libexec/xirang-office-bridge.so
COPY --chmod=0444 deploy/allinone/bundled-office-to-pdf.py /usr/libexec/xirang-office-to-pdf.py
COPY deploy/nginx/templates/default.conf.template /etc/nginx/templates/default.conf.template
COPY deploy/allinone/entrypoint.sh /entrypoint.sh
COPY scripts/backup-db.sh /usr/local/bin/backup-db.sh
COPY deploy/allinone/xirang-backup.cron /etc/supercronic/xirang-backup

RUN chmod +x /usr/local/bin/backup-db.sh /entrypoint.sh /usr/local/bin/xirang-rsync-confined /usr/local/bin/xirang-cron-db-backup && \
    mkdir -p /data /backup/db /logs /var/cache/xirang/asset-content /etc/supercronic && \
    chown -R xirang:xirang /data /backup /logs /var/cache/xirang /usr/share/nginx/html /etc/supercronic /etc/nginx/templates

RUN --network=none \
    --mount=from=backend-builder,source=/out/asset-bundle-build,target=/run/xirang-build/asset-bundle-build \
    --mount=from=scanner-definitions,source=/var/lib/clamav,target=/run/xirang-build/cvd \
    mkdir -p /usr/local/share/xirang && \
    /run/xirang-build/asset-bundle-build --cvd-dir /run/xirang-build/cvd

# 后端监听 3000（容器内部），nginx 监听 10761 对外提供服务
ENV SERVER_ADDR=:3000
ENV DB_TYPE=sqlite
ENV SQLITE_PATH=/data/xirang.db
ENV BACKUP_ASSETS_RECOVERY_ENABLED=true
ENV BACKUP_ASSETS_EXPORT_ENABLED=true
ENV CRON_DB_BACKUP_DIR=/backup/db
# cron 作业状态记录持久化在备份卷中，与产物清理范围分离
ENV CRON_DB_BACKUP_STATE_DIR=/backup/.cron-db-state
# known_hosts 默认存放在持久化卷，容器重启不丢失
ENV SSH_KNOWN_HOSTS_PATH=/data/.ssh/known_hosts
ENV LOG_FILE=/logs/xirang.log
ENV LOG_FILE_ROTATION=auto
# 默认时区：避免容器落入 UTC 导致备份/日志时间戳与运维偏差；运行时可通过 -e TZ= 覆盖
ENV TZ=Asia/Shanghai

VOLUME ["/data", "/backup", "/logs"]
EXPOSE 10761

# 镜像层健康检查兜底（compose 已配 readiness healthcheck，此处保证裸 docker run 也能监控）
HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
    CMD curl -fsS http://127.0.0.1:10761/readyz || exit 1

# 不设置 USER，由 entrypoint 在修复 bind mount 权限后切换用户
ENTRYPOINT ["/entrypoint.sh"]
