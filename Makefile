APP := dumpguard
VERSION ?= dev
COMMIT ?= unknown
BUILD_DATE ?= unknown
VERSION_LDFLAGS := \
	-X main.buildVersion=$(VERSION) \
	-X main.buildCommit=$(COMMIT) \
	-X main.buildDate=$(BUILD_DATE)
RELEASE_LDFLAGS := -s -w $(VERSION_LDFLAGS)

.PHONY: build release test clean

build:
	go build -ldflags "$(VERSION_LDFLAGS)" -o bin/$(APP) ./cmd/dumpguard

release:
	go build -ldflags "$(RELEASE_LDFLAGS)" -o bin/$(APP) ./cmd/dumpguard

test:
	go test ./...

clean:
	rm -rf bin
