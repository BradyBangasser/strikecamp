.PHONY: build test test-integration vet clean

build:
	CGO_ENABLED=0 go build -o bin/camp ./cmd/camp

vet:
	go vet ./...
	go vet -tags integration ./test/integration

test: vet
	go test ./...

test-integration: vet
	go test -tags integration -count=1 -timeout 30m -v ./test/integration

clean:
	go clean && rm -rf bin
