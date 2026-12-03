ALTER TABLE arclet_core.session ADD COLUMN approval_mode text NOT NULL DEFAULT 'accept-edits'
    CHECK (approval_mode IN ('ask', 'accept-edits'));
