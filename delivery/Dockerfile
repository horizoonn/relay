FROM golang:1.27.5-trixie AS goose-builder

ARG GOOSE_VERSION=v3.27.3
RUN CGO_ENABLED=0 GOBIN=/out \
    go install -tags='no_clickhouse no_libsql no_mssql no_azuresql no_mysql no_sqlite3 no_vertica no_ydb' \
    github.com/pressly/goose/v3/cmd/goose@${GOOSE_VERSION}

FROM debian:13-slim AS migrate

RUN groupadd --system app \
    && useradd --system --gid app --home-dir /app --create-home app

WORKDIR /app

COPY --from=goose-builder /out/goose /usr/local/bin/goose
COPY --chown=app:app delivery/migrations /migrations
COPY --chown=app:app deploy/postgres/run-migrations.sh /usr/local/bin/run-migrations

USER app

ENV GOOSE_MIGRATION_DIR=/migrations \
    GOOSE_TABLE=goose.goose_db_version
ENTRYPOINT ["/bin/sh", "/usr/local/bin/run-migrations"]

FROM golang:1.27.5-trixie AS app-builder

WORKDIR /src

COPY delivery/go.* ./delivery/
COPY platform/go.* ./platform/
COPY shared/go.* ./shared/
RUN cd delivery && GOWORK=off go mod download

COPY shared/api/bundles/delivery.openapi.v1.bundle.yaml ./shared/api/bundles/delivery.openapi.v1.bundle.yaml

ARG OGEN_VERSION=v1.24.0
RUN cd shared && GOWORK=off go run github.com/ogen-go/ogen/cmd/ogen@${OGEN_VERSION} \
    --target ./pkg/openapi/delivery/v1 \
    --package deliveryapi \
    --clean ./api/bundles/delivery.openapi.v1.bundle.yaml

COPY delivery ./delivery
COPY platform ./platform
COPY shared ./shared

ARG TARGETOS=linux
ARG TARGETARCH
RUN cd delivery \
    && GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags='-s -w' -o /out/delivery ./cmd/delivery

FROM debian:13-slim AS runtime

RUN apt-get update \
    && apt-get install --yes --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system app \
    && useradd --system --gid app --home-dir /app --create-home app

WORKDIR /app

COPY --from=app-builder --chown=app:app /out/delivery /app/delivery

USER app
ENTRYPOINT ["/app/delivery"]
