-- Task creation time for queue-age reporting (C4).
ALTER TABLE arclet_core.task ADD COLUMN created_at timestamptz NOT NULL DEFAULT clock_timestamp();
SET LOCAL search_path = pg_catalog;
