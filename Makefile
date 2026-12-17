.PHONY: init env up down migrate rollback check
GO ?= go

init: up
	$(MAKE) migrate

env:
	@set -eu; if [ ! -e .env ]; then umask 077; set -C; \
		pg=$$(openssl rand -hex 24); mq=$$(openssl rand -hex 24); \
		printf 'POSTGRES_PASSWORD=%s\nRABBITMQ_DEFAULT_PASS=%s\n' "$$pg" "$$mq" > .env; fi

up: env
	docker compose up -d --wait

down:
	docker compose down

migrate rollback:
	@set -a; . ./.env && $(GO) run ./cmd/migrate $(if $(filter migrate,$@),up,down)

check:
	$(GO) test ./...
	$(GO) test -race ./...
	$(GO) vet ./...

.PHONY: integration
integration:
	cat internal/db/migrations/000001_init.up.sql internal/db/migrations_test.sql \
		internal/db/migrations/000001_init.down.sql | \
		docker compose exec -T postgres psql -X -v ON_ERROR_STOP=1 -U opsdesk \
		-c 'BEGIN; CREATE SCHEMA migration_test; SET LOCAL search_path = migration_test' \
		-f - -c 'DROP SCHEMA migration_test RESTRICT; ROLLBACK'

.PHONY: package
package:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -o bin/migrate ./cmd/migrate
	tar -czf bin/opsdesk-migrate.tar.gz internal/db/migrations -C bin migrate
	cd bin && sha256sum opsdesk-migrate.tar.gz > opsdesk-migrate.tar.gz.sha256
