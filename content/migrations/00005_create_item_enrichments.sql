-- +goose Up

CREATE TABLE content.item_enrichments (
    item_id             UUID        PRIMARY KEY REFERENCES content.items (id) ON DELETE CASCADE,
    run_id              UUID        NOT NULL,
    generation          BIGINT      NOT NULL,
    result_id           UUID        NOT NULL UNIQUE,
    title               TEXT,
    description         TEXT,
    site_name           TEXT,
    author              TEXT,
    image_url           TEXT,
    favicon_url         TEXT,
    canonical_url       TEXT,
    published_at        TIMESTAMPTZ,
    plain_text          TEXT,
    metadata_available  BOOLEAN     NOT NULL,
    body_available      BOOLEAN     NOT NULL,
    text_truncated      BOOLEAN     NOT NULL,
    limitations         TEXT[]      NOT NULL DEFAULT '{}',
    extractor_version   TEXT        NOT NULL,
    processed_at        TIMESTAMPTZ NOT NULL,

    description_simple  TSVECTOR    GENERATED ALWAYS AS
        (to_tsvector('pg_catalog.simple'::regconfig, coalesce(description, ''))) STORED,
    description_ru      TSVECTOR    GENERATED ALWAYS AS
        (to_tsvector('pg_catalog.russian'::regconfig, coalesce(description, ''))) STORED,
    description_en      TSVECTOR    GENERATED ALWAYS AS
        (to_tsvector('pg_catalog.english'::regconfig, coalesce(description, ''))) STORED,
    body_simple         TSVECTOR    GENERATED ALWAYS AS
        (to_tsvector('pg_catalog.simple'::regconfig, coalesce(plain_text, ''))) STORED,
    body_ru             TSVECTOR    GENERATED ALWAYS AS
        (to_tsvector('pg_catalog.russian'::regconfig, coalesce(plain_text, ''))) STORED,
    body_en             TSVECTOR    GENERATED ALWAYS AS
        (to_tsvector('pg_catalog.english'::regconfig, coalesce(plain_text, ''))) STORED,

    CONSTRAINT item_enrichments_generation_chk CHECK (generation > 0),
    CONSTRAINT item_enrichments_title_size_chk CHECK (title IS NULL OR char_length(title) BETWEEN 1 AND 512),
    CONSTRAINT item_enrichments_description_size_chk CHECK (description IS NULL OR octet_length(description) BETWEEN 1 AND 8192),
    CONSTRAINT item_enrichments_site_name_size_chk CHECK (site_name IS NULL OR char_length(site_name) BETWEEN 1 AND 256),
    CONSTRAINT item_enrichments_author_size_chk CHECK (author IS NULL OR char_length(author) BETWEEN 1 AND 256),
    CONSTRAINT item_enrichments_image_url_size_chk CHECK (image_url IS NULL OR octet_length(image_url) BETWEEN 1 AND 4096),
    CONSTRAINT item_enrichments_favicon_url_size_chk CHECK (favicon_url IS NULL OR octet_length(favicon_url) BETWEEN 1 AND 4096),
    CONSTRAINT item_enrichments_canonical_url_size_chk CHECK (canonical_url IS NULL OR octet_length(canonical_url) BETWEEN 1 AND 4096),
    CONSTRAINT item_enrichments_text_size_chk CHECK (plain_text IS NULL OR octet_length(plain_text) BETWEEN 1 AND 262144),
    CONSTRAINT item_enrichments_extractor_version_chk CHECK (char_length(extractor_version) > 0),
    CONSTRAINT item_enrichments_limitations_chk
        CHECK (
            limitations <@ ARRAY['parser_timeout', 'parser_error', 'body_rejected', 'text_truncated']::TEXT[]
            AND array_position(limitations, NULL) IS NULL
            AND cardinality(array_positions(limitations, 'parser_timeout')) <= 1
            AND cardinality(array_positions(limitations, 'parser_error')) <= 1
            AND cardinality(array_positions(limitations, 'body_rejected')) <= 1
            AND cardinality(array_positions(limitations, 'text_truncated')) <= 1
        ),
    CONSTRAINT item_enrichments_coverage_chk
        CHECK (
            (metadata_available OR body_available)
            AND metadata_available = (
                title IS NOT NULL OR description IS NOT NULL OR site_name IS NOT NULL
                OR author IS NOT NULL OR image_url IS NOT NULL OR favicon_url IS NOT NULL
                OR canonical_url IS NOT NULL OR published_at IS NOT NULL
            )
            AND body_available = (plain_text IS NOT NULL)
            AND (NOT text_truncated OR body_available)
            AND text_truncated = ('text_truncated' = ANY (limitations))
        )
);

CREATE INDEX item_enrichments_description_fts_idx
    ON content.item_enrichments USING gin (description_simple, description_ru, description_en);

CREATE INDEX item_enrichments_body_fts_idx
    ON content.item_enrichments USING gin (body_simple, body_ru, body_en);

CREATE INDEX item_enrichments_title_trgm_idx
    ON content.item_enrichments USING gin (
        pg_catalog.casefold(title COLLATE pg_catalog."pg_unicode_fast") content_extensions.gin_trgm_ops
    )
    WHERE title IS NOT NULL;

CREATE INDEX item_enrichments_title_prefix_idx
    ON content.item_enrichments (
        (pg_catalog.casefold(title COLLATE pg_catalog."pg_unicode_fast")) pg_catalog.text_pattern_ops
    )
    WHERE title IS NOT NULL;

-- +goose Down

DROP TABLE content.item_enrichments;
