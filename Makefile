APP_NAME := forgeflow-server
BIN_DIR := bin
TEST_TARGET ?= ./...

.PHONY: bin web run test conformance fmt check gen migrate

web:
	npm --prefix web run build

bin:
	@mkdir -p $(BIN_DIR)
	go build -o $(BIN_DIR)/$(APP_NAME) ./cmd/server

run:
	./scripts/run_dev.sh

test:
	go test -race -count=1 $(TEST_TARGET)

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
