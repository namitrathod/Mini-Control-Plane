.PHONY: run test tidy build

run:
	go run ./cmd/mcp

test:
	go test ./...

tidy:
	go mod tidy

build:
	go build -o bin/mcp ./cmd/mcp
