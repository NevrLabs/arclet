CREATE TABLE arclet_core.session_model (
  session_id text PRIMARY KEY REFERENCES arclet_core.session(id) ON DELETE CASCADE,
  provider_id text NOT NULL CHECK (provider_id COLLATE "C" ~ '^[A-Za-z0-9_-]{1,64}$'),
  model_id text NOT NULL CHECK (model_id COLLATE "C" ~ '^[!-~]{1,128}$')
);
