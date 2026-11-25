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
