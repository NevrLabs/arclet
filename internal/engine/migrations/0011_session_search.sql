-- Keep the expression and predicate of each index in sync with search.go.
CREATE INDEX task_search_fts ON arclet_core.task USING gin (
  to_tsvector('pg_catalog.simple'::regconfig,
    coalesce(left(CASE
      WHEN jsonb_typeof(input->'prompt') = 'string' THEN input->>'prompt'
      WHEN jsonb_typeof(input) = 'string' THEN input #>> '{}'
    END, 16384), '') ||
    coalesce(' ' || left(CASE
      WHEN state = 'done' AND jsonb_typeof(result->'text') = 'string' THEN result->>'text'
    END, 16384), ''))
) WHERE parent_id IS NULL AND kind = 'turn';

CREATE INDEX hermes_message_search_fts ON arclet_core.hermes_message USING gin (
  to_tsvector('pg_catalog.simple'::regconfig, body)
) WHERE role IN ('user', 'assistant') AND strpos(E'\n' || body, E'\n[tool calls] ') = 0;
