APP := dumpguard
VERSION ?= dev
COMMIT ?= unknown
BUILD_DATE ?= unknown
VERSION_LDFLAGS := \
	-X main.buildVersion=$(VERSION) \
	-X main.buildCommit=$(COMMIT) \
	-X main.buildDate=$(BUILD_DATE)
RELEASE_LDFLAGS := -s -w $(VERSION_LDFLAGS)

.PHONY: build release test integration check-docs check-release-notes check-repo clean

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

check-docs:
	@./scripts/check-docs.sh
	@./scripts/test-extract-release-notes.sh

check-release-notes:
	@./scripts/extract-release-notes.sh "$(VERSION)" >/dev/null
	@echo "release notes passed for $(VERSION)"

check-repo:
	@test -f LICENSE
	@test -f .github/workflows/ci.yml
	@test -f .goreleaser.yaml
	@for file in run_mysql_backup.sh sql_backups.sh sql_restore.sh sql_binlog_restore.sh sql_list_backups.sh example.config.ini .DS_Store; do \
		test ! -e "$$file" || { echo "legacy file remains: $$file" >&2; exit 1; }; \
	done
	@! git ls-files | rg '(^|/)\.DS_Store$$'
	@! git grep -Il "$$(printf '\r')" -- '*.go' '*.md'
	@go test ./...
	@echo "repository checks passed"

clean:
	rm -rf bin
