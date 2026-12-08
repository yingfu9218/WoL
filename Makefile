GO ?= go
VERSION ?= 0.2.0

.PHONY: build test check
build:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o dist/wolweb-linux-amd64 .

test:
	$(GO) test -race ./...

check:
	$(GO) vet ./...
