.PHONY: init env up down migrate rollback seed ingest api worker web-dev web-check check integration acceptance package
GO ?= go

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
