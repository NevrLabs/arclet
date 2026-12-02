CREATE TABLE arclet_core.session_tool_rule (
  session_id text NOT NULL REFERENCES arclet_core.session ON DELETE CASCADE,
  pattern text NOT NULL CHECK (pattern COLLATE "C" ~ '^([A-Za-z0-9_-]{1,64}|[A-Za-z0-9_-]{0,63}[*])$'),
  decision text NOT NULL CHECK (decision IN ('approved', 'denied', 'ask')),
  PRIMARY KEY (session_id, pattern)
);
