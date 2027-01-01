# Sourced by the offline recovery fixture launchers. The random owner label
# survives an interrupted Docker create even when --cidfile is empty.
local_docker() {
  env -i PATH=/usr/bin:/bin HOME="$work" DOCKER_CONFIG="$work" /usr/bin/docker --host=unix:///run/docker.sock "$@"
}
remove_acceptance_node() {
  local name=$1 id remaining
  local filters=(--filter="label=io.xirang.acceptance=$name" --filter="name=^/$name$")
  id=$(local_docker ps -aq --no-trunc "${filters[@]}") || return 1
  if [[ -n $id ]]; then
    [[ $id =~ ^[0-9a-f]{64}$ ]] || return 1
    local_docker rm -fv "$id" >/dev/null || return 1
  fi
  remaining=$(local_docker ps -aq --no-trunc "${filters[@]}") || return 1
  [[ -z $remaining ]]
}
cleanup_acceptance_node() {
  local name=$1
  if ! remove_acceptance_node "$name"; then
    echo "Cleanup unconfirmed for $name in $work" >&2
    return 1
  fi
  rm -f -- "$work/id"
}
