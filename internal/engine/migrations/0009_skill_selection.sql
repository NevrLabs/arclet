CREATE TABLE arclet_core.session_skill (
  session_id text PRIMARY KEY REFERENCES arclet_core.session(id) ON DELETE CASCADE,
  name text,
  body text,
  CHECK (
    (name IS NULL AND body IS NULL) OR
    (name IS NOT NULL AND body IS NOT NULL AND
     name COLLATE "C" ~ '^[A-Za-z0-9_-]{1,64}$' AND octet_length(body) BETWEEN 1 AND 8192)
  )
);
