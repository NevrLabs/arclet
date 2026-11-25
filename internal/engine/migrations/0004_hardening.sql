CREATE INDEX task_history ON arclet_core.task (session_id, kind, id);
ALTER TABLE arclet_core.submission ADD CONSTRAINT submission_request_id_format
  CHECK (request_id COLLATE "C" ~ '^[A-Za-z0-9_-]{1,64}$');
