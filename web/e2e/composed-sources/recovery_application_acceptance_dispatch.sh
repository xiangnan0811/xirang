#!/usr/bin/env bash
set -euo pipefail
umask 077
root=$(cd "$(dirname "$0")/../../.." && pwd -P)
cd "$root"
[[ -S /run/docker.sock && ! -L /run/docker.sock && -d .tmp/agent && $(realpath .tmp/agent) == "$root/.tmp/agent" ]]
source web/e2e/composed-sources/recovery_application_acceptance_docker.sh
if [[ $# == 0 ]]; then
  work=$(mktemp -d "$root/.tmp/agent/recovery-dispatch.XXXXXXXX")
  export TMPDIR="$work" TMP="$work" TEMP="$work" GOPROXY=off GOTOOLCHAIN=local
  outer_cleanup() {
    local mode
    for mode in success conflict lost; do
      cleanup_acceptance_node "xr-dispatch-${work##*.}-$mode" || exit 1
    done
    rm -rf -- "$work"
  }
  trap outer_cleanup EXIT
  cd backend
  arch=$(go env GOARCH)
  CGO_ENABLED=0 go build -o "$work/$arch" ./cmd/recovery-target
  chmod 0555 "$work/$arch"
  export XR_DISPATCH_DIR="$work" XR_DISPATCH_ARCH="$arch"
  go test -count=1 -timeout=2m -v -run '^TestRecoveryApplicationAcceptanceDispatch$' \
    -tags=netgo,osusergo,sqlite_omit_load_extension \
    -ldflags='-linkmode external -extldflags -static -X xirang/backend/internal/backupasset/recoveryhelperartifact.artifactDir=/helpers' \
    -exec "$root/web/e2e/composed-sources/recovery_application_acceptance_dispatch.sh" ./internal/backupasset/recovery
  exit
fi
work=${XR_DISPATCH_DIR:?}
arch=${XR_DISPATCH_ARCH:?}
[[ $work == "$root"/.tmp/agent/recovery-dispatch.* && $(realpath "$work") == "$work" ]]
install -m 0555 "$1" "$work/test"
shift
image=ubuntu:24.04
sftp=/usr/lib/ssh/sftp-server
[[ -x $sftp ]] || sftp=/usr/lib/openssh/sftp-server
[[ -x $sftp ]]
status=0
for mode in success conflict lost; do
  name="xr-dispatch-${work##*.}-$mode"
  trap 'cleanup_acceptance_node "$name" || exit 1' EXIT
  local_docker create --pull=never --cidfile "$work/id" --name "$name" --label "io.xirang.acceptance=$name" \
    --network none --user 65534:65534 --read-only --cap-drop ALL --security-opt no-new-privileges=true \
    --pids-limit 256 --memory 1g --cpus 2 --env HOME=/workspace --env "XIRANG_ACCEPTANCE_DISPATCH=$mode" \
    --tmpfs /workspace:rw,exec,nosuid,nodev,size=96m,mode=0700,uid=65534,gid=65534 \
    --tmpfs /tmp:rw,noexec,nosuid,nodev,size=128m,mode=0700,uid=65534,gid=65534 \
    --tmpfs /srv/FAKE_RECOVERY_TARGET_ROOT_FOR_TEST_ONLY:rw,noexec,nosuid,nodev,size=32m,mode=0700,uid=65534,gid=65534 \
    --mount "type=bind,source=$sftp,target=/sftp-server,readonly" \
    --mount "type=bind,source=$work/test,target=/test,readonly" \
    --mount "type=bind,source=$work/$arch,target=/helpers/$arch,readonly" \
    --entrypoint /test "$image" "$@" >/dev/null
  id=$(cat "$work/id")
  [[ $id =~ ^[0-9a-f]{64}$ ]]
  local_docker start --attach "$id" || status=1
  [[ $(local_docker inspect --format '{{.State.ExitCode}}' "$id") == 0 ]] || status=1
  cleanup_acceptance_node "$name"
  trap - EXIT
done
exit "$status"
