VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
# The day of this commit. License keys cover versions released up to a day.
RELEASED ?= $(shell git log -1 --format=%cs 2>/dev/null)
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.released=$(RELEASED)

.PHONY: build test vulncheck notices dist run-server run-agent docker clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/loggingcamp ./cmd/loggingcamp

test:
	go vet ./...
	go test -race ./...

# govulncheck reports known security holes in the libraries and the Go
# version this code is built with. Dependabot can't see this version, so
# update it by hand under the waiting rule in CONTRIBUTING.md.
GOVULNCHECK := golang.org/x/vuln/cmd/govulncheck@v1.9.0

vulncheck:
	go run $(GOVULNCHECK) ./...

# THIRD_PARTY_NOTICES.txt lists the licenses of everything compiled into the
# binary. Run this after changing dependencies; CI fails when it's stale.
notices:
	./scripts/notices.sh

# Release archives for each CPU, plus SHA256SUMS. Each archive holds the
# program, the license, the notices, the example config and the deploy files.
# The Release workflow runs this for each version tag.
PLATFORMS := linux/amd64 linux/arm64

dist:
	rm -rf dist && mkdir -p dist
	set -e; for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; name=loggingcamp_$(VERSION)_$${os}_$${arch}; \
		mkdir -p dist/$$name; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags "$(LDFLAGS)" -o dist/$$name/loggingcamp ./cmd/loggingcamp; \
		cp -r LICENSE THIRD_PARTY_NOTICES.txt README.md loggingcamp.example.yaml deploy dist/$$name/; \
		tar -C dist --owner=0 --group=0 --numeric-owner -czf dist/$$name.tar.gz $$name; \
		rm -rf dist/$$name; \
	done
	cd dist && sha256sum *.tar.gz > SHA256SUMS

# Local dev: a server on :8080 and an agent on this machine reporting to it.
run-server: build
	LOGGINGCAMP_API_KEY=dev LOGGINGCAMP_UI_USERNAME=admin LOGGINGCAMP_UI_PASSWORD=dev ./bin/loggingcamp server

run-agent: build
	./bin/loggingcamp agent --server http://localhost:8080 --api-key dev

docker:
	docker build --build-arg VERSION=$(VERSION) --build-arg RELEASED=$(RELEASED) -t loggingcamp:$(VERSION) .

clean:
	rm -rf bin dist
