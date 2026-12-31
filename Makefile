.PHONY: init env up down migrate rollback seed ingest api worker web-dev web-check check integration acceptance package demo demo-env demo-key demo-ps demo-logs demo-down
GO ?= go

DEMO_PROJECT ?= opsdesk-demo
DEMO_ENV_FILE ?= .env.demo
DEMO_HTTP_PORT ?= 8080
DEMO_USER ?= alice
DEMO_COMPOSE = DEMO_HTTP_PORT=$(DEMO_HTTP_PORT) docker compose -p $(DEMO_PROJECT) --env-file $(DEMO_ENV_FILE) -f docker-compose.demo.yml
# Allow ps/logs/down to inspect or stop existing containers even if .env.demo was lost.
DEMO_COMPOSE_OFFLINE = DEMO_HTTP_PORT=$(DEMO_HTTP_PORT) DEMO_POSTGRES_PASSWORD=unused DEMO_RABBITMQ_PASSWORD=unused DEMO_SEED_API_KEY_ALICE=unused DEMO_SEED_API_KEY_BOB=unused docker compose -p $(DEMO_PROJECT) --env-file /dev/null -f docker-compose.demo.yml

init: up
	$(MAKE) migrate

env:
	@set -eu; if [ ! -e .env ]; then umask 077; set -C; \
		pg=$$(openssl rand -hex 24); mq=$$(openssl rand -hex 24); \
		alice=$$(openssl rand -hex 24); bob=$$(openssl rand -hex 24); \
		printf 'POSTGRES_PASSWORD=%s\nRABBITMQ_DEFAULT_PASS=%s\nSEED_API_KEY_ALICE=%s\nSEED_API_KEY_BOB=%s\n' "$$pg" "$$mq" "$$alice" "$$bob" > .env; fi

up: env
	docker compose up -d --wait

down:
	docker compose down

migrate rollback:
	@set -a; . ./.env && $(GO) run ./cmd/migrate $(if $(filter migrate,$@),up,down)

seed:
	@set -a; . ./.env && $(GO) run ./cmd/seed

ingest:
	@set -a; . ./.env && $(GO) run ./cmd/ingest $(ARGS)

api:
	@set -a; . ./.env && $(GO) run ./cmd/api

worker:
	@set -a; . ./.env && $(GO) run ./cmd/worker

web-dev:
	cd web && npm run dev

web-check:
	cd web && npm ci && npm run lint && npm run build

acceptance: up migrate
	@set -a; . ./.env && $(GO) test -tags=integration -race -count=1 -v ./internal/acceptance

check:
	$(GO) test ./cmd/... ./internal/...
	$(GO) test -race ./cmd/... ./internal/...
	$(GO) vet ./cmd/... ./internal/...

integration:
	cat db/migrations/000001_init.up.sql db/migrations/000002_job_llm_calls.up.sql db/migrations/000003_knowledge_base.up.sql db/migrations/000004_knowledge_trgm.up.sql db/migrations/000005_outbox_claiming.up.sql db/migrations_test.sql \
		db/migrations/000005_outbox_claiming.down.sql db/migrations/000004_knowledge_trgm.down.sql db/migrations/000003_knowledge_base.down.sql db/migrations/000002_job_llm_calls.down.sql db/migrations/000001_init.down.sql | \
		docker compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U opsdesk \
		-c 'BEGIN; CREATE SCHEMA migration_test; SET LOCAL search_path = migration_test' \
		-f - -c 'DROP SCHEMA migration_test RESTRICT; ROLLBACK'

package:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -o bin/migrate ./cmd/migrate
	tar -czf bin/opsdesk-migrate.tar.gz db/migrations -C bin migrate
	cd bin && sha256sum opsdesk-migrate.tar.gz > opsdesk-migrate.tar.gz.sha256

demo-env:
	@set -eu; \
	command -v openssl >/dev/null 2>&1 || { echo "error: openssl is required" >&2; exit 1; }; \
	if [ ! -f "$(DEMO_ENV_FILE)" ]; then \
		command -v docker >/dev/null 2>&1 || { echo "error: docker is required to verify demo volumes before generating $(DEMO_ENV_FILE)" >&2; exit 1; }; \
		docker info >/dev/null 2>&1 || { echo "error: Docker daemon is unavailable; cannot verify demo volumes; refusing to generate $(DEMO_ENV_FILE)" >&2; exit 1; }; \
		volumes=$$(docker volume ls --format '{{.Name}}' --filter 'label=com.docker.compose.project=$(DEMO_PROJECT)') || { echo "error: failed to query Docker volumes; refusing to generate $(DEMO_ENV_FILE)" >&2; exit 1; }; \
		all_volumes=$$(docker volume ls --format '{{.Name}}') || { echo "error: failed to query Docker volumes; refusing to generate $(DEMO_ENV_FILE)" >&2; exit 1; }; \
		if [ -n "$$volumes" ] || printf '%s\n' "$$all_volumes" | grep -q "^$(DEMO_PROJECT)_"; then \
			echo "error: demo volumes exist for project $(DEMO_PROJECT) but $(DEMO_ENV_FILE) is missing." >&2; \
			echo "Restore $(DEMO_ENV_FILE) with the original credentials so existing demo users keep their API keys." >&2; \
			echo "If you accept deleting all demo data, stop with 'make demo-down DEMO_PROJECT=$(DEMO_PROJECT)' and remove only:" >&2; \
			echo "  docker volume rm $(DEMO_PROJECT)_demo_pg18 $(DEMO_PROJECT)_demo_mq44" >&2; \
			exit 1; \
		fi; \
		umask 077; \
		set -C; \
		pg=$$(openssl rand -hex 24); mq=$$(openssl rand -hex 24); \
		alice=$$(openssl rand -hex 24); bob=$$(openssl rand -hex 24); \
		printf 'DEMO_POSTGRES_PASSWORD=%s\nDEMO_RABBITMQ_PASSWORD=%s\nDEMO_SEED_API_KEY_ALICE=%s\nDEMO_SEED_API_KEY_BOB=%s\n' \
			"$$pg" "$$mq" "$$alice" "$$bob" > "$(DEMO_ENV_FILE)"; \
	fi; \
	for key in DEMO_POSTGRES_PASSWORD DEMO_RABBITMQ_PASSWORD DEMO_SEED_API_KEY_ALICE DEMO_SEED_API_KEY_BOB; do \
		value=$$(sed -n "s/^$${key}=//p" "$(DEMO_ENV_FILE)" | tail -n 1); \
		[ -n "$$value" ] || { echo "error: missing $$key in $(DEMO_ENV_FILE)" >&2; exit 1; }; \
	done

demo:
	@set -eu; \
	for tool in docker openssl curl; do \
		command -v "$$tool" >/dev/null 2>&1 || { echo "error: $$tool is required" >&2; exit 1; }; \
	done; \
	docker compose version >/dev/null 2>&1 || { echo "error: Docker Compose plugin is required" >&2; exit 1; }
	@$(MAKE) --no-print-directory demo-env
	$(DEMO_COMPOSE) build
	$(DEMO_COMPOSE) up -d --wait --wait-timeout 180
	@set -eu; \
	init_id=$$($(DEMO_COMPOSE) ps -aq init); \
	[ -n "$$init_id" ] || { echo "error: init container was not created" >&2; exit 1; }; \
	status=$$(docker inspect -f '{{.State.Status}}' "$$init_id"); \
	exit_code=$$(docker inspect -f '{{.State.ExitCode}}' "$$init_id"); \
	if [ "$$status" != "exited" ] || [ "$$exit_code" != "0" ]; then \
		echo "error: init failed (status=$$status exit_code=$$exit_code); run make demo-logs" >&2; exit 1; \
	fi; \
	port="$(DEMO_HTTP_PORT)"; \
	curl -fsS --max-time 5 "http://127.0.0.1:$$port/healthz" >/dev/null; \
	curl -fsS --max-time 5 "http://127.0.0.1:$$port/" >/dev/null; \
	unauth=$$(curl -sS --max-time 5 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$$port/api/v1/whoami" || true); \
	if [ "$$unauth" != "401" ]; then \
		echo "error: unauthenticated /api/v1/whoami returned $$unauth" >&2; exit 1; \
	fi; \
	echo "OpsDesk demo is ready at http://127.0.0.1:$$port"; \
	echo "Next: make demo-key                 # reveal local alice key (DEMO_USER=bob for bob)"; \
	echo "Logs: make demo-logs [SERVICE=worker]"; \
	echo "Stop: make demo-down                # keeps demo volumes and $(DEMO_ENV_FILE)"

demo-key:
	@$(MAKE) --no-print-directory demo-env
	@set -eu; \
	case "$(DEMO_USER)" in \
		alice) key_name=DEMO_SEED_API_KEY_ALICE ;; \
		bob) key_name=DEMO_SEED_API_KEY_BOB ;; \
		*) echo "error: DEMO_USER must be alice or bob" >&2; exit 2 ;; \
	esac; \
	value=$$(sed -n "s/^$${key_name}=//p" "$(DEMO_ENV_FILE)" | tail -n 1); \
	[ -n "$$value" ] || { echo "error: missing $$key_name in $(DEMO_ENV_FILE)" >&2; exit 1; }; \
	printf '%s\n' "$$value"

demo-ps:
	@if [ -f "$(DEMO_ENV_FILE)" ]; then $(DEMO_COMPOSE) ps; else $(DEMO_COMPOSE_OFFLINE) ps; fi

demo-logs:
	@if [ -f "$(DEMO_ENV_FILE)" ]; then $(DEMO_COMPOSE) logs --tail=200 $(SERVICE); else $(DEMO_COMPOSE_OFFLINE) logs --tail=200 $(SERVICE); fi

demo-down:
	@if [ -f "$(DEMO_ENV_FILE)" ]; then $(DEMO_COMPOSE) down; else $(DEMO_COMPOSE_OFFLINE) down; fi
