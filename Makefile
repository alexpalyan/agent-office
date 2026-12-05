.PHONY: build web test clean

BINARY := agent-office

build: web
	CGO_ENABLED=0 go build -trimpath -o $(BINARY) ./cmd/agent-office

web:
	cd web && npm ci && npm run build && touch dist/.gitkeep

test:
	CGO_ENABLED=1 go test -race ./...

clean:
	rm -f $(BINARY)
	rm -rf web/dist/*
	touch web/dist/.gitkeep
