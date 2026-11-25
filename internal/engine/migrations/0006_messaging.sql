-- Durable lineage and receipts for the messaging queue. No dispatch.
CREATE TABLE arclet_core.messaging_route (
  bot_id     text NOT NULL,
  channel_id text NOT NULL,
  human_id   text NOT NULL,
  session_id text NOT NULL UNIQUE REFERENCES arclet_core.session,
  enabled    boolean NOT NULL DEFAULT false,
  PRIMARY KEY (bot_id, channel_id),
  UNIQUE (bot_id, channel_id, human_id)
);

CREATE TABLE arclet_core.messaging_ingress (
  bot_id       text NOT NULL,
  channel_id   text NOT NULL,
  message_id   text NOT NULL,
  author_id    text NOT NULL,
  intent_hash  bytea NOT NULL CHECK (octet_length(intent_hash) = 32),
  root_task_id bigint NOT NULL UNIQUE REFERENCES arclet_core.task,
  PRIMARY KEY (bot_id, channel_id, message_id),
  UNIQUE (bot_id, channel_id, message_id, root_task_id),
  FOREIGN KEY (bot_id, channel_id, author_id)
    REFERENCES arclet_core.messaging_route (bot_id, channel_id, human_id)
);

ALTER TABLE arclet_core.entry ADD UNIQUE (id, task_id);
CREATE TABLE arclet_core.delivery_receipt (
  root_task_id         bigint PRIMARY KEY,
  answer_entry_id      bigint NOT NULL UNIQUE,
  bot_id               text NOT NULL,
  channel_id           text NOT NULL,
  message_id           text NOT NULL,
  op_key               text NOT NULL,
  state                text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','sent','delivered','failed')),
  send_attempts        int NOT NULL DEFAULT 0 CHECK (send_attempts BETWEEN 0 AND 3),
  readback_attempts    int NOT NULL DEFAULT 0 CHECK (readback_attempts BETWEEN 0 AND 3),
  next_due_at          timestamptz NOT NULL DEFAULT statement_timestamp(),
  deadline             timestamptz NOT NULL DEFAULT (statement_timestamp() + interval '60 seconds'),
  claim_generation     bigint,
  claim_attempt        int,
  platform_message_id  text,
  reason               text CHECK (reason IN ('route_disabled','payload_invalid','refused','retry_exhausted',
                                             'expired_unsent','send_unconfirmed','delivery_unconfirmed')),
  FOREIGN KEY (bot_id, channel_id, message_id, root_task_id)
    REFERENCES arclet_core.messaging_ingress (bot_id, channel_id, message_id, root_task_id),
  FOREIGN KEY (answer_entry_id, root_task_id) REFERENCES arclet_core.entry (id, task_id),
  CHECK ((state = 'failed') = (reason IS NOT NULL)),
  CHECK (state NOT IN ('sent','delivered') OR platform_message_id IS NOT NULL),
  CHECK (state <> 'queued' OR platform_message_id IS NULL)
);

SET LOCAL search_path = pg_catalog;
