APP := dumpguard
VERSION ?= dev
COMMIT ?= unknown
BUILD_DATE ?= unknown
LDFLAGS := -s -w \
	-X main.buildVersion=$(VERSION) \
	-X main.buildCommit=$(COMMIT) \
	-X main.buildDate=$(BUILD_DATE)

.PHONY: build test clean

build:
	go build -ldflags "$(LDFLAGS)" -o bin/$(APP) ./cmd/dumpguard

test:
	go test ./...

clean:
	rm -rf bin
