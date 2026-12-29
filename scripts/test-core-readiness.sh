#!/bin/sh
set -eu

# Exercise the production wait loop with a monotonic clock and blocking curl
# under test control. Never run mount preparation or start host processes.
entry=$(dirname "$0")/../deploy/allinone/entrypoint.sh
eval "$(sed -n '/^wait_for_core() {$/,/^}$/p' "$entry")"
backend_started=0
XIRANG_PID=core
CRON_PID=cron
uptime_seconds() { echo "$now"; }
is_running() { [ "$1" != "$failed" ]; }
sleep() { now=$((now + $1)); }
curl() {
  [ "$2" = --max-time ] && [ "$3" -gt 0 ] && [ "$3" -le 3 ] && [ "$3" -le $((75 - now)) ] || exit 2
  if [ "$blocked" = yes ]; then
    # First failure returns promptly, leaving a partial final probe window.
    if [ "$now" -ne 0 ]; then now=$((now + $3)); fi
    return 1
  fi
  [ "$now" -ge 42 ]
}
now=0 failed='' blocked=no
wait_for_core
[ "$now" -eq 42 ]
now=0 blocked=yes
if wait_for_core; then exit 1; fi
[ "$now" -eq 75 ]
for failed in core cron; do
  now=0
  if wait_for_core; then exit 1; fi
  [ "$now" -eq 0 ]
done
