VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test run-server run-agent docker clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/loggingcamp ./cmd/loggingcamp

test:
	go vet ./...
	go test -race ./...

# Local dev: a server on :8080 and an agent on this machine reporting to it.
run-server: build
	LOGGINGCAMP_API_KEY=dev LOGGINGCAMP_UI_USERNAME=admin LOGGINGCAMP_UI_PASSWORD=dev ./bin/loggingcamp server

run-agent: build
	./bin/loggingcamp agent --server http://localhost:8080 --api-key dev

docker:
	docker build --build-arg VERSION=$(VERSION) -t loggingcamp:$(VERSION) .

clean:
	rm -rf bin
