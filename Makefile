.PHONY: build build-macos test test-integration vet clean

build:
	CGO_ENABLED=0 go build -o bin/camp ./cmd/camp

# macOS on Apple silicon: camp carries a Linux arm64 build of itself for
# its containers (the podman machine runs arm64 Linux).
build-macos:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o internal/flow/camp-linux-arm64 ./cmd/camp
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -o bin/camp-darwin-arm64 ./cmd/camp

vet:
	go vet ./...
	go vet -tags integration ./test/integration

test: vet
	go test ./...

test-integration: vet
	go test -tags integration -count=1 -timeout 30m -v ./test/integration

clean:
	go clean && rm -rf bin internal/flow/camp-linux-arm64
