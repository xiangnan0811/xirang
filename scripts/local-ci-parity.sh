#!/usr/bin/env bash
# Run local checks that mirror the repository's GitHub CI where practical.
# Intended for manual use and .githooks/pre-push.

set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
BACKEND_DIR="${ROOT_DIR}/backend"
WEB_DIR="${ROOT_DIR}/web"
LOCAL_TMP_DIR="/tmp"

# Resolve repository-local Git state from each command's cwd, including when
# called by a linked worktree hook. Keep the caller's shell untouched.
local_git_vars="$(git rev-parse --local-env-vars)"
while IFS= read -r key; do unset "$key"; done <<< "$local_git_vars"

section() {
  echo ""
  echo "==> $1"
}

require_cmd() {
  local cmd="$1"
  local hint="$2"
  if ! command -v "$cmd" >/dev/null 2>&1; then
    echo "[FAIL] 缺少依赖: $cmd" >&2
    echo "       $hint" >&2
    exit 2
  fi
}

run_in_dir() {
  local dir="$1"
  shift
  echo "+ (cd ${dir#$ROOT_DIR/} && $*)"
  (cd "$dir" && TMPDIR="$LOCAL_TMP_DIR" "$@")
}

run_script() {
  local script="$1"
  echo "+ bash ${script#$ROOT_DIR/}"
  bash "$script"
}

require_cmd go "请安装 Go，版本以 backend/go.mod 为准。"
require_cmd npm "请安装 Node.js/npm，CI 使用 Node.js 20。"
require_cmd node "请安装 Node.js，CI 使用 Node.js 20。"
require_cmd python3 "请安装 Python 3.9+，用于文档结构检查。"

section "CI event classification regression"
python3 "$ROOT_DIR/scripts/classify-ci-event.test.py"
python3 -B "$ROOT_DIR/scripts/ci-complete.test.py"

section "Image merge and release policy"
sh "$ROOT_DIR/scripts/test-core-readiness.sh"
python3 -B "$ROOT_DIR/scripts/test-build-inputs.py"
python3 -B "$ROOT_DIR/scripts/test-build-input-consumers.py"
python3 -B "$ROOT_DIR/scripts/test-image-delta.py"
python3 -B "$ROOT_DIR/scripts/test-watch-build-inputs.py"
python3 -B "$ROOT_DIR/scripts/test-select-scanner-definitions.py"
python3 -B "$ROOT_DIR/scripts/test-watch-scanner-definitions.py"
python3 -B "$ROOT_DIR/scripts/test-image-baseline.py"
python3 -B "$ROOT_DIR/scripts/test-alpine-supply.py"
python3 -B "$ROOT_DIR/scripts/test-image-security.py"
python3 -B "$ROOT_DIR/scripts/test-input-security.py"
python3 -B "$ROOT_DIR/scripts/test-input-lock-security.py"
node --test "$ROOT_DIR/scripts/verify-release-ci.test.mjs" "$ROOT_DIR/scripts/release-security.test.mjs"

section "Backend: lint toolchain regression"
run_script "$ROOT_DIR/scripts/lint-backend.test.sh"

section "Backend: golangci-lint run ./..."
run_in_dir "$BACKEND_DIR" bash "$ROOT_DIR/scripts/lint-backend.sh"

section "Backend: go mod download"
run_in_dir "$BACKEND_DIR" go mod download

section "Backend: go test ./..."
# Tests create mode-sensitive fixtures. Never change the mask of the calling
# shell or of the private evidence collector that runs next.
(umask 022 && run_in_dir "$BACKEND_DIR" go test ./...)

section "Backend: recoverable CI evidence regression"
test ! -L "$ROOT_DIR/.tmp"
test ! -L "$ROOT_DIR/.tmp/agent"
mkdir -p "$ROOT_DIR/.tmp/agent"
EVIDENCE_WORK="$(mktemp -d "$ROOT_DIR/.tmp/agent/local-ci-evidence.XXXXXXXX")"
trap 'rm -rf -- "$EVIDENCE_WORK"' EXIT
(
  cd "$BACKEND_DIR"
  TMPDIR="$EVIDENCE_WORK" go build -o "$EVIDENCE_WORK/verify-ci-profile" ./cmd/verify-ci-profile
)
TMPDIR="$EVIDENCE_WORK" python3 -B "$ROOT_DIR/scripts/ci-evidence.test.py" --profile-verifier "$EVIDENCE_WORK/verify-ci-profile"

section "Backend: go build ./..."
run_in_dir "$BACKEND_DIR" go build ./...

section "Backend: govulncheck ./..."
run_in_dir "$BACKEND_DIR" go run golang.org/x/vuln/cmd/govulncheck@v1.7.0 ./...

section "Frontend: verify lint dependency patches"
run_in_dir "$WEB_DIR" npm run check:dependency-patches

section "Frontend: npm audit --audit-level=moderate"
run_in_dir "$WEB_DIR" env -u NODE_ENV npm audit --audit-level=moderate

section "Frontend: npm run check"
run_in_dir "$WEB_DIR" env -u NODE_ENV npm run check

section "Frontend: bundle budget"
run_in_dir "$WEB_DIR" node scripts/check-bundle-budget.mjs

section "Docs: freshness check"
run_script "$ROOT_DIR/scripts/check-doc-freshness.sh"

section "Docs: freshness self-test"
run_script "$ROOT_DIR/scripts/check-doc-freshness.test.sh"

section "Docs: structure self-test"
python3 "$ROOT_DIR/scripts/check-doc-structure.test.py"

section "Docs: migration version freshness self-test"
run_script "$ROOT_DIR/scripts/check-migration-version.test.sh"

section "Migrations: UTC safety check"
run_script "$ROOT_DIR/scripts/check-migration-utc-safety.sh"

section "Migrations: UTC safety self-test"
run_script "$ROOT_DIR/scripts/check-migration-utc-safety.test.sh"

section "Local CI parity passed"
