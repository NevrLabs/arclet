CREATE TABLE arclet_core.standing_memory (
  singleton boolean PRIMARY KEY CHECK (singleton),
  scope bytea NOT NULL CHECK (octet_length(scope) = 32),
  revision bigint NOT NULL DEFAULT 0 CHECK (revision >= 0),
  entries jsonb NOT NULL DEFAULT '[]' CHECK (
    CASE WHEN jsonb_typeof(entries) = 'array'
      THEN jsonb_array_length(entries) <= 32 AND octet_length(entries::text) <= 32768
      ELSE false END)
);
