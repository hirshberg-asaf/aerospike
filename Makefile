COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
LDFLAGS := -X main.gitCommit=$(COMMIT)
LINUX   := GOOS=linux GOARCH=amd64 CGO_ENABLED=0

.PHONY: build build-linux test build-integration-test build-spike lint dist clean

build:
	go build -ldflags "$(LDFLAGS)" -o bin/recsvc ./cmd/recsvc

build-linux:
	$(LINUX) go build -trimpath -ldflags "$(LDFLAGS)" -o bin/recsvc-linux-amd64 ./cmd/recsvc

test:
	go test ./...

build-integration-test:
	$(LINUX) go test -c -trimpath -tags integration -o bin/integration.test ./internal/store

build-spike:
	$(LINUX) go build -trimpath -o bin/spike-linux-amd64 ./cmd/spike

lint:
	go vet ./...
	go vet -tags integration ./...

# Copies the linux binaries into the tracked dist/ so a git clone on the client machine has them.
dist: build-linux build-integration-test build-spike
	mkdir -p dist
	cp bin/recsvc-linux-amd64 dist/
	cp bin/integration.test dist/integration-test-linux-amd64
	cp bin/spike-linux-amd64 dist/

clean:
	rm -rf bin
