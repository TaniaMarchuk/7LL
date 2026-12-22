.PHONY: test cover test-integration vet build docker-up docker-down tidy

test:
	go test -race -count=1 ./...

cover:
	go test -race -count=1 -coverprofile=coverage.out ./...
	@go tool cover -func=coverage.out | awk 'END { pct=$$3; gsub(/%/, "", pct); if (pct + 0 < 80) { print "coverage " $$3 " is below required 80%"; exit 1 } print "total coverage " $$3 " (minimum 80%)" }'

test-integration:
	ZEEBE_INTEGRATION_TEST=1 go test -race -count=1 -run TestZeebeIntegration -v ./internal/workflow

vet:
	go vet ./...

build:
	go build -o bin/server ./cmd/server

tidy:
	go mod tidy

docker-up:
	docker compose up --build

docker-down:
	docker compose down -v
