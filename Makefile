BINARY   := csql
PKG      := ./cmd/csql
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "0.1.0-dev")
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
DATE     ?= $(shell date -u +"%Y-%m-%dT%H:%M:%SZ")
LDFLAGS  := -s -w \
	-X github.com/aBITnav/csql/internal/version.Version=$(VERSION) \
	-X github.com/aBITnav/csql/internal/version.Commit=$(COMMIT) \
	-X github.com/aBITnav/csql/internal/version.BuildDate=$(DATE)

.PHONY: build install test test-race cover vet clean

build:
	@mkdir -p bin
	go build -ldflags "$(LDFLAGS)" -o bin/$(BINARY) $(PKG)

install:
	go install -ldflags "$(LDFLAGS)" $(PKG)

vet:
	go vet ./...

test:
	go test -v ./...

test-race:
	go test -race -count=1 -cover ./...

cover:
	go test -race -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

clean:
	rm -rf bin/ dist/ coverage.out
