APP := dumpguard
VERSION ?= dev
COMMIT ?= unknown
BUILD_DATE ?= unknown
VERSION_LDFLAGS := \
	-X main.buildVersion=$(VERSION) \
	-X main.buildCommit=$(COMMIT) \
	-X main.buildDate=$(BUILD_DATE)
RELEASE_LDFLAGS := -s -w $(VERSION_LDFLAGS)

.PHONY: build release test integration clean

build:
	go build -ldflags "$(VERSION_LDFLAGS)" -o bin/$(APP) ./cmd/dumpguard

release:
	go build -ldflags "$(RELEASE_LDFLAGS)" -o bin/$(APP) ./cmd/dumpguard

test:
	go test ./...

integration:
	@for version in 5.7 8.0 8.4; do \
		MYSQL_VERSION="$$version" ./tests/integration/run.sh || exit $$?; \
	done

clean:
	rm -rf bin
