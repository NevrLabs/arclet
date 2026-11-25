-- Audit the model projection without rewriting the transcript.
CREATE TABLE arclet_core.context_event (
  id                   bigserial PRIMARY KEY,
  session_id           text NOT NULL REFERENCES arclet_core.session,
  root_task_id         bigint NOT NULL REFERENCES arclet_core.task,
  task_id              bigint NOT NULL,
  attempt_no           int NOT NULL,
  disposition          text NOT NULL CHECK (disposition IN ('compacted','context_used','tool_result_omitted',
                                      'archive_unpaired','context_budget_exceeded','context_compaction_failed')),
  reason               text NOT NULL CHECK (length(reason) BETWEEN 1 AND 64),
  revision             bigint CHECK (revision > 0),
  predecessor_revision bigint CHECK (predecessor_revision >= 0),
  coverage             jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(coverage) = 'array'),
  before_estimate      int CHECK (before_estimate >= 0),
  after_estimate       int CHECK (after_estimate >= 0),
  policy               jsonb NOT NULL CHECK (jsonb_typeof(policy) = 'object'),
  details              jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(details) = 'object'),
  FOREIGN KEY (task_id, attempt_no) REFERENCES arclet_core.attempt,
  CHECK (disposition NOT IN ('compacted','context_used') OR revision IS NOT NULL),
  CHECK (disposition <> 'compacted' OR (predecessor_revision IS NOT NULL AND revision - 1 = predecessor_revision
         AND jsonb_array_length(coverage) > 0 AND task_id <> root_task_id))
);
CREATE INDEX context_event_root ON arclet_core.context_event (session_id, root_task_id);
CREATE UNIQUE INDEX context_event_revision ON arclet_core.context_event (session_id, revision)
  WHERE disposition = 'compacted';
CREATE UNIQUE INDEX context_event_child ON arclet_core.context_event (task_id)
  WHERE disposition = 'compacted';
CREATE UNIQUE INDEX context_event_archive ON arclet_core.context_event (root_task_id)
  WHERE disposition = 'archive_unpaired';
CREATE UNIQUE INDEX context_event_dispatch ON arclet_core.context_event (task_id, attempt_no)
  WHERE disposition = 'context_used';
