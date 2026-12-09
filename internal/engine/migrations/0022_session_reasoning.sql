CREATE TABLE arclet_core.session_reasoning (
  session_id text PRIMARY KEY REFERENCES arclet_core.session(id) ON DELETE CASCADE,
  effort text NOT NULL CHECK (effort COLLATE "C" ~ '^[a-z]{1,16}$' AND effort <> 'default')
);
