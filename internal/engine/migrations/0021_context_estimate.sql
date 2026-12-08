ALTER TABLE arclet_core.context_event
  DROP CONSTRAINT context_event_disposition_check,
  ADD CONSTRAINT context_event_disposition_check CHECK (disposition IN ('compacted','context_used','tool_result_omitted',
                                      'archive_unpaired','context_budget_exceeded','context_compaction_failed','context_estimated'));
CREATE UNIQUE INDEX context_event_estimated ON arclet_core.context_event (root_task_id)
  WHERE disposition = 'context_estimated';
