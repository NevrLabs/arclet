-- An empty cron expression is a one-shot schedule.
CREATE TABLE arclet_core.schedule (
  id          bigserial PRIMARY KEY,
  session_id  text NOT NULL REFERENCES arclet_core.session,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
  prompt      text NOT NULL CHECK (prompt <> '' AND length(prompt) <= 16384),
  cron        text NOT NULL DEFAULT '' CHECK (length(cron) <= 128),
  tz          text NOT NULL DEFAULT 'UTC',
  next_run_at timestamptz NOT NULL,
  enabled     boolean NOT NULL DEFAULT true,
  created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
  UNIQUE (session_id, name)
);
CREATE INDEX schedule_due ON arclet_core.schedule (next_run_at) WHERE enabled;
