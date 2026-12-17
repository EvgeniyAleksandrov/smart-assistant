SHELL := /bin/bash

COMPOSE_FILE := docker/local/compose.yaml
ENV_FILE ?= .env

.PHONY: build run-server env-up env-down fmt-check vet test-unit test-integration test-e2e test-e2e-whisper test-all bench verify read-env

build:
	@mkdir -p bin
	go build -o bin/server ./cmd/server
	go build -o bin/assistant ./cmd/assistant

run-server: build
	@set -a; source $(ENV_FILE); set +a; ./bin/server

env-up:
	docker compose -f $(COMPOSE_FILE) up -d --build

env-down:
	docker compose -f $(COMPOSE_FILE) down

fmt-check:
	@files="$$(gofmt -l cmd internal migrations test)"; \
	if [[ -n "$$files" ]]; then \
		printf 'Run gofmt on:\n%s\n' "$$files"; \
		exit 1; \
	fi

vet:
	go vet ./...

test-unit:
	go test -race ./...

test-integration:
	go test -race -tags=integration ./...

test-e2e:
	@set -a; source $(ENV_FILE); set +a; go test -count=1 -tags=e2e ./test/e2e

test-e2e-whisper:
	@set -a; source $(ENV_FILE); set +a; \
	if [[ -z "$$WHISPERCPP_E2E_URL" ]]; then \
		printf 'Set WHISPERCPP_E2E_URL in .env for the real whisper.cpp E2E test.\n'; \
		exit 1; \
	fi; \
	go test -count=1 -tags='e2e whispercpp' ./test/e2e

test-all:
	@$(MAKE) test-unit
	@$(MAKE) test-integration
	@$(MAKE) test-e2e

bench:
	go test -run='^$$' -bench=Search -benchmem -tags=integration ./internal/adapters/outbound/postgres
	go test -run='^$$' -bench=. -benchmem ./internal/app/processing

verify: fmt-check vet build
	@$(MAKE) test-all

read-env:
	@echo "Read .env"
	@set -a; source $(ENV_FILE); set +a; $(CMD)
