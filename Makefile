.PHONY: backend-run backend-test backend-build backend-recovery-targets web-dev web-test web-build install-web dev prod-pull prod-up prod-down e2e-alert-demo e2e-check docker-build docker-push docker-buildx deploy-init setup-hooks swag-init clean lint lint-backend lint-frontend coverage coverage-backend coverage-frontend check test build

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
GIT_COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "unknown")
BUILD_TIME ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -X xirang/backend/internal/version.Version=$(VERSION) \
           -X xirang/backend/internal/version.BuildTime=$(BUILD_TIME) \
           -X xirang/backend/internal/version.GitCommit=$(GIT_COMMIT)
RECOVERY_HELPER_DIR := $(CURDIR)/.tmp/recovery-target
RECOVERY_HELPER_LDFLAGS := -X 'xirang/backend/internal/backupasset/recoveryhelperartifact.artifactDir=$(RECOVERY_HELPER_DIR)'

backend-recovery-targets:
	cd backend && mkdir -p ../.tmp/recovery-target && \
		CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags='-s -w' -o ../.tmp/recovery-target/amd64 ./cmd/recovery-target && \
		CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags='-s -w' -o ../.tmp/recovery-target/arm64 ./cmd/recovery-target

backend-run: backend-recovery-targets
	cd backend && go run -ldflags "$(RECOVERY_HELPER_LDFLAGS)" ./cmd/server

backend-test:
	cd backend && umask 022 && go test ./...

backend-build: backend-recovery-targets
	cd backend && go build -ldflags "$(LDFLAGS) $(RECOVERY_HELPER_LDFLAGS)" -o xirang-server ./cmd/server

install-web:
	cd web && npm install

web-dev:
	cd web && npm run dev

web-test:
	cd web && npm test

web-build:
	cd web && npm run build

dev:
	@echo "请开两个终端执行：make backend-run 和 make web-dev"

prod-pull:
	docker compose pull

prod-up:
	docker compose up -d

prod-down:
	docker compose down


e2e-alert-demo:
	bash scripts/e2e-alert-demo.sh


e2e-check:
	bash scripts/smoke-e2e.sh

# ── Git Hooks ──
setup-hooks:
	git config core.hooksPath .githooks
	@echo "✅ Git hooks 已配置为 .githooks/ 目录"

# ── Quality & Testing ──

lint: lint-backend lint-frontend ## Run all linters

lint-backend: ## Run golangci-lint
	bash scripts/lint-backend.sh

lint-frontend: ## Run ESLint
	cd web && npm run lint

coverage: coverage-backend coverage-frontend ## Generate coverage reports

coverage-backend: ## Run backend tests with coverage
	cd backend && go test -coverprofile=coverage.out ./... && go tool cover -func=coverage.out

coverage-frontend: ## Run frontend tests with coverage
	cd web && npm run test

check: lint test build ## Full pre-commit quality gate

test: backend-test web-test ## Run all tests

build: backend-build web-build ## Build all

clean: ## Remove build artifacts
	rm -rf backend/xirang-server .tmp/recovery-target backend/coverage.out web/dist web/coverage

swag-init: ## Regenerate OpenAPI docs from handler annotations
	cd backend && swag init -g cmd/server/main.go -o internal/api/docs --parseDependency
	python3 -B scripts/sync-swagger-pattern.py

# ── Docker 镜像 ──
DOCKER_TAG ?= $(VERSION)
TAG_LATEST ?= 0
DOCKER_FULL_IMAGE = docker.io/linnea7171/xirang
DOCKER_TAG_ARGS = -t "$(DOCKER_FULL_IMAGE):$(DOCKER_TAG)"
ifeq ($(TAG_LATEST),1)
ifneq ($(DOCKER_TAG),latest)
DOCKER_TAG_ARGS += -t $(DOCKER_FULL_IMAGE):latest
endif
endif

docker-build:
# Builds for the current platform only; use docker-buildx for multi-arch (linux/amd64,linux/arm64)
	docker build -f deploy/allinone/Dockerfile \
		$(DOCKER_TAG_ARGS) .

.PHONY: verify-release-inputs
verify-release-inputs:
	@test "$(DOCKER_TAG)" != latest || test "$(TAG_LATEST)" = 1 || { echo 'Publishing latest requires TAG_LATEST=1' >&2; exit 1; }
	python3 scripts/build-inputs.py verify --for-release

docker-push: verify-release-inputs
	arch="$$(docker version --format '{{.Server.Arch}}')" && \
	docker buildx build --platform "linux/$$arch" -f deploy/allinone/Dockerfile \
		$(DOCKER_TAG_ARGS) --push .

docker-buildx: verify-release-inputs
	docker buildx build --platform linux/amd64,linux/arm64 \
		-f deploy/allinone/Dockerfile \
		$(DOCKER_TAG_ARGS) --push .

# ── 部署初始化 ──
deploy-init:
	@mkdir -p deploy-kit
	@cp docker-compose.yml deploy-kit/docker-compose.yml
	@cp .env.deploy deploy-kit/.env
	@echo "部署文件已生成到 deploy-kit/ 目录"
	@echo "1. 修改 deploy-kit/.env 中的密码和密钥"
	@echo "2. 将 deploy-kit/ 上传到目标服务器"
	@echo "3. 在服务器上执行: docker compose up -d"
