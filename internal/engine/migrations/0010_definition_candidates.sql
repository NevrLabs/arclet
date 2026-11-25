CREATE TABLE arclet_core.definition_candidate (
  id text PRIMARY KEY CHECK (id COLLATE "C" ~ '^[0-9a-f]{64}$'),
  kind text NOT NULL CHECK (kind IN ('skill', 'memory', 'user', 'soul', 'provider', 'mcp', 'cron')),
  payload jsonb NOT NULL CHECK (jsonb_typeof(payload) = 'object' AND octet_length(payload::text) <= 65536),
  activated_memory_id bigint CHECK (
    activated_memory_id IS NULL OR (kind IN ('memory', 'user') AND activated_memory_id > 0))
);
