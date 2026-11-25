-- Workspace intents from this migration get their order under the workspace
-- lock, not from task allocation (tasks can execute out of ID order).
CREATE SEQUENCE arclet_core.workspace_write_order;
ALTER TABLE arclet_core.intent ADD COLUMN workspace_order bigint
  CHECK (workspace_order IS NULL OR workspace_order > 0);
ALTER TABLE arclet_core.intent ADD UNIQUE (op_key);

CREATE TABLE arclet_core.workspace_undo (
  op_key text PRIMARY KEY REFERENCES arclet_core.intent(op_key) CHECK (octet_length(op_key) BETWEEN 3 AND 84),
  version int NOT NULL DEFAULT 1 CHECK (version = 1),
  install_scope text NOT NULL CHECK (install_scope COLLATE "C" ~ '^[0-9a-f]{64}$'),
  root_scope text NOT NULL CHECK (octet_length(root_scope) BETWEEN 1 AND 1024),
  path text NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 256),
  pre_absent bool NOT NULL,
  pre_bytes bytea,
  pre_mode int,
  pre_uid bigint,
  pre_gid bigint,
  pre_stamp text,
  post_sha256 text NOT NULL CHECK (post_sha256 COLLATE "C" ~ '^[0-9a-f]{64}$'),
  -- The stage identity is recorded before rename. The settled stamp also
  -- records timestamps so a same-byte edit or replacement cannot be undone.
  apply_stage text CHECK (octet_length(apply_stage) BETWEEN 1 AND 96),
  post_stamp text CHECK (octet_length(post_stamp) BETWEEN 1 AND 160),
  restore_stage text CHECK (octet_length(restore_stage) BETWEEN 1 AND 96),
  disposition text NOT NULL DEFAULT 'pending' CHECK (disposition IN ('pending','applied','restoring','restored')),
  created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  settled_at timestamptz,
  CHECK ((pre_absent AND pre_bytes IS NULL AND pre_mode IS NULL AND pre_uid IS NULL AND pre_gid IS NULL AND pre_stamp IS NULL)
    OR (NOT pre_absent AND pre_bytes IS NOT NULL AND octet_length(pre_bytes) <= 1048576
      AND pre_mode IS NOT NULL AND pre_mode BETWEEN 0 AND 511
      AND pre_uid IS NOT NULL AND pre_uid BETWEEN 0 AND 4294967295
      AND pre_gid IS NOT NULL AND pre_gid BETWEEN 0 AND 4294967295
      AND pre_stamp IS NOT NULL AND octet_length(pre_stamp) BETWEEN 1 AND 160)),
  CHECK ((disposition = 'pending' AND post_stamp IS NULL AND settled_at IS NULL)
    OR (disposition <> 'pending' AND apply_stage IS NOT NULL AND post_stamp IS NOT NULL
      AND ((disposition = 'restoring') = (settled_at IS NULL)))),
  CHECK (restore_stage IS NULL OR (NOT pre_absent AND disposition IN ('restoring','restored')))
);
CREATE INDEX workspace_undo_scope ON arclet_core.workspace_undo (install_scope, root_scope, disposition);
