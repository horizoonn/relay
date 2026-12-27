# Relay

Relay — Go backend для быстрого сохранения цифровых материалов (URL, текст, в дальнейших этапах — изображения, PDF и файлы), поиска, возврата через `Later` и доставки между собственными устройствами.

## Архитектура

Репозиторий организован как multi-module Go workspace (`go.work`) без корневого `go.mod`:

| Модуль | Ответственность |
|---|---|
| `identity/` | Регистрация, вход (Argon2id), локально проверяемые Ed25519 JWT access cookies, rotating refresh sessions, email verification / password reset |
| `content/` | Capture (URL/Text), идемпотентность, Keep/ReviewStatus (`Library`/`Later`/`Recent`), Search, Transactional Outbox, внутренние gRPC для Processing и Delivery |
| `processing/` | Kafka ingestion + Inbox, River durable jobs, SSRF-hardened URL fetch (`webfetch`), изолированный HTML parser (`parserprocess`), reconciliation и retention |
| `delivery/` | Регистрация клиентов, Send / Inbox / ACK / Dismiss, SSE-поток с heartbeat и завершением по `exp`, Kafka lifecycle consumer и reconciliation |
| `shared/` | Машинные контракты OpenAPI, Protobuf и JSON Schema событий + generated wire-типы |
| `platform/` | Общие технические пакеты (`postgres`, `redis`, `ratelimit`, `logger`, `httpmiddleware`, `security/accessjwt`) |

У каждого сервиса собственная база PostgreSQL, отдельная схема, отдельная роль мигратора и DML-only роль приложения (`deploy/postgres/verify-isolation.sh`).

## Текущий статус реализации

- **Реализовано:** Stage 0 (каркас, Compose, изоляция БД, CI), Stage 1 (Identity, Content URL/Text Capture, Keep/Later/Recent/Search/Delete), Stage 2 (Outbox/Kafka, Processing Inbox + River + URL enrichment + Retry + reconciliation + retention + метрики), Stage 5 (Delivery: клиенты, Send, Inbox, SSE, ACK, offline/reconnect для URL/Text).
- **В следующих этапах:** Stage 3 (Images/S3, OCR, Scheduled Later, минимальный Web UI), Stage 4 (Action, Spaces, PDF/файлы, квоты и retention бинарных объектов), Stage 6 (проверенный production выпуск, backup/restore drill, нагрузочные измерения).

## Быстрый старт

Для запуска нужны Go (версия из `go.work`), [Task](https://taskfile.dev/), Docker Compose V2, Node.js 22.12+ (для Redocly) и Python 3 (для HTTPS/Compose E2E).

```bash
# 1. Инициализировать локальные deploy/env/*.env из шаблонов (заполните пустые секреты перед запуском)
task env:init

# 2. Сгенерировать локальный ключ Identity и локальный TLS-сертификат для Nginx
bash deploy/proxy/generate-local-key.sh
bash deploy/proxy/generate-local-cert.sh

# 3. Поднять инфраструктуру (PostgreSQL, Redis, Kafka, Kafka UI на :8085), создать роли и прогнать миграции
task stack:up

# 4. Поднять Identity с Mailpit и контур Content + Processing + Delivery
task identity:up
task workflow:up

# 5. Поднять HTTPS-вход для API
task proxy:up
```

Content принимает запросы Processing и Delivery на одном gRPC-порту `9090`. Для каждого сервиса нужен отдельный токен. В локальном окружении они задаются через `RELAY_PROCESSING_TOKEN` и `RELAY_DELIVERY_TOKEN`.

После пяти отклонений результата со стороны Content сервис Processing приостанавливает его доставку. После устранения причины команда `task processing:resume RESULT_ID=<uuid>` возвращает результат в очередь при следующей сверке.

Очистка истории Delivery по умолчанию отключена. В `deploy/env/delivery.env` можно задать `DELIVERY_HISTORY_RETENTION=720h` для хранения истории в течение 30 дней. Минимальный ненулевой срок равен семи дням.

## Проверки

```bash
task fmt:check          # Проверка форматирования (gofumpt + gci)
task lint               # Линтеры (.golangci.yml) по всем модулям, включая integration/component
task lint:workflows     # Проверка GitHub Actions через actionlint
task vet                # go vet по всем модулям и build-tagged тестам
task test:race          # Unit-тесты с -race -shuffle=on
task contracts:lint     # Redocly + buf lint
task vuln               # govulncheck по всем 6 модулям
task test:infra         # Bootstrap БД, двойной прогон миграций, изоляция ролей и privacy-тест Nginx
task test:db            # Integration + component тесты на изолированных PG/Kafka/Redis/Mailpit
task test:e2e           # HTTPS E2E сценарии Identity, Content и Account (Mailpit)
task test:e2e:delivery  # HTTPS E2E сценарии Delivery + SSE
task test:e2e:processing # Runtime E2E: Content -> Kafka -> Processing -> Content + shutdown/recovery
```
