.PHONY: build web test clean

BINARY := agent-office
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//' || echo dev)

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/alexpalyan/agent-office/internal/config.Version=$(VERSION)" -o $(BINARY) ./cmd/agent-office

web:
	cd web && npm ci && npm run build && touch dist/.gitkeep

test:
	CGO_ENABLED=1 go test -race ./...

clean:
	rm -f $(BINARY)
	rm -rf web/dist/*
	touch web/dist/.gitkeep
