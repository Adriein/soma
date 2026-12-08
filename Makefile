include ./app/.env

CURRENT_DIR := $(dir $(abspath $(lastword $(MAKEFILE_LIST))))
SHELL = /bin/sh
SQLITE_PATH ?= ./soma.db
DB_PATH := $(patsubst "%",%,$(SQLITE_PATH))

.PHONY: help
help:        ## Print available targets.
	@fgrep -h "##" $(MAKEFILE_LIST) | fgrep -v fgrep | sed -e 's/\\$$//' | sed -e 's/##//'

.PHONY: build
build:       ## Compile the app binary.
	@echo "Building soma"
	@go build -o ./app/soma ./app/cmd/soma

.PHONY: run
run: build   ## Compile and start the app.
	@echo "Starting soma"
	@cd ./app && ./soma

.PHONY: create-migration
create-migration:
	@echo "Creating migrations"
	@cd ./app; ./migrate create -ext sql -dir database/migrations -seq $(name)

.PHONY: migrate
migrate:     ## Apply all up migrations to SQLite database.
	@echo "Executing migrations on $(DB_PATH)"
	@cd ./app; mkdir -p "$$(dirname "$(DB_PATH)")" && \
	for f in $$(ls -1 database/migrations/*.up.sql | sort); do \
		echo "Applying $$f"; \
		sqlite3 "$(DB_PATH)" < "$$f" || exit 1; \
	done

.PHONY: rollback
rollback:    ## Rollback all down migrations on SQLite database.
	@echo "Rolling back migrations on $(DB_PATH)"
	@cd ./app; for f in $$(ls -1r database/migrations/*.down.sql); do \
		echo "Rolling back $$f"; \
		sqlite3 "$(DB_PATH)" < "$$f" || exit 1; \
	done
