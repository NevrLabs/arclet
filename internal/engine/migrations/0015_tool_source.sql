CREATE TABLE arclet_core.tool_source (
  name text PRIMARY KEY CHECK (name COLLATE "C" ~ '^[a-z0-9-]{1,32}$'),
  config jsonb NOT NULL,
  updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
