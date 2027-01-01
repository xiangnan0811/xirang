package recovery

import (
	"context"
	"net"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"xirang/backend/internal/backupasset/recoverydocker"
)

// GuidedPreviewInput is private runtime-to-Recovery data compiled from the
// authorized source. It must never be projected into an API response.
type GuidedPreviewInput struct {
	Bundled   int
	Platforms []string
	Images    []string
	Ports     []GuidedPreviewPort
}

type GuidedPreviewPort struct {
	HostIP   string
	HostPort uint16
	Protocol string
}

// The command is fixed and operates under a clean environment. Operands are
// validated and individually shell-quoted; only closed result markers leave
// the target. It never reads the recovered project or writes target files.
const guidedPreviewScript = `set -u
cd / || exit 1
compose=n
unknown=0
# Minimal hosts can lack coreutils timeout. The SSH observer always enforces
# its overall deadline. Keep the shorter per-command limit when available.
probe() {
  if command -v timeout >/dev/null 2>&1; then timeout "$@"; else shift; "$@"; fi
}
check_version() {
  output=$({ probe 5 "$@" 2>&1; printf '\n__exit:%s\n' "$?"; } | head -c 1024)
  case "$output" in *__exit:0) result=0; output=${output%__exit:0};; *__exit:*) result=1;; *) unknown=1; return;; esac
  if [ "$result" -eq 0 ]; then
    v=${output#v}; major=${v%%.*}; rest=${v#*.}; minor=${rest%%.*}; patch=${rest#*.}
    case "$major:$minor" in *[!0-9:]*|:*|*:) unknown=1; return;; esac
    [ "$rest" != "$v" ] && [ "$patch" != "$rest" ] && [ -n "$patch" ] || { unknown=1; return; }
    if [ "$major" -ge 2 ] 2>/dev/null; then compose=y; fi
  else
    case "$output" in *"'compose' is not a docker command"*) :;; *) unknown=1;; esac
  fi
}
if [ "$1" = database ]; then
  shift
else
if command -v docker >/dev/null 2>&1; then check_version docker --config /dev/null compose version --short; fi
for plugin in /usr/local/lib/docker/cli-plugins/docker-compose /usr/local/libexec/docker/cli-plugins/docker-compose /usr/lib/docker/cli-plugins/docker-compose /usr/libexec/docker/cli-plugins/docker-compose; do
  if [ "$compose" != y ] && [ -x "$plugin" ]; then check_version "$plugin" version --short; fi

done
if [ "$compose" != y ]; then
  if command -v getent >/dev/null 2>&1; then
    home=$(getent passwd "$(id -u)" | cut -d: -f6)
    case "$home" in /*) plugin=$home/.docker/cli-plugins/docker-compose; if [ -x "$plugin" ]; then check_version "$plugin" version --short; fi;; *) unknown=1;; esac
  else unknown=1
  fi
fi
if [ "$compose" != y ] && [ "$unknown" = 1 ]; then compose=u; fi
fi
images=y
count=$1; shift
while [ "$count" -gt 0 ]; do
  image=$1; shift; count=$((count-1))
  if ! command -v docker >/dev/null 2>&1; then images=u; continue; fi
  output=$({ probe 4 docker --config /dev/null image inspect --format '{{.Id}}' -- "$image" 2>&1; printf '\n__exit:%s\n' "$?"; } | head -c 1024)
  case "$output" in
    *'__exit:0'*)
      case "$image" in sha256:*)
        actual=$(printf '%s\n' "$output" | head -n 1)
        if [ "$actual" != "$image" ]; then images=n; fi;;
      esac;;
    *'No such image:'*'__exit:1'*) images=n;;
    *) [ "$images" = n ] || images=u;;
  esac
done
ports=y
count=$1; shift
dockerports='__unknown'
if [ "$count" -gt 0 ] && command -v docker >/dev/null 2>&1; then
  dockerports=$(
    ids=$({ probe 4 docker --config /dev/null container ls -q --no-trunc 2>/dev/null; printf '\n__exit:%s\n' "$?"; } | head -c 16384)
    case "$ids" in *__exit:0) ids=${ids%__exit:0};; *) printf '__unknown\n'; exit;; esac
    set -f
    set -- $ids
    if [ "$#" -gt 128 ]; then printf '__unknown\n'; exit; fi
    for id do
      case "$id" in *[!0-9a-f]*|'') printf '__unknown\n'; exit;; esac
      if [ "${#id}" -ne 64 ]; then printf '__unknown\n'; exit; fi
    done
    if [ "$#" -eq 0 ]; then printf '__known\n'; exit; fi
    bindings=$({ probe 5 docker --config /dev/null container inspect --format '{{range $p, $bs := .NetworkSettings.Ports}}{{range $bs}}{{printf "%s|%s|%s\n" $p .HostIp .HostPort}}{{end}}{{end}}' -- "$@" 2>/dev/null; printf '\n__exit:%s\n' "$?"; } | head -c 16384)
    case "$bindings" in *__exit:0) bindings=${bindings%__exit:0};; *) printf '__unknown\n'; exit;; esac
    printf '__known\n%s\n' "$bindings"
  )
fi
while [ "$count" -gt 0 ]; do
  host=$1; port=$2; proto=$3; shift 3; count=$((count-1))
  dockerverdict=$(printf '%s\n' "$dockerports" | awk -F'|' -v host="$host" -v port="$port" -v proto="$proto" '
    function family(s) { if (index(s, ":")) return 6; return 4 }
    function wild(s) { return s == "" || s == "0.0.0.0" || s == "::" }
    NR == 1 { if ($0 != "__known") unknown=1; next }
    $0 == "" { next }
    {
      n=split($1, service, "/"); addr=$2; sub(/^\[/, "", addr); sub(/\]$/, "", addr)
      if (NF != 3 || n != 2 || service[1] !~ /^[0-9]+$/ || (service[2] != "tcp" && service[2] != "udp") || $3 !~ /^[0-9]+$/ || $3 < 1 || $3 > 65535 || addr !~ /^[0-9A-Fa-f:.]*$/ || (addr != "" && !index(addr, ".") && !index(addr, ":"))) { unknown=1; next }
      if ($3 != port || service[2] != proto) next
      if (addr == "" || host == "" || addr == host) { occupied=1; next }
      if (family(addr) == family(host) && (wild(addr) || wild(host))) { occupied=1; next }
      if (family(addr) != family(host) && (addr == "::" || host == "::")) unknown=1
    }
    END { if (occupied) print "n"; else if (unknown) print "u"; else print "y" }
  ')
  case "$dockerverdict" in n) ports=n;; y) :;; *) [ "$ports" = n ] || ports=u;; esac
  if ! command -v ss >/dev/null 2>&1; then [ "$ports" = n ] || ports=u; continue; fi
  flag=-t; [ "$proto" = udp ] && flag=-u
  sockets=$({ probe 4 ss -H -a -n "$flag" "sport = :$port" 2>/dev/null; printf '\n__exit:%s\n' "$?"; } | head -c 16384)
  case "$sockets" in *__exit:0) sockets=${sockets%__exit:0};; *) [ "$ports" = n ] || ports=u; continue;; esac
  verdict=$(printf '%s\n' "$sockets" | awk -v host="$host" -v proto="$proto" '
    function family(s) { if (index(s, ":")) return 6; return 4 }
    function wild(s) { return s == "0.0.0.0" || s == "::" }
    function hit() { if ((proto == "tcp" && $1 != "LISTEN") || (proto == "udp" && $1 != "UNCONN")) unknown=1; else occupied=1 }
    NF {
      addr=$4; sub(/:[^:]+$/, "", addr); sub(/^\[/, "", addr); sub(/\]$/, "", addr)
      if (addr == "" || index(addr, "%")) { unknown=1; next }
      if (addr == "*" || host == "" || addr == host) { hit(); next }
      if (family(addr) == family(host) && (wild(addr) || wild(host))) { hit(); next }
      if (family(addr) != family(host) && (addr == "::" || host == "::")) unknown=1
    }
    END { if (occupied) print "n"; else if (unknown) print "u"; else print "y" }
  ')
  case "$verdict" in n) ports=n;; y) :;; *) [ "$ports" = n ] || ports=u;; esac
done
printf 'COMPOSE %s\nIMAGES %s\nPORTS %s\n' "$compose" "$images" "$ports"
if [ "$#" -gt 0 ]; then
  case "$(uname -m)" in x86_64) arch=linux/amd64;; arm64|aarch64) arch=linux/arm64;; *) arch=unknown;; esac
  compatible=y
  for platform do if [ "$platform" != "$arch" ]; then compatible=n; fi; done
  printf 'PLATFORM %s\n' "$compatible"
fi
`

func guidedPreviewCommand(input *GuidedPreviewInput) (string, error) {
	return guidedImageProbeCommand(input, false)
}

func guidedImageProbeCommand(input *GuidedPreviewInput, database bool) (string, error) {
	if input == nil || input.Images == nil || input.Ports == nil || len(input.Images) > 128 || len(input.Ports) > 256 {
		return "", ErrRecoveryAPIConflict
	}
	var command strings.Builder
	command.WriteString("env -i PATH=/usr/local/bin:/usr/bin:/bin HOME=/nonexistent LC_ALL=C DOCKER_CONFIG=/dev/null DOCKER_HOST=unix:///var/run/docker.sock COMPOSE_DISABLE_ENV_FILE=1 sh -c ")
	command.WriteString(guidedShellQuote(guidedPreviewScript))
	command.WriteString(" sh ")
	if database {
		command.WriteString("database ")
	}
	command.WriteString(strconv.Itoa(len(input.Images)))
	for _, image := range input.Images {
		if !recoverydocker.ValidImageReference(image) {
			return "", ErrRecoveryAPIConflict
		}
		command.WriteByte(' ')
		command.WriteString(guidedShellQuote(image))
	}
	command.WriteByte(' ')
	command.WriteString(strconv.Itoa(len(input.Ports)))
	for _, port := range input.Ports {
		if port.HostPort == 0 || (port.Protocol != "tcp" && port.Protocol != "udp") || (port.HostIP != "" && net.ParseIP(port.HostIP) == nil) {
			return "", ErrRecoveryAPIConflict
		}
		host := port.HostIP
		if host != "" {
			host = net.ParseIP(host).String()
		}
		command.WriteByte(' ')
		command.WriteString(guidedShellQuote(host))
		command.WriteByte(' ')
		command.WriteString(strconv.Itoa(int(port.HostPort)))
		command.WriteByte(' ')
		command.WriteString(port.Protocol)
	}
	if len(input.Platforms) > len(input.Images) || input.Bundled < 0 || input.Bundled > len(input.Images) {
		return "", ErrRecoveryAPIConflict
	}
	for _, platform := range input.Platforms {
		if platform != "linux/amd64" && platform != "linux/arm64" {
			return "", ErrRecoveryAPIConflict
		}
		command.WriteByte(' ')
		command.WriteString(platform)
	}
	return command.String(), nil
}

// Duplicate planned bindings conflict even when no process currently owns the
// port. Cross-family wildcard behavior depends on the target's IPv6 settings.
func guidedPreviewPortConflict(ports []GuidedPreviewPort) bool {
	for i, current := range ports {
		for _, previous := range ports[:i] {
			if current.HostPort != previous.HostPort || current.Protocol != previous.Protocol {
				continue
			}
			if current.HostIP == "" || previous.HostIP == "" {
				return true
			}
			left, right := net.ParseIP(current.HostIP), net.ParseIP(previous.HostIP)
			if left == nil || right == nil {
				continue
			}
			if left.Equal(right) {
				return true
			}
			if (left.To4() != nil) == (right.To4() != nil) && (left.IsUnspecified() || right.IsUnspecified()) {
				return true
			}
		}
	}
	return false
}

func parseGuidedPreviewOutput(output string) (bool, *bool, *bool, error) {
	fields := strings.Fields(output)
	if len(fields) != 6 || fields[0] != "COMPOSE" || fields[2] != "IMAGES" || fields[4] != "PORTS" {
		return false, nil, nil, ErrRecoveryAPIUnavailable
	}
	parse := func(value string) (*bool, bool) {
		switch value {
		case "y":
			v := true
			return &v, true
		case "n":
			v := false
			return &v, true
		case "u":
			return nil, true
		default:
			return nil, false
		}
	}
	compose, ok := parse(fields[1])
	if !ok || compose == nil {
		return false, nil, nil, ErrRecoveryAPIUnavailable
	}
	images, ok := parse(fields[3])
	if !ok {
		return false, nil, nil, ErrRecoveryAPIUnavailable
	}
	ports, ok := parse(fields[5])
	if !ok {
		return false, nil, nil, ErrRecoveryAPIUnavailable
	}
	return *compose, images, ports, nil
}

func runGuidedPreviewSSH(ctx context.Context, client *ssh.Client, command string, compatible **bool, beforeStart func(context.Context) error) (bool, *bool, *bool, error) {
	if client == nil || beforeStart == nil || command == "" {
		return false, nil, nil, ErrRecoveryAPIUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stopClose := context.AfterFunc(ctx, func() { _ = client.Close() })
	defer stopClose()
	session, err := client.NewSession()
	if err != nil {
		return false, nil, nil, ErrRecoveryAPIUnavailable
	}
	defer func() { _ = session.Close() }()
	var output guidedBoundedOutput
	session.Stdout, session.Stderr = &output, &guidedLimitedDiscard{}
	if err := beforeStart(ctx); err != nil {
		return false, nil, nil, err
	}
	if err := session.Start(command); err != nil {
		return false, nil, nil, ErrRecoveryAPIUnavailable
	}
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case <-ctx.Done():
		_ = client.Close()
		_ = session.Close()
		<-done
		return false, nil, nil, ErrRecoveryAPIUnavailable
	case err := <-done:
		if err != nil || ctx.Err() != nil {
			return false, nil, nil, ErrRecoveryAPIUnavailable
		}
	}
	return parseGuidedPlatformOutput(output.String(), compatible)
}

func parseGuidedPlatformOutput(text string, compatible **bool) (bool, *bool, *bool, error) {
	base, status, found := strings.Cut(text, "\nPLATFORM ")
	if found {
		switch strings.TrimSpace(status) {
		case "y":
			*compatible = new(true)
		case "n":
			*compatible = new(false)
		default:
			return false, nil, nil, ErrRecoveryAPIUnavailable
		}
	}
	return parseGuidedPreviewOutput(base)
}
