ALTER TABLE arclet_core.intent
  ADD COLUMN approval_mode text,
  ADD COLUMN approval_source text,
  ADD CONSTRAINT intent_approval_attribution CHECK (
    (approval_mode IS NULL AND approval_source IS NULL)
    OR (approval_mode IS NOT NULL AND approval_source IS NOT NULL
      AND approval_mode IN ('ask', 'accept-edits')
      AND approval_source IN ('mode_accept_edits', 'rule_allow', 'allow_once')
      AND (approval_source <> 'mode_accept_edits' OR approval_mode = 'accept-edits'))
  );
