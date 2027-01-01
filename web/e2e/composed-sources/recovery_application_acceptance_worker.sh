#!/usr/bin/env bash
set -euo pipefail
umask 077
root=$(cd "$(dirname "$0")/../../.." && pwd -P)
cd "$root"
[[ -S /run/docker.sock && ! -L /run/docker.sock ]]
[[ -d .tmp/agent && $(realpath .tmp/agent) == "$root/.tmp/agent" ]]
source web/e2e/composed-sources/recovery_application_acceptance_docker.sh
if [[ $# == 2 ]]; then
  [[ $2 =~ ^[0-9a-f]{32}$ && $TMPDIR == "$root"/.tmp/agent/* && $(realpath "$TMPDIR") == "$TMPDIR" ]]
  work=$(mktemp -d "$TMPDIR/worker.XXXXXXXX")
  name=xr-worker-$2
else
  [[ $# == 0 ]]
  work=$(mktemp -d "$root/.tmp/agent/recovery-worker.XXXXXXXX")
  name=xr-worker-${work##*.}
fi
export TMPDIR="$work" TEMP="$work" TMP="$work"
cleanup() {
  cleanup_acceptance_node "$name" || exit 1
  rm -rf -- "$work"
}
trap cleanup EXIT
image=${ASSET_WORKER_IMAGE:?set ASSET_WORKER_IMAGE to a cached worker image}
image_id=$(local_docker image inspect --format '{{.Id}}' "$image")
[[ $image_id =~ ^sha256:[0-9a-f]{64}$ ]]
(
  cd backend
  export GOPROXY=off GOTOOLCHAIN=local
  CGO_ENABLED=0 go build -o "$work/sandbox" ./cmd/asset-tool-sandbox
  CGO_ENABLED=1 go test -c -tags netgo,osusergo,sqlite_omit_load_extension -ldflags '-linkmode external -extldflags -static' -o "$work/worker.test" ./internal/backupasset/processing
)
chmod 0555 "$work/worker.test" "$work/sandbox"
mounts=()
for path in /tmp /source /backup /target /var/lib/xirang/asset-worker-bundles/active/clamav; do
  mounts+=(--tmpfs "$path:rw,noexec,nosuid,nodev,size=64m,mode=0700,uid=10000,gid=10000")
done
mounts+=(--tmpfs /run/xirang/asset-jobs:rw,noexec,nosuid,nodev,size=1g,mode=0700,uid=10000,gid=10000)
attach=(--attach)
if [[ $# != 0 ]]; then
  [[ $1 =~ ^[1-9][0-9]?$ ]]
  mounts+=(-i --env "XIRANG_SCAN_FILES=$1")
  attach+=(--interactive)
fi
local_docker create --cidfile "$work/id" --name "$name" --label "io.xirang.acceptance=$name" --pull=never \
  --user 10000:10000 --network none --read-only --cap-drop ALL --security-opt no-new-privileges=true \
  --security-opt "seccomp=$root/deploy/worker/seccomp.json" --pids-limit 256 --memory 1g --cpus 2 \
  "${mounts[@]}" --mount "type=bind,source=$work/worker.test,target=/worker.test,readonly" \
  --mount "type=bind,source=$work/sandbox,target=/usr/local/bin/asset-tool-sandbox,readonly" \
  --env XIRANG_ACCEPTANCE_WORKER=1 --entrypoint /worker.test "$image_id" \
  -test.v -test.run '^TestRecoveryApplicationAcceptanceWorker$' -test.timeout 3m >/dev/null
id=$(cat "$work/id")
[[ $id =~ ^[0-9a-f]{64}$ ]]
local_docker start "${attach[@]}" "$id"
[[ $(local_docker inspect --format '{{.State.ExitCode}}' "$id") == 0 ]]
