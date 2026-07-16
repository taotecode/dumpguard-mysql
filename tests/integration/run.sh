#!/usr/bin/env bash
set -Eeuo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
COMPOSE_FILE="$ROOT_DIR/tests/integration/docker-compose.yml"
MYSQL_VERSION="${MYSQL_VERSION:-8.0}"
TEST_ROOT="$(mktemp -d "${TMPDIR:-/tmp}/dumpguard-integration.XXXXXX")"
PROJECT="dumpguard-${MYSQL_VERSION//./-}-$$"

export MYSQL_VERSION
export DUMPGUARD_TEST_ROOT="$TEST_ROOT"

case "$MYSQL_VERSION" in
  5.7|8.0)
    MYSQL_IMAGE="mysql:${MYSQL_VERSION}-debian"
    ;;
  8.4)
    MYSQL_IMAGE="dumpguard-mysql-test:8.4"
    docker build --platform linux/amd64 --tag "$MYSQL_IMAGE" --file "$ROOT_DIR/tests/integration/Dockerfile.mysql84" "$ROOT_DIR/tests/integration"
    ;;
  *)
    echo "unsupported MYSQL_VERSION: $MYSQL_VERSION" >&2
    exit 2
    ;;
esac
export MYSQL_IMAGE

compose() {
  docker compose --project-name "$PROJECT" --file "$COMPOSE_FILE" "$@"
}

cleanup() {
  local status=$?
  trap - EXIT
  if (( status != 0 )); then
    compose logs --no-color mysql >&2 || true
  fi
  compose down --volumes --remove-orphans >/dev/null 2>&1 || true
  rm -rf "$TEST_ROOT"
  exit "$status"
}
trap cleanup EXIT

for command in docker jq go; do
  if ! command -v "$command" >/dev/null 2>&1; then
    echo "required command not found: $command" >&2
    exit 1
  fi
done

cp "$ROOT_DIR/tests/integration/fixtures/schema.sql" "$TEST_ROOT/schema.sql"
cp "$ROOT_DIR/tests/integration/fixtures/seed.sql" "$TEST_ROOT/seed.sql"

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$TEST_ROOT/dumpguard" "$ROOT_DIR/cmd/dumpguard"
chmod 0755 "$TEST_ROOT/dumpguard"

umask 077
cat >"$TEST_ROOT/client.cnf" <<'EOF'
[client]
user=root
password="dumpguard-integration-password"
host=127.0.0.1
EOF
cat >"$TEST_ROOT/config.yaml" <<'EOF'
database:
  host: 127.0.0.1
  port: 3306
  user: root
  name: app
credentials:
  file: /dumpguard/client.cnf
backup:
  root: /var/lib/dumpguard/backups
  retention_days: 0
restore:
  create_pre_backup: false
pitr:
  binlog_dir: /var/lib/mysql
commands:
  mysql: mysql
  mysqldump: mysqldump
  mysqlbinlog: mysqlbinlog
logging:
  level: info
EOF

compose up --detach --wait mysql
compose exec -T mysql chmod 0700 /var/lib/dumpguard/backups

compose exec -T mysql mysql --defaults-extra-file=/dumpguard/client.cnf <"$TEST_ROOT/schema.sql"
compose exec -T mysql mysql --defaults-extra-file=/dumpguard/client.cnf <"$TEST_ROOT/seed.sql"

backup_json="$(compose exec -T mysql /dumpguard/dumpguard --config /dumpguard/config.yaml --json backup)"
archive_path="$(jq -er '.items[0].archive' <<<"$backup_json")"

sleep 2
from_time="$(compose exec -T mysql date -u '+%Y-%m-%dT%H:%M:%SZ' | tr -d '\r')"
sleep 2
compose exec -T mysql mysql --defaults-extra-file=/dumpguard/client.cnf --execute="INSERT INTO app.items (id, name) VALUES (2, 'pitr-record'); FLUSH LOGS;"
sleep 2
to_time="$(compose exec -T mysql date -u '+%Y-%m-%dT%H:%M:%SZ' | tr -d '\r')"

compose exec -T mysql mysql --defaults-extra-file=/dumpguard/client.cnf --execute="DROP DATABASE app;"
compose exec -T mysql /dumpguard/dumpguard --config /dumpguard/config.yaml --json restore --yes --backup "$archive_path" >/dev/null

base_count="$(compose exec -T mysql mysql --defaults-extra-file=/dumpguard/client.cnf --batch --skip-column-names --execute="SELECT COUNT(*) FROM app.items" | tr -d '\r')"
if [[ "$base_count" != "1" ]]; then
  echo "restore verification failed: expected 1 row, got $base_count" >&2
  exit 1
fi

preview_json="$(compose exec -T mysql /dumpguard/dumpguard --config /dumpguard/config.yaml --json pitr preview --from "$from_time" --to "$to_time")"
sql_file="$(jq -er '.sql_file' <<<"$preview_json")"
sql_sha256="$(jq -er '.sql_sha256' <<<"$preview_json")"
compose exec -T mysql /dumpguard/dumpguard --config /dumpguard/config.yaml --json pitr apply --yes --sql-file "$sql_file" --sha256 "$sql_sha256" >/dev/null

rows="$(compose exec -T mysql mysql --defaults-extra-file=/dumpguard/client.cnf --batch --skip-column-names --execute="SELECT CONCAT(id, ':', name) FROM app.items ORDER BY id" | tr -d '\r')"
expected_rows=$'1:base-record\n2:pitr-record'
if [[ "$rows" != "$expected_rows" ]]; then
  echo "PITR verification failed" >&2
  printf 'expected:\n%s\nactual:\n%s\n' "$expected_rows" "$rows" >&2
  exit 1
fi

echo "integration tests passed for MySQL $MYSQL_VERSION"
