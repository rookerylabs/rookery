VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: web build run test vet fmt check clean cross wasm test-web e2e

web:
	npm --prefix web ci
	npm --prefix web run build

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o rookery ./cmd/rookery

run: build
	./rookery

test: web
	go test -race ./...

test-web:
	npm --prefix web run typecheck
	npm --prefix web run test

vet: web
	go vet ./...

fmt:
	@out=$$(gofmt -l .); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

check: web fmt vet test test-web

e2e:
	npm --prefix web run test:e2e

# Release binaries for the two architectures the PRD targets.
cross: web
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags '$(LDFLAGS)' -o dist/rookery-linux-amd64 ./cmd/rookery
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags '$(LDFLAGS)' -o dist/rookery-linux-arm64 ./cmd/rookery

# Zero-backend WebAssembly Quadlet converter for embedding on the website.
wasm:
	mkdir -p dist
	GOOS=js GOARCH=wasm go build -trimpath -ldflags '-s -w' -o dist/quadlet-convert.wasm ./cmd/quadlet-wasm
	@wasm_exec=$$(go env GOROOT)/lib/wasm/wasm_exec.js; \
	  if [ ! -f "$$wasm_exec" ]; then wasm_exec=$$(go env GOROOT)/misc/wasm/wasm_exec.js; fi; \
	  cp "$$wasm_exec" dist/wasm_exec.js

clean:
	rm -rf rookery dist web/dist web/node_modules
