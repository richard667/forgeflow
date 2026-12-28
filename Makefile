APP_NAME := forgeflow-server
BIN_DIR := bin
TEST_TARGET ?=

.PHONY: bin web run test conformance e2e fmt check gen migrate

web:
	npm --prefix web run build

e2e: web bin
	npm --prefix web run test:e2e

bin:
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/$(APP_NAME) ./cmd/server
	go build -o $(BIN_DIR)/forgeflow-worker ./cmd/worker

run:
	./scripts/run_dev.sh

test:
	@if [ -n "$(TEST_TARGET)" ]; then \
		go test -race -count=1 $(TEST_TARGET); \
	else \
		go test -race -count=1 $$(go list ./... | grep -v '/conformance/'); \
	fi

conformance:
	go test -v -race -count=1 ./conformance/...

fmt:
	go fmt ./...

gen:
	sqlc generate
	./scripts/check_specs.sh --fix

check:
	go vet ./...
	golangci-lint run
	./scripts/check_specs.sh
	sqlc generate && git diff --exit-code dal/gen/

migrate:
	./scripts/migrate.sh
