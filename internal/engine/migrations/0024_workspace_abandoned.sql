ALTER TABLE arclet_core.workspace_undo
  DROP CONSTRAINT workspace_undo_disposition_check,
  ADD CONSTRAINT workspace_undo_disposition_check CHECK (disposition IN ('pending','applied','restoring','restored','abandoned'));

ALTER TABLE arclet_core.workspace_undo
  DROP CONSTRAINT workspace_undo_check1,
  ADD CONSTRAINT workspace_undo_check1 CHECK ((disposition = 'pending' AND post_stamp IS NULL AND settled_at IS NULL)
    OR (disposition = 'abandoned' AND settled_at IS NOT NULL)
    OR (disposition NOT IN ('pending','abandoned') AND apply_stage IS NOT NULL AND post_stamp IS NOT NULL
      AND ((disposition = 'restoring') = (settled_at IS NULL))));
