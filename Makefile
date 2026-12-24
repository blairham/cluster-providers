.PHONY: all build test fmt vet tidy clean check

all: build

build:
	go build ./...

test:
	go test -race ./...

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	go vet ./...

tidy:
	go mod tidy

clean:
	go clean -testcache

check: vet test
