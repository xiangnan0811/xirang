#!/usr/bin/env bash
set -euo pipefail
umask 077
root=$(cd "$(dirname "$0")/../../.." && pwd -P)
cd "$root"
[[ $EUID != 0 && -S /run/docker.sock && ! -L /run/docker.sock && $(realpath .tmp/agent) == "$root/.tmp/agent" ]]
source web/e2e/composed-sources/recovery_application_acceptance_docker.sh
split_runner=web/e2e/composed-sources/recovery_application_acceptance_split.sh
split=false
case ${XR_CORE_MODE:-all} in
  split|split-drift|split-failure) split=true ;;
  split*) echo 'Unknown split mode' >&2; exit 2 ;;
esac
if [[ $# == 0 ]]; then
  work=$(mktemp -d "$root/.tmp/agent/core8.XXXXXXXX")
  export TMPDIR="$work" TMP="$work" TEMP="$work" GOPROXY=off GOTOOLCHAIN=local
  export XR_CORE_DIR="$work" XR_WORKER_IMAGE
  # Core may exit before the Go test sees a start response. Resolve only
  # this private installation's recorded plans and never replay a start.
  : >"$work/owned"
  cleanup() {
    local kind name job filter ids id failed=0 bind='' data
    local -a projects=() images=()
    cleanup_acceptance_node "xr-core-${work##*.}" || failed=1
    while read -r kind name; do
      case "$kind" in
        project) [[ $name =~ ^xr-(store|web|control)-[0-9a-f]{32}$ ]] || { failed=1; continue; }; projects+=("$name") ;;
        image) [[ $name =~ ^[0-9a-f]{32}$ ]] || { failed=1; continue; }; images+=("$name") ;;
        bind) [[ $name =~ ^[0-9]+:[0-9]+$ && -z $bind ]] || { failed=1; continue; }; bind=$name ;;
        plan)
          [[ $name =~ ^[0-9a-f]{32}$ ]] || { failed=1; continue; }
          job=$(sqlite3 -readonly "$work/core.sqlite" "SELECT id FROM backup_asset_recovery_jobs WHERE plan_id='$name'") || { failed=1; continue; }
          [[ -n $job ]] || continue
          [[ $job =~ ^[0-9a-f]{32}$ ]] || { failed=1; continue; }
          projects+=("xirang-$job") ;;
        *) failed=1 ;;
      esac
    done <"$work/owned"
    for name in "${projects[@]}"; do
      filter="--filter=label=com.docker.compose.project=$name"
      ids=$(local_docker ps -aq --no-trunc "$filter") || { failed=1; continue; }
      for id in $ids; do
        [[ $id =~ ^[0-9a-f]{64}$ ]] && local_docker rm -fv "$id" >/dev/null || failed=1
      done
      ids=$(local_docker ps -aq "$filter") && [[ -z $ids ]] || failed=1
    done
    for name in "${projects[@]}"; do
      filter="--filter=label=com.docker.compose.project=$name"
      ids=$(local_docker network ls -q --no-trunc "$filter" --filter="name=^${name}_default$") || { failed=1; continue; }
      for id in $ids; do
        [[ $id =~ ^[0-9a-f]{64}$ ]] && local_docker network rm "$id" >/dev/null || failed=1
      done
      ids=$(local_docker network ls -q "$filter") && [[ -z $ids ]] || failed=1
      [[ $name == xr-store-* ]] || continue
      ids=$(local_docker volume ls -q "$filter" --filter="name=^${name}_pgdata$") || { failed=1; continue; }
      if [[ -n $ids ]]; then
        [[ $ids == "${name}_pgdata" ]] && local_docker volume rm "$ids" >/dev/null || failed=1
        ids=$(local_docker volume ls -q "$filter") && [[ -z $ids ]] || failed=1
      fi
    done
    if [[ -n $bind && $failed == 0 ]]; then
      data="$work/source/project-b/data"
      [[ -d $data ]] || data="$work/source-offline/project-b/data"
      # Only the postgres account can empty its mode-0700 cluster.
      if [[ $(realpath -e "$data") != "$data" || $(stat -c '%d:%i' "$data") != "$bind" ]]; then
        failed=1
      elif ! rmdir "$data" 2>/dev/null; then
        name="xr-empty-${work##*.}"
        local_docker run --rm --pull never --network none --read-only --user postgres --cap-drop ALL \
          --security-opt no-new-privileges --name "$name" --label "io.xirang.acceptance=$name" \
          --mount "type=bind,source=$data,target=/var/lib/postgresql/data" --entrypoint find \
          postgres:17 /var/lib/postgresql/data -xdev -mindepth 1 -delete || failed=1
        remove_acceptance_node "$name" && rmdir "$data" || failed=1
      fi
    fi
    for name in "${images[@]}"; do
      filter="--filter=label=io.xirang.acceptance=$name"
      ids=$(local_docker image ls -aq --no-trunc "$filter") || { failed=1; continue; }
      for id in $ids; do
        [[ $id =~ ^sha256:[0-9a-f]{64}$ ]] && local_docker image rm --no-prune "$id" >/dev/null || failed=1
      done
      ids=$(local_docker image ls -aq "$filter") && [[ -z $ids ]] || failed=1
    done
    if ((failed)); then echo "Cleanup unconfirmed, ownership inventory retained at $work/owned" >&2; exit 1; fi
    rm -rf -- "$work"
  }
  trap cleanup EXIT
  XR_WORKER_IMAGE=$(local_docker image inspect --format '{{.Id}}' "${ASSET_WORKER_IMAGE:?cached Worker image required}")
  [[ $XR_WORKER_IMAGE =~ ^sha256:[0-9a-f]{64}$ ]]
  mkdir "$work"/{helpers,backup,tmp,home,socket}
  cp deploy/worker/seccomp.json "$work/seccomp.json"
  if $split; then
    source "$split_runner"
    export XR_QEMU_USR=${XR_QEMU_USR:-/usr}
    [[ -x $XR_QEMU_USR/bin/qemu-system-x86_64 ]]
    prepare_split_guests
    local_docker image save -o "$work/pg.tar" postgres:17
  fi
  cd backend
  CGO_ENABLED=0 go build -o "$work/helpers/$(go env GOARCH)" ./cmd/recovery-target
  CGO_ENABLED=0 go build -o "$work/sandbox" ./cmd/asset-tool-sandbox
  static=(-tags=netgo,osusergo,sqlite_omit_load_extension -ldflags='-linkmode external -extldflags -static')
  go build "${static[@]}" -o "$work/client" ../web/e2e/composed-sources/recovery_application_acceptance_client.go
  go test -c "${static[@]}" -o "$work/worker.test" ./internal/backupasset/processing
  chmod 0555 "$work/client" "$work/worker.test" "$work/sandbox"
  tar -cf "$work/client.tar" -C "$work" client
  go test -count=1 -timeout=2h -run '^TestRecoveryApplicationAcceptanceCore$' -v \
    -ldflags='-X xirang/backend/internal/backupasset/recoveryhelperartifact.artifactDir=/helpers' \
    -exec "$root/web/e2e/composed-sources/recovery_application_acceptance_core.sh" ./internal/api
  exit
fi
work=${XR_CORE_DIR:?}
[[ $work == "$root"/.tmp/agent/core8.* && $(realpath "$work") == "$work" ]]
exe=$1
shift
extra=()
if $split; then
  extra=(--dev-bind /dev/kvm /dev/kvm --ro-bind "$XR_QEMU_USR" /vmm --ro-bind "$split_runner" /split)
fi
exec bwrap --unshare-net --unshare-pid --die-with-parent --ro-bind /usr /usr \
  --symlink usr/lib /lib --symlink usr/lib /lib64 --symlink usr/bin /bin --symlink usr/bin /sbin \
  --ro-bind /etc/passwd /etc/passwd --ro-bind /etc/group /etc/group --ro-bind /etc/nsswitch.conf /etc/nsswitch.conf \
  --ro-bind /etc/hosts /etc/hosts --ro-bind /etc/shells /etc/shells --proc /proc --dev /dev \
  --bind /run/docker.sock /run/docker.sock --symlink /run /var/run --dir "$HOME" --bind "$work" "$work" \
  --bind "$work/tmp" /tmp --bind "$work/backup" /backup --ro-bind "$work/helpers" /helpers \
  --tmpfs /restore --tmpfs /second --tmpfs /third --tmpfs /fourth --ro-bind "$exe" /acceptance --chdir "$work" --clearenv \
  --setenv XR_CORE_MODE "${XR_CORE_MODE:-all}" \
  --setenv PATH /usr/bin:/bin --setenv HOME "$work/home" --setenv TMPDIR "$work" --setenv XR_CORE_IMAGE "$XR_WORKER_IMAGE" \
  --setenv XR_SCAN_CONTROL "${XR_SCAN_CONTROL:-0}" \
  "${extra[@]}" -- /acceptance "$@"
