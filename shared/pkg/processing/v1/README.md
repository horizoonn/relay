# Processing Result schema v1

Этот пакет валидирует сообщения [Content Processing API](../../../proto/relay/content/processing/v1/processing.proto) и вычисляет digest результата. Будущие gRPC adapters вызывают `ValidateBeginRequest`, `ValidateStatesRequest` и `ValidateApplyRequest` до передачи сообщения в use case. Эти функции не проверяют credential, владельца или актуальность run/attempt; это отдельные границы.

`ResultDigest` сначала проверяет Result, затем возвращает SHA-256 от `CanonicalResultJSON`. `ValidateApplyRequest` требует delivery attempt, result_id и 32 байта digest, совпадающего с переданным Result. Payload и result_id сохраняются перед первым RPC; повторная delivery attempt не меняет digest.

## Канонические байты

Это собственная фиксированная форма JSON schema v1, а не RFC 8785, protojson или deterministic protobuf. Порядок верхних полей: `schema_version`, `outcome`, `metadata`, `plain_text`, `coverage`, `limitations`, `extractor_version`, `error_code`. В metadata порядок: `title`, `description`, `site_name`, `author`, `image_url`, `favicon_url`, `canonical_url`, `published_at`. В coverage: `metadata_available`, `body_available`, `text_truncated`.

- UTF-8 JSON без отступов и завершающего newline; строки экранирует `encoding/json/v2`. `<`, `>` и `&` остаются буквальными символами, без HTML escaping. Текст не обрезается, не нормализуется и не меняет переносы строк.
- Все перечисленные поля присутствуют. Отсутствующие строки/дата/plain_text/error_code представлены null. Отсутствующий metadata message и пустой metadata message дают одинаковый объект с null-полями.
- Дата — UTC RFC3339Nano. Timestamp `0001-01-01T00:00:00Z` запрещён: в Go это нулевой `time.Time`, обозначающий отсутствие даты. Outcome/error/limitations используют lowercase значения без protobuf prefix. Пустые limitations представлены `[]`; непустые сортируются лексикографически. Дубликаты и неизвестные значения не допускаются.
- `schema_version=1`. В digest не входят item/run/generation/attempt/result_id, envelope, credential или protobuf unknown fields.

Фиксированные вход, канонические байты и SHA-256 лежат в `testdata/ready.*`; тест проверяет их, перестановку limitations, unknown fields, изменение payload и повтор delivery. Изменение смысла или состава канонических полей требует новой schema version и отдельной поддержки обеими сторонами. Golden fixtures нельзя обновлять автоматически из функции, которую они проверяют.

## Ограничения

Проверяются closed enums, непустые UUID, положительные BIGINT generation/attempt, batch 1–100, UTF-8/NUL, полезность ready по coverage, отсутствие полезных данных при failed, согласованность metadata/body/truncation и payload hash. Title ограничен 512 code points; author/site_name — 256; description — 8 KiB UTF-8; metadata URL — 4 KiB, абсолютный HTTP(S) без credentials; body — 256 KiB UTF-8. Parser quality gate выполняется раньше и не подменяется этой структурной проверкой.

OpenAPI `maxLength` задаётся в code points и не заменяет указанные byte limits. Межполевые lifecycle/coverage правила принадлежат доменной модели Content; generated OpenAPI validation проверяет форму протокола.
