FROM golang:1.27.5-trixie AS goose-builder

ARG GOOSE_VERSION=v3.27.3
RUN CGO_ENABLED=0 GOBIN=/out \
    go install -tags='no_clickhouse no_libsql no_mssql no_azuresql no_mysql no_sqlite3 no_vertica no_ydb' \
    github.com/pressly/goose/v3/cmd/goose@${GOOSE_VERSION}

FROM golang:1.27.5-trixie AS go-deps

WORKDIR /src

COPY processing/go.* ./processing/
COPY platform/go.* ./platform/
COPY shared/go.* ./shared/
RUN cd processing && GOWORK=off go mod download

FROM go-deps AS migrate-builder

COPY processing ./processing
COPY platform ./platform
COPY shared ./shared

ARG TARGETOS=linux
ARG TARGETARCH
RUN cd processing \
    && GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags='-s -w' -o /out/processing-river-migrate ./cmd/processing-river-migrate

FROM go-deps AS app-builder

COPY processing ./processing
COPY platform ./platform
COPY shared ./shared

ARG TARGETOS=linux
ARG TARGETARCH
RUN cd processing \
    && GOWORK=off CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags='-s -w' -o /out/processing ./cmd/processing

FROM debian:13-slim AS migrate

RUN groupadd --system app \
    && useradd --system --gid app --home-dir /app --create-home app

WORKDIR /app

COPY --from=goose-builder /out/goose /usr/local/bin/goose
COPY --from=migrate-builder /out/processing-river-migrate /app/processing-river-migrate
COPY --chown=app:app processing/run-migrations.sh /app/run-migrations
COPY --chown=app:app processing/migrations /migrations
COPY --chown=app:app deploy/postgres/run-migrations.sh /usr/local/bin/run-migrations

USER app

ENV GOOSE_MIGRATION_DIR=/migrations \
    GOOSE_TABLE=goose.goose_db_version
ENTRYPOINT ["/bin/sh", "/app/run-migrations"]

FROM debian:13-slim AS runtime

RUN apt-get update \
    && apt-get install --yes --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system app \
    && useradd --system --gid app --home-dir /app --create-home app

WORKDIR /app

COPY --from=app-builder --chown=app:app /out/processing /app/processing

USER app
ENTRYPOINT ["/app/processing"]
