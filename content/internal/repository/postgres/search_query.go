package postgres

const searchItemsQuery = `
	WITH q AS NOT MATERIALIZED (
		SELECT pg_catalog.casefold($2::text COLLATE pg_catalog."pg_unicode_fast") AS exact,
			pg_catalog.casefold($3::text COLLATE pg_catalog."pg_unicode_fast") AS prefix,
			pg_catalog.casefold($4::text COLLATE pg_catalog."pg_unicode_fast") AS substring,
			plainto_tsquery('pg_catalog.simple', $2) AS simple,
			plainto_tsquery('pg_catalog.russian', $2) AS ru,
			plainto_tsquery('pg_catalog.english', $2) AS en
	), title_matches AS (
		SELECT i.id, i.last_captured_at, CASE
			WHEN pg_catalog.casefold(i.display_title COLLATE pg_catalog."pg_unicode_fast") = q.exact THEN 1
			WHEN pg_catalog.casefold(i.display_title COLLATE pg_catalog."pg_unicode_fast") LIKE q.prefix ESCAPE '\' THEN 2
			ELSE 3 END AS tier
		FROM content.items i CROSS JOIN q
		WHERE i.owner_id = $1 AND i.display_title IS NOT NULL AND (
			pg_catalog.casefold(i.display_title COLLATE pg_catalog."pg_unicode_fast") LIKE q.prefix ESCAPE '\'
			OR (NOT $5 AND pg_catalog.casefold(i.display_title COLLATE pg_catalog."pg_unicode_fast") LIKE q.substring ESCAPE '\'))
		UNION ALL
		SELECT i.id, i.last_captured_at, CASE
			WHEN pg_catalog.casefold(e.title COLLATE pg_catalog."pg_unicode_fast") = q.exact THEN 1
			WHEN pg_catalog.casefold(e.title COLLATE pg_catalog."pg_unicode_fast") LIKE q.prefix ESCAPE '\' THEN 2
			ELSE 3 END AS tier
		FROM content.item_enrichments e JOIN content.items i ON i.id = e.item_id CROSS JOIN q
		WHERE i.owner_id = $1 AND e.title IS NOT NULL AND (
			pg_catalog.casefold(e.title COLLATE pg_catalog."pg_unicode_fast") LIKE q.prefix ESCAPE '\'
			OR (NOT $5 AND pg_catalog.casefold(e.title COLLATE pg_catalog."pg_unicode_fast") LIKE q.substring ESCAPE '\'))
	), title_best AS MATERIALIZED (
		SELECT id, last_captured_at, min(tier) AS tier
		FROM title_matches GROUP BY id, last_captured_at
	), title_page AS MATERIALIZED (
		SELECT id, last_captured_at, tier
		FROM title_best
		WHERE ($6::integer IS NULL OR tier > $6 OR
			(tier = $6 AND (last_captured_at, id) < ($7, $8)))
		ORDER BY tier ASC, last_captured_at DESC, id DESC
		LIMIT $9
	), need_more AS MATERIALIZED (
		SELECT NOT $5 AND count(*) < $9 AS needed FROM title_page
	), matches AS (
		SELECT id, last_captured_at, tier
		FROM title_best WHERE (SELECT needed FROM need_more)
		UNION ALL
		SELECT i.id, i.last_captured_at, (CASE i.source_type WHEN 'text' THEN 4 ELSE 7 END) + CASE
			WHEN pg_catalog.casefold((CASE i.source_type WHEN 'url' THEN i.original_url ELSE i.source_text END)
				COLLATE pg_catalog."pg_unicode_fast") = q.exact THEN 0
			WHEN pg_catalog.casefold((CASE i.source_type WHEN 'url' THEN i.original_url ELSE i.source_text END)
				COLLATE pg_catalog."pg_unicode_fast") LIKE q.prefix ESCAPE '\' THEN 1
			ELSE 2 END AS tier
		FROM content.items i CROSS JOIN q
		WHERE i.owner_id = $1 AND (SELECT needed FROM need_more) AND
			pg_catalog.casefold((CASE i.source_type WHEN 'url' THEN i.original_url ELSE i.source_text END)
				COLLATE pg_catalog."pg_unicode_fast") LIKE q.substring ESCAPE '\'
		UNION ALL
		SELECT i.id, i.last_captured_at, 10 AS tier
		FROM content.item_enrichments e JOIN content.items i ON i.id = e.item_id CROSS JOIN q
		WHERE i.owner_id = $1 AND (SELECT needed FROM need_more) AND (
			e.description_simple @@ q.simple OR e.description_ru @@ q.ru OR e.description_en @@ q.en)
		UNION ALL
		SELECT i.id, i.last_captured_at, 11 AS tier
		FROM content.item_enrichments e JOIN content.items i ON i.id = e.item_id CROSS JOIN q
		WHERE i.owner_id = $1 AND (SELECT needed FROM need_more) AND (
			e.body_simple @@ q.simple OR e.body_ru @@ q.ru OR e.body_en @@ q.en)
	), best AS (
		SELECT id, last_captured_at, min(tier) AS tier
		FROM matches GROUP BY id, last_captured_at
	), full_page AS (
		SELECT b.id, b.last_captured_at, b.tier
		FROM best b
		WHERE ($6::integer IS NULL OR b.tier > $6 OR
			(b.tier = $6 AND (b.last_captured_at, b.id) < ($7, $8)))
		ORDER BY b.tier ASC, b.last_captured_at DESC, b.id DESC
		LIMIT $9
	), page AS MATERIALIZED (
		SELECT id, last_captured_at, tier
		FROM title_page WHERE NOT (SELECT needed FROM need_more)
		UNION ALL
		SELECT id, last_captured_at, tier FROM full_page
	)
	SELECT i.id, i.source_type, left(i.original_url, 513), left(i.source_text, 513), i.display_title,
		i.kept_at, i.review_status, i.created_at, i.updated_at, i.last_captured_at,
		i.last_captured_at AS sort_at,` + processingReadColumns + `, page.tier
	FROM page JOIN content.items i ON i.id = page.id` + processingReadJoins + `
	ORDER BY page.tier ASC, page.last_captured_at DESC, page.id DESC
`
