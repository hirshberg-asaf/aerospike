COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X main.gitCommit=$(COMMIT)
LINUX   := GOOS=linux GOARCH=amd64 CGO_ENABLED=0

.PHONY: build build-linux test build-integration-test build-spike lint clean

build:
	go build -ldflags "$(LDFLAGS)" -o bin/recsvc ./cmd/recsvc

build-linux:
	$(LINUX) go build -ldflags "$(LDFLAGS)" -o bin/recsvc-linux-amd64 ./cmd/recsvc

test:
	go test ./...

build-integration-test:
	$(LINUX) go test -c -tags integration -o bin/integration.test ./internal/store

build-spike:
	$(LINUX) go build -o bin/spike-linux-amd64 ./cmd/spike

lint:
	go vet ./...
	go vet -tags integration ./...

clean:
	rm -rf bin
