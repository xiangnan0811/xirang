#!/bin/sh
set -eu

# Linux uptime includes suspend time and cannot jump with wall-clock corrections.
uptime_seconds() {
  read -r uptime _ < /proc/uptime
  echo "${uptime%%.*}"
}
entry_started=$(uptime_seconds)

NGINX_PID=""
XIRANG_PID=""
CRON_PID=""

cleanup() {
  [ -n "${NGINX_PID}" ] && kill -TERM "${NGINX_PID}" 2>/dev/null || true
  [ -n "${XIRANG_PID}" ] && kill -TERM "${XIRANG_PID}" 2>/dev/null || true
  [ -n "${CRON_PID}" ] && kill -TERM "${CRON_PID}" 2>/dev/null || true
  wait ${NGINX_PID:-} ${XIRANG_PID:-} ${CRON_PID:-} 2>/dev/null || true
}

is_running() {
  [ -n "${1:-}" ] && kill -0 "${1}" 2>/dev/null
}

is_root() {
  [ "$(id -u)" -eq 0 ]
}

init_cron_backup() {
  if is_root; then
    if ! su -s /bin/sh xirang -c 'exec /usr/local/bin/xirang-cron-db-backup init' >/dev/null 2>&1; then
      echo "==> cron backup state initialization failed; continuing startup" >&2
    fi
  else
    if ! /usr/local/bin/xirang-cron-db-backup init >/dev/null 2>&1; then
      echo "==> cron backup state initialization failed; continuing startup" >&2
    fi
  fi
}

start_supercronic() {
  if is_root; then
    su -s /bin/sh xirang -c 'exec supercronic /etc/supercronic/xirang-backup' &
  else
    supercronic /etc/supercronic/xirang-backup &
  fi
  CRON_PID=$!
}

start_backend() {
  if is_root && [ -x /usr/local/bin/xirang-bundled-worker-supervisor ]; then
    /usr/local/bin/xirang-bundled-worker-supervisor &
  elif is_root; then
    su -s /bin/sh xirang -c 'exec /usr/local/bin/xirang' &
  else
    /usr/local/bin/xirang &
  fi
  XIRANG_PID=$!
}

asset_store_root() {
  legacy_root=$1
  bundled_root=$2
  if ! mount_options=$(awk -v root="$legacy_root" '$5 == root { print $6; exit }' /proc/self/mountinfo); then
    printf '%s\n' "$legacy_root"
    return
  fi
  if [ -z "$mount_options" ]; then
    printf '%s\n' "$bundled_root"
    return
  fi
  case "$mount_options" in
    rw|rw,*)
      if is_root && [ -d "$legacy_root" ] && [ ! -L "$legacy_root" ] &&
        entries=$(find "$legacy_root" -mindepth 1 -maxdepth 1 -print -quit) && [ -z "$entries" ]; then
        chown xirang:xirang "$legacy_root" && chmod 0700 "$legacy_root" || true
      fi
      ;;
  esac
  printf '%s\n' "$legacy_root"
}

case "${BACKUP_ASSETS_DERIVED_STORE_ROOT:-}" in
  *[![:space:]]*) ;;
  *) export BACKUP_ASSETS_DERIVED_STORE_ROOT=$(asset_store_root \
    /var/lib/xirang-asset-runtime/derived /data/.xirang-asset-runtime/derived) ;;
esac
case "${BACKUP_ASSETS_EXPORT_ROOT:-}" in
  *[![:space:]]*) ;;
  *) export BACKUP_ASSETS_EXPORT_ROOT=$(asset_store_root \
    /var/lib/xirang-asset-runtime/export /data/.xirang-asset-runtime/export) ;;
esac

# 修复 bind mount 目录权限（宿主机目录可能是 root 所有）
if is_root; then
  chown xirang:xirang /data 2>/dev/null || true
  find /data -mindepth 1 -maxdepth 1 ! -name .xirang-asset-runtime \
    -exec chown -hR xirang:xirang '{}' + 2>/dev/null || true
  chown -R xirang:xirang /backup /logs 2>/dev/null || true
fi
mkdir -p /backup/db /logs
if is_root; then
  chown xirang:xirang /backup/db /logs 2>/dev/null || true
fi

# 确保 known_hosts 目录存在于持久化卷中
mkdir -p /data/.ssh
if is_root; then
  chown xirang:xirang /data/.ssh
fi

# 以 xirang 用户启动 supercronic
init_cron_backup
start_supercronic

# 以 xirang 用户启动后端
backend_started=$(uptime_seconds)
echo "==> stage=mounts_and_cron elapsed_s=$((backend_started - entry_started))"
start_backend

trap cleanup EXIT
trap 'exit 143' TERM INT

# 等待后端就绪（后端监听在容器内部端口 3000）；/healthz 仅表示进程存活
wait_for_core() {
  attempts=0
  deadline=$((backend_started + 75))
  while :; do
    if ! is_running "${XIRANG_PID}"; then
      echo "==> 后端在就绪前提前退出，中止启动" >&2
      return 1
    fi
    if ! is_running "${CRON_PID}"; then
      echo "==> supercronic 在就绪前提前退出，中止启动" >&2
      return 1
    fi
    remaining=$((deadline - $(uptime_seconds)))
    if [ "$remaining" -le 0 ]; then
      echo "==> stage=core_ready result=timeout attempts=$attempts budget_s=75" >&2
      return 1
    fi
    probe_timeout=3
    if [ "$remaining" -lt 3 ]; then probe_timeout=$remaining; fi
    attempts=$((attempts + 1))
    if curl -fsS --max-time "$probe_timeout" http://127.0.0.1:3000/readyz >/dev/null 2>&1; then
      echo "==> stage=core_ready result=ready attempts=$attempts elapsed_s=$(($(uptime_seconds) - backend_started))"
      return 0
    fi
    if [ "$(uptime_seconds)" -lt "$deadline" ]; then sleep 1; fi
  done
}
wait_for_core

echo "==> 后端已就绪，启动 nginx"

# Optional CSP connect-src extras (space-separated origins) for external VITE_WS_URL builds.
# Default empty → same-origin only.
export CSP_CONNECT_SRC_EXTRA="${CSP_CONNECT_SRC_EXTRA:-}"

# 通过 nginx 官方 entrypoint 处理模板（envsubst）后启动
/docker-entrypoint.sh nginx -g 'daemon off;' &
NGINX_PID=$!

# 任一关键子进程退出都应终止容器，避免 nginx 独自对外提供 502。
while :; do
  if ! is_running "${XIRANG_PID}"; then
    echo "==> 后端进程已退出，停止容器" >&2
    exit 1
  fi
  if ! is_running "${CRON_PID}"; then
    echo "==> supercronic 已退出，停止容器" >&2
    exit 1
  fi
  if ! is_running "${NGINX_PID}"; then
    wait "${NGINX_PID}"
    exit $?
  fi
  sleep 1
done
