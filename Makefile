.PHONY: all build test fmt vet tidy clean check

# The repository holds more than one Go module: the main one and those that
# carry heavy dependencies (the Helm SDK), so a consumer of the main module
# never pulls them. Every target runs in each.
MODULES := . chart vcluster k3s eks kube addons/chaosmesh plugin runtime \
	plugins/k3s plugins/vcluster plugins/eks plugins/chaosmesh \
	plugins/prometheus

all: build

build:
	@for m in $(MODULES); do (cd $$m && go build ./... && go vet ./...) || exit 1; done

test:
	@for m in $(MODULES); do (cd $$m && go test -race ./...) || exit 1; done

fmt:
	go tool gofumpt -w . 2>/dev/null || gofmt -w .

vet:
	@for m in $(MODULES); do (cd $$m && go vet ./...) || exit 1; done

tidy:
	@for m in $(MODULES); do (cd $$m && go mod tidy) || exit 1; done

clean:
	go clean -testcache

check: vet test
