#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SERVICE="${1:-all}"
PUBLIC_FETCH="${2:-false}"

case "$SERVICE" in
  all) test_services="processing content identity delivery" ;;
  processing|content|identity|delivery) test_services="$SERVICE" ;;
  *)
    echo "SERVICE must be all, processing, content, identity or delivery" >&2
    exit 1
    ;;
esac

ENVDIR="$ROOT_DIR/deploy/env"
set -a
# shellcheck source=/dev/null
. "$ENVDIR/content.env"
# shellcheck source=/dev/null
. "$ENVDIR/identity.env"
# shellcheck source=/dev/null
. "$ENVDIR/delivery.env"
# shellcheck source=/dev/null
. "$ENVDIR/processing.env"
set +a

COMPOSE=(
  docker compose
  --env-file "$ENVDIR/core.env"
  --env-file "$ENVDIR/content.env"
  --env-file "$ENVDIR/delivery.env"
  --env-file "$ENVDIR/identity.env"
  --env-file "$ENVDIR/processing.env"
  -f "$ROOT_DIR/compose.yml"
)

export COMPOSE_PROJECT_NAME="relay-db-test-${GITHUB_RUN_ID:-local}-$$"
export POSTGRES_BIND_HOST=127.0.0.1
export POSTGRES_EXTERNAL_PORT=0
export KAFKA_BIND_HOST=127.0.0.1
export KAFKA_EXTERNAL_PORT
if [[ -z ${KAFKA_EXTERNAL_PORT:-} ]]; then
  KAFKA_EXTERNAL_PORT=$(python3 "$ROOT_DIR/tests/e2e/ports.py")
fi

work_dir=$(mktemp -d "${TMPDIR:-/tmp}/relay-db-test.XXXXXX")
test_override="$work_dir/override.yml"
cleanup() {
  if [[ -f "$test_override" ]]; then
    "${COMPOSE[@]}" -f "$test_override" --profile mail down --volumes --remove-orphans || true
  fi
  rm -rf "$work_dir"
}
trap cleanup EXIT

cat > "$test_override" <<'YAML'
services:
  mailpit:
    profiles: []
    ports: !override
      - "127.0.0.1::8025"
      - "127.0.0.1::1025"
  redis:
    networks: !override [relay-net]
    ports:
      - "127.0.0.1::6379"
  kafka:
    environment:
      KAFKA_HEAP_OPTS: "-Xms256m -Xmx512m"
YAML

"${COMPOSE[@]}" -f "$test_override" --profile mail up -d --wait --wait-timeout 180 postgres redis mailpit kafka
"${COMPOSE[@]}" -f "$test_override" --profile mail run --rm db-bootstrap
"${COMPOSE[@]}" -f "$test_override" run --rm kafka-init
for service in $test_services; do
  "${COMPOSE[@]}" -f "$test_override" --profile mail run --rm --build "$service-migrate"
done

port=$("${COMPOSE[@]}" -f "$test_override" --profile mail port postgres 5432 | sed 's/.*://')
redis_port=$("${COMPOSE[@]}" -f "$test_override" --profile mail port redis 6379 | sed 's/.*://')
test "$redis_port" -gt 0
export RELAY_IDENTITY_TEST_REDIS_URL="redis://127.0.0.1:$redis_port/0"
export RELAY_CONTENT_TEST_REDIS_URL="$RELAY_IDENTITY_TEST_REDIS_URL"

smtp_port=$("${COMPOSE[@]}" -f "$test_override" --profile mail port mailpit 1025 | sed 's/.*://')
mail_port=$("${COMPOSE[@]}" -f "$test_override" --profile mail port mailpit 8025 | sed 's/.*://')
export RELAY_IDENTITY_TEST_SMTP_ADDR="127.0.0.1:$smtp_port"
export RELAY_IDENTITY_TEST_MAILPIT_URL="http://127.0.0.1:$mail_port"
export RELAY_CONTENT_TEST_KAFKA_BROKERS="127.0.0.1:$KAFKA_EXTERNAL_PORT"
export RELAY_PROCESSING_TEST_KAFKA_BROKERS="$RELAY_CONTENT_TEST_KAFKA_BROKERS"
export RELAY_DELIVERY_TEST_KAFKA_BROKERS="$RELAY_CONTENT_TEST_KAFKA_BROKERS"
export PGHOST=127.0.0.1 PGPORT="$port"

if [[ "$SERVICE" == all ]]; then
  (
    export PGUSER="$CONTENT_APP_USER" PGPASSWORD="$CONTENT_APP_PASSWORD" PGDATABASE="$CONTENT_DB"
    export RELAY_CONTENT_TEST_DATABASE_URL="host=$PGHOST port=$PGPORT sslmode=disable"
    RELAY_PROCESSING_TEST_DATABASE_URL=$(python3 - <<'PY'
import os
from urllib.parse import quote

user, password, database = (quote(os.environ[name], safe="") for name in (
    "PROCESSING_APP_USER", "PROCESSING_APP_PASSWORD", "PROCESSING_DB"
))
print(f"postgresql://{user}:{password}@{os.environ['PGHOST']}:{os.environ['PGPORT']}/{database}?sslmode=disable")
PY
    )
    export RELAY_PROCESSING_TEST_DATABASE_URL
    task test:component SERVICE=content TAGS=component,workflow RUN='^TestCaptureProcessing(RepublishRecovery|Worker)Boundary$'
    if [[ "$PUBLIC_FETCH" == true ]]; then
      task test:component SERVICE=content TAGS=component,workflow,publicfetch RUN='^TestCaptureProcessingReadyBoundary$'
    fi
  )
fi

for service in $test_services; do
  case "$service" in
    processing)
      export PGUSER="$PROCESSING_APP_USER" PGPASSWORD="$PROCESSING_APP_PASSWORD" PGDATABASE="$PROCESSING_DB"
      export RELAY_PROCESSING_TEST_DATABASE_URL="host=127.0.0.1 port=$port sslmode=disable"
      ;;
    content)
      export PGUSER="$CONTENT_APP_USER" PGPASSWORD="$CONTENT_APP_PASSWORD" PGDATABASE="$CONTENT_DB"
      export RELAY_CONTENT_TEST_DATABASE_URL="host=127.0.0.1 port=$port sslmode=disable"
      ;;
    delivery)
      export PGUSER="$DELIVERY_APP_USER" PGPASSWORD="$DELIVERY_APP_PASSWORD" PGDATABASE="$DELIVERY_DB"
      export RELAY_DELIVERY_TEST_DATABASE_URL="host=127.0.0.1 port=$port sslmode=disable"
      ;;
    identity)
      export PGUSER="$IDENTITY_APP_USER" PGPASSWORD="$IDENTITY_APP_PASSWORD" PGDATABASE="$IDENTITY_DB"
      export RELAY_IDENTITY_TEST_DATABASE_URL="host=127.0.0.1 port=$port sslmode=disable"
      ;;
  esac
  task test:integration SERVICE="$service"
  task test:component SERVICE="$service"
done
