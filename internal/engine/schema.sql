-- Spike S1 schema (ADR 0001 P2, P3). Not the final layout: no manifests,
-- documents or compatibility registry yet.
CREATE SCHEMA arclet_core;
SET search_path = arclet_core;

CREATE TABLE secrets (
  name   text PRIMARY KEY,
  sealed bytea NOT NULL CHECK (octet_length(sealed) BETWEEN 41 AND 4136)
);

CREATE TABLE session (
  id         text PRIMARY KEY,
  created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE lease (
  session_id text PRIMARY KEY REFERENCES session,
  runtime_id text,
  generation bigint NOT NULL DEFAULT 0,
  expires_at timestamptz
);

CREATE TABLE task (
  id           bigserial PRIMARY KEY,
  session_id   text NOT NULL REFERENCES session,
  parent_id    bigint REFERENCES task,
  kind         text NOT NULL,
  kind_version int NOT NULL DEFAULT 1,
  phase        int NOT NULL DEFAULT 0,
  state        text NOT NULL DEFAULT 'ready'
               CHECK (state IN ('ready','running','sleeping','waiting','done','faulted')),
  crash_count  int NOT NULL DEFAULT 0,
  input        jsonb NOT NULL DEFAULT 'null',
  checkpoint   jsonb NOT NULL DEFAULT 'null',
  result       jsonb,
  -- current or last wait; wait id = the phase that requested the sleep
  wait_signal  text,
  wake_at      timestamptz,
  wait_bind    text, -- approval: hash of the resolved arguments approved
  wait_result  text CHECK (wait_result IN ('signal','timeout','child')),
  signal_value jsonb
);
CREATE INDEX task_ready ON task (session_id, id) WHERE state = 'ready';
CREATE INDEX task_wake  ON task (session_id, wake_at) WHERE state = 'sleeping';
CREATE INDEX task_parent ON task (parent_id);

CREATE TABLE attempt (
  task_id          bigint NOT NULL REFERENCES task,
  attempt_no       int NOT NULL,
  runtime_id       text NOT NULL,
  lease_generation bigint NOT NULL,
  state            text NOT NULL CHECK (state IN ('running','done','drained','interrupted')),
  started_at       timestamptz NOT NULL DEFAULT clock_timestamp(),
  PRIMARY KEY (task_id, attempt_no)
);

CREATE TABLE submission (
  session_id   text NOT NULL REFERENCES session,
  request_id   text NOT NULL CHECK (request_id <> ''),
  payload_hash bytea NOT NULL,
  task_id      bigint NOT NULL REFERENCES task DEFERRABLE INITIALLY DEFERRED,
  PRIMARY KEY (session_id, request_id)
);

CREATE TABLE intent (
  task_id      bigint PRIMARY KEY REFERENCES task,
  tool         text NOT NULL,
  tool_version int NOT NULL,
  replay       text NOT NULL CHECK (replay IN ('safe','unsafe')),
  args         jsonb NOT NULL,
  op_key       text NOT NULL
);
CREATE FUNCTION intent_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'intent rows are immutable'; END $$;
CREATE TRIGGER intent_immutable BEFORE UPDATE OR DELETE ON intent
  FOR EACH ROW EXECUTE FUNCTION intent_immutable();

CREATE TABLE signal (
  task_id bigint NOT NULL REFERENCES task,
  wait_id int NOT NULL,
  name    text NOT NULL,
  value   jsonb NOT NULL,
  bind    text NOT NULL DEFAULT '', -- '' = unbound
  sender  text NOT NULL,
  PRIMARY KEY (task_id, wait_id, name, bind)
);

CREATE TABLE entry (
  id         bigserial PRIMARY KEY,
  session_id text NOT NULL REFERENCES session,
  task_id    bigint,
  attempt_no int,
  kind       text NOT NULL,
  body       jsonb NOT NULL,
  UNIQUE (task_id, attempt_no)
);

CREATE TABLE outbox (
  id       bigserial PRIMARY KEY,
  entry_id bigint NOT NULL REFERENCES entry
);

-- live stream document: one row per model-call attempt
CREATE TABLE live (
  task_id    bigint NOT NULL REFERENCES task,
  attempt_no int NOT NULL,
  text       text NOT NULL,
  PRIMARY KEY (task_id, attempt_no)
);

-- lane: sched (B7 durable schedules; docs/plans/schedules.md). cron '' = one-shot.
CREATE TABLE schedule (
  id          bigserial PRIMARY KEY,
  session_id  text NOT NULL REFERENCES session,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 64),
  prompt      text NOT NULL CHECK (prompt <> '' AND length(prompt) <= 16384),
  cron        text NOT NULL DEFAULT '' CHECK (length(cron) <= 128),
  tz          text NOT NULL DEFAULT 'UTC',
  next_run_at timestamptz NOT NULL,
  enabled     boolean NOT NULL DEFAULT true,
  created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
  UNIQUE (session_id, name)
);
CREATE INDEX schedule_due ON schedule (next_run_at) WHERE enabled;

-- lane: import
-- Archives are not runtime transcript events, tasks, or outbox work.
CREATE TABLE arclet_core.hermes_session (
  session_id        text PRIMARY KEY REFERENCES arclet_core.session,
  source_id         text NOT NULL UNIQUE,
  title             text NOT NULL,
  parent_source_id  text,
  parent_session_id text,
  started_at        double precision NOT NULL,
  ended_at          double precision,
  end_reason        text NOT NULL
);
CREATE TABLE arclet_core.hermes_message (
  session_id text NOT NULL REFERENCES arclet_core.hermes_session,
  source_id  bigint NOT NULL CHECK (source_id > 0),
  role       text NOT NULL,
  body       text NOT NULL CHECK (octet_length(body) BETWEEN 1 AND 16384),
  sent_at    double precision NOT NULL,
  replay     boolean NOT NULL CHECK (NOT replay OR role IN ('user', 'assistant')),
  PRIMARY KEY (session_id, source_id)
);
CREATE INDEX hermes_message_replay ON arclet_core.hermes_message (session_id, source_id) WHERE replay;

-- lane: hardening
CREATE INDEX task_history ON arclet_core.task (session_id, kind, id);
ALTER TABLE arclet_core.submission ADD CONSTRAINT submission_request_id_format
  CHECK (request_id COLLATE "C" ~ '^[A-Za-z0-9_-]{1,64}$');

-- lane: doctor (C4 `arclet status`): task creation time for queue-age reporting.
ALTER TABLE task ADD COLUMN created_at timestamptz NOT NULL DEFAULT clock_timestamp();

-- Do not leave the initialization connection on the DDL search path.
SET search_path = pg_catalog;
