-- S28b-1 patch journal (docs/plans/patch-tool-design.md §7.1): one logical
-- multi-file write is one intent, one header row, and one row per touched
-- file. The disposition lives on the header only — a per-file disposition
-- during the apply loop would violate the 0014 shape — and per-file
-- post_stamp is written only at the settlement transaction, never mid-apply.
-- The abandoned value exists from the start (§7.1), so no second CHECK edit.
CREATE TABLE arclet_core.workspace_patch (
  op_key text PRIMARY KEY REFERENCES arclet_core.intent(op_key) CHECK (octet_length(op_key) BETWEEN 3 AND 84),
  version int NOT NULL DEFAULT 1 CHECK (version = 1),
  install_scope text NOT NULL CHECK (install_scope COLLATE "C" ~ '^[0-9a-f]{64}$'),
  root_scope text NOT NULL CHECK (octet_length(root_scope) BETWEEN 1 AND 1024),
  -- The stored root locator, same shape as workspace_undo.root_path (0018):
  -- undo reads it and compares against the live pin.
  root_path text,
  n_files int NOT NULL CHECK (n_files BETWEEN 1 AND 8),
  disposition text NOT NULL DEFAULT 'pending' CHECK (disposition IN ('pending','applied','restoring','restored','abandoned')),
  created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  settled_at timestamptz,
  CHECK ((disposition = 'pending' AND settled_at IS NULL)
    OR (disposition = 'abandoned' AND settled_at IS NOT NULL)
    OR (disposition = 'restoring' AND settled_at IS NULL)
    OR (disposition IN ('applied','restored') AND settled_at IS NOT NULL))
);
CREATE INDEX workspace_patch_scope ON arclet_core.workspace_patch (install_scope, root_scope, disposition);

CREATE TABLE arclet_core.workspace_patch_file (
  op_key text REFERENCES arclet_core.workspace_patch(op_key),
  idx int NOT NULL CHECK (idx BETWEEN 1 AND 8),
  path text NOT NULL CHECK (octet_length(path) BETWEEN 1 AND 256),
  kind text NOT NULL CHECK (kind IN ('update','add')),
  pre_absent bool NOT NULL,
  pre_bytes bytea,
  pre_mode int,
  pre_uid bigint,
  pre_gid bigint,
  pre_stamp text,
  post_sha256 text NOT NULL CHECK (post_sha256 COLLATE "C" ~ '^[0-9a-f]{64}$'),
  -- The stage identity is recorded before rename (one durable update for all
  -- rows); post_stamp requires it and is set only at settlement.
  apply_stage text CHECK (octet_length(apply_stage) BETWEEN 1 AND 96),
  post_stamp text CHECK (octet_length(post_stamp) BETWEEN 1 AND 160),
  restore_stage text CHECK (octet_length(restore_stage) BETWEEN 1 AND 96),
  PRIMARY KEY (op_key, idx),
  CHECK ((kind = 'add') = pre_absent),
  CHECK ((pre_absent AND pre_bytes IS NULL AND pre_mode IS NULL AND pre_uid IS NULL AND pre_gid IS NULL AND pre_stamp IS NULL)
    OR (NOT pre_absent AND pre_bytes IS NOT NULL AND octet_length(pre_bytes) <= 1048576
      AND pre_mode IS NOT NULL AND pre_mode BETWEEN 0 AND 511
      AND pre_uid IS NOT NULL AND pre_uid BETWEEN 0 AND 4294967295
      AND pre_gid IS NOT NULL AND pre_gid BETWEEN 0 AND 4294967295
      AND pre_stamp IS NOT NULL AND octet_length(pre_stamp) BETWEEN 1 AND 160)),
  CHECK (apply_stage IS NOT NULL OR post_stamp IS NULL),
  CHECK (restore_stage IS NULL OR NOT pre_absent)
);
