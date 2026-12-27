.DEFAULT_GOAL := help

# Development only: a fixed key and the passwords of deploy/compose/dev.yaml.
DEV_DB_PORT ?= 55432
DEV_ENV = \
	AKTENFUCHS_SECRET_KEY=ZGV2ZWxvcG1lbnQta2V5LW5vdC1mb3ItcHJvZHVjdGk= \
	AKTENFUCHS_DATABASE_URL='postgres://aktenfuchs_login:dev@127.0.0.1:$(DEV_DB_PORT)/aktenfuchs?sslmode=disable' \
	AKTENFUCHS_MIGRATE_DATABASE_URL='postgres://aktenfuchs_owner:dev@127.0.0.1:$(DEV_DB_PORT)/aktenfuchs?sslmode=disable' \
	AKTENFUCHS_ADMIN_EMAIL=admin@example.org AKTENFUCHS_ADMIN_PASSWORD=development \
	AKTENFUCHS_BASE_URL=http://localhost:5173 AKTENFUCHS_LOG_FORMAT=text \
	AKTENFUCHS_LISTEN=127.0.0.1:8080 AKTENFUCHS_METRICS_LISTEN=127.0.0.1:9090

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
export VERSION
DEMO = docker compose -f deploy/compose/demo.yaml

.PHONY: help demo demo-down dev db db-down test test-go test-web e2e lint fmt build web image backup-tools check-builds \
	env up down logs backup restore-check dashboards check-deploy

help: ## Show this list
	@awk -F ':.*## ' '/^[a-z0-9-]+:.*## / {printf "  %-14s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

demo: ## Start the demo with invented data on http://localhost:8080
	$(DEMO) up --build --abort-on-container-exit

demo-down: ## Remove the demo
	$(DEMO) down --volumes

dev: db web/node_modules ## Run the server and the web app with reload on http://localhost:5173
	@trap 'kill 0' INT TERM EXIT; \
	$(DEV_ENV) go run ./cmd/aktenfuchs serve --migrate & \
	npm --prefix web run dev & \
	wait

db: ## Start Postgres for development and tests on port 55432
	docker compose -f deploy/compose/dev.yaml up -d --wait

db-down: ## Stop it, data stays
	docker compose -f deploy/compose/dev.yaml down

test: test-go test-web ## Run all tests; needs "make db"

test-go:
	go vet ./...
	go test -race ./...

test-web: web/node_modules
	npm --prefix web run typecheck
	npm --prefix web test

e2e: build e2e/node_modules ## Test the whole app in a browser, on phone and desktop; needs "make db"
	npm --prefix e2e run typecheck
	npm --prefix e2e test

lint: web/node_modules ## Check formatting and style
	@files=$$(gofmt -l cmd internal migrations web/embed.go); test -z "$$files" || { echo "run make fmt:"; echo "$$files"; exit 1; }
	golangci-lint run ./...
	npm --prefix web run lint

fmt: ## Format the Go code
	gofmt -w cmd internal migrations web/embed.go

build: web ## Build bin/aktenfuchs with the web app inside
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X aktenfuchs/internal/app.Version=$(VERSION)" -o bin/aktenfuchs ./cmd/aktenfuchs

BACKUP_TOOLS = windows-amd64.exe windows-arm64.exe darwin-arm64 darwin-amd64 linux-amd64 linux-arm64

backup-tools: ## Build the programs that read a backup on Windows, macOS and Linux
	@set -e; for t in $(BACKUP_TOOLS); do \
		p=$${t%.exe}; echo "bin/aktenfuchs-backup-$$t"; \
		CGO_ENABLED=0 GOOS=$${p%-*} GOARCH=$${p#*-} go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" \
			-o bin/aktenfuchs-backup-$$t ./cmd/aktenfuchs-backup; \
	done

check-builds: backup-tools ## Check that the program for backups builds for other systems, and its reader for a browser
	GOOS=windows go vet ./cmd/aktenfuchs-backup ./internal/backup/cli
	GOOS=darwin go vet ./cmd/aktenfuchs-backup ./internal/backup/cli
	GOOS=js GOARCH=wasm go build ./internal/backup/reader ./internal/backup/s3

web: web/node_modules
	npm --prefix web run build

# Only when missing. After a change of package-lock.json run npm ci yourself.
web/node_modules:
	npm --prefix web ci

e2e/node_modules:
	npm --prefix e2e ci
	cd e2e && npx playwright install chromium

image: ## Build the container image aktenfuchs:local
	docker build --build-arg VERSION=$(VERSION) -t aktenfuchs:local .

env: ## Write .env with random secrets, if there is none
	deploy/compose/make-env.sh

up: env ## Start the installation of compose.yaml
	docker compose up -d --build --wait

down: ## Stop it, data stays
	docker compose down

logs: ## Follow its log
	docker compose logs -f app

backup: ## Dump its database to ./backups
	deploy/compose/backup.sh

restore-check: ## Prove that DUMP=<file> can be restored
	deploy/compose/restore-check.sh "$(DUMP)"

dashboards: ## Write the Grafana dashboards from deploy/dashboards
	go run ./deploy/dashboards

check-deploy: ## Validate compose, Kubernetes, alert and dashboard files
	deploy/check.sh
