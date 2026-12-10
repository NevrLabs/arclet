-- Delivery lineage: destination-bound alerts share the receipt state machine.
CREATE TABLE arclet_core.delivery_destination (
  id              bigserial PRIMARY KEY,
  name            text NOT NULL UNIQUE CHECK (name ~ '^[A-Za-z0-9_-]{1,64}$'),
  channel         text NOT NULL CHECK (channel IN ('teams')),
  bot_id          text NOT NULL,
  tenant_id       text NOT NULL CHECK (tenant_id ~ '^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$'),
  conversation_id text NOT NULL CHECK (conversation_id NOT IN ('.','..')),
  service_url     text NOT NULL,
  peer_id         text NOT NULL CHECK (peer_id <> '*' AND peer_id <> ''),
  secret_name     text NOT NULL,
  session_id      text NOT NULL UNIQUE REFERENCES arclet_core.session,
  enabled         boolean NOT NULL DEFAULT false,
  created_at      timestamptz NOT NULL DEFAULT statement_timestamp(),
  UNIQUE (bot_id, conversation_id)
);
CREATE UNIQUE INDEX delivery_destination_one_enabled ON arclet_core.delivery_destination ((true)) WHERE enabled;

ALTER TABLE arclet_core.delivery_receipt DROP CONSTRAINT delivery_receipt_pkey;
ALTER TABLE arclet_core.delivery_receipt DROP CONSTRAINT delivery_receipt_answer_entry_id_key;
ALTER TABLE arclet_core.delivery_receipt ALTER COLUMN root_task_id DROP NOT NULL;
ALTER TABLE arclet_core.delivery_receipt ALTER COLUMN answer_entry_id DROP NOT NULL;
ALTER TABLE arclet_core.delivery_receipt ALTER COLUMN bot_id DROP NOT NULL;
ALTER TABLE arclet_core.delivery_receipt ALTER COLUMN channel_id DROP NOT NULL;
ALTER TABLE arclet_core.delivery_receipt ALTER COLUMN message_id DROP NOT NULL;

ALTER TABLE arclet_core.delivery_receipt ADD COLUMN id bigserial;
ALTER TABLE arclet_core.delivery_receipt ADD PRIMARY KEY (id);
ALTER TABLE arclet_core.delivery_receipt ADD COLUMN created_at timestamptz NOT NULL DEFAULT statement_timestamp();
ALTER TABLE arclet_core.delivery_receipt ADD COLUMN origin text NOT NULL DEFAULT 'inbound';
ALTER TABLE arclet_core.delivery_receipt ADD COLUMN destination_id bigint REFERENCES arclet_core.delivery_destination;
ALTER TABLE arclet_core.schedule ADD COLUMN destination_id bigint REFERENCES arclet_core.delivery_destination ON DELETE RESTRICT;

ALTER TABLE arclet_core.delivery_receipt ADD CONSTRAINT delivery_receipt_origin_check
  CHECK (origin ~ '^(inbound|operator|schedule:[0-9]+)$');
ALTER TABLE arclet_core.delivery_receipt ADD CONSTRAINT delivery_receipt_op_key_key UNIQUE (op_key);
ALTER TABLE arclet_core.delivery_receipt ADD CONSTRAINT delivery_receipt_root_answer_pair_check
  CHECK ((root_task_id IS NULL) = (answer_entry_id IS NULL));
ALTER TABLE arclet_core.delivery_receipt ADD CONSTRAINT delivery_receipt_inbound_shape_check
  CHECK (origin <> 'inbound' OR (bot_id IS NOT NULL AND channel_id IS NOT NULL AND message_id IS NOT NULL
    AND root_task_id IS NOT NULL AND answer_entry_id IS NOT NULL));
ALTER TABLE arclet_core.delivery_receipt ADD CONSTRAINT delivery_receipt_destination_shape_check
  CHECK (origin = 'inbound' OR (bot_id IS NULL AND channel_id IS NULL AND message_id IS NULL));
ALTER TABLE arclet_core.delivery_receipt ADD CONSTRAINT delivery_receipt_destination_presence_check
  CHECK ((origin = 'inbound') = (destination_id IS NULL));

CREATE UNIQUE INDEX delivery_receipt_inbound_root_key ON arclet_core.delivery_receipt (root_task_id) WHERE origin = 'inbound';
CREATE UNIQUE INDEX delivery_receipt_inbound_answer_key ON arclet_core.delivery_receipt (answer_entry_id) WHERE origin = 'inbound';
CREATE UNIQUE INDEX delivery_receipt_schedule_root_destination_key ON arclet_core.delivery_receipt (root_task_id, destination_id) WHERE origin LIKE 'schedule:%';
