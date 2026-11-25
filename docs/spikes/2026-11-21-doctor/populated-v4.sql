-- Apply after the four checksum-pinned v4 migrations in one disposable DB.
CREATE TABLE arclet_core.schema_version (
  version integer PRIMARY KEY CHECK (version > 0),
  checksum text NOT NULL CHECK (checksum COLLATE "C" ~ '^[0-9a-f]{64}$')
);
INSERT INTO arclet_core.schema_version VALUES
  (1, '01de10ea9bb9c6ea4e3518b87d58b0fcdea06d36f6d3472fd535809da7ee5035'),
  (2, '235bcbdd256abea370c3efe1d07c3373b4589083e41dcdf0bc4e2de037969a39'),
  (3, 'f8c07221f5be3584a250c6d025675c2f53be0f0747663dab6856d78db1e42d29'),
  (4, 'bbbc809897621fde4dd92dd2a2a0553268738d4b60229bd2d626a8b68d751934');

INSERT INTO arclet_core.session (id) VALUES ('v4-private-session');
-- Hold the lease and put the schedule in the future so the real gateway
-- can report stable counts without dispatching anything in this fixture.
INSERT INTO arclet_core.lease (session_id, runtime_id, generation, expires_at)
  VALUES ('v4-private-session', 'fixture-runtime', 1, clock_timestamp() + interval '1 day');
INSERT INTO arclet_core.task (session_id, kind, state, input) VALUES
  ('v4-private-session', 'turn', 'ready', '{"prompt":"v4-private-prompt"}'),
  ('v4-private-session', 'turn', 'running', '{"prompt":"v4-private-prompt"}');
INSERT INTO arclet_core.attempt (task_id, attempt_no, runtime_id, lease_generation, state)
  VALUES (2, 1, 'fixture-runtime', 1, 'running');
INSERT INTO arclet_core.schedule (session_id, name, prompt, next_run_at)
  VALUES ('v4-private-session', 'fixture', 'v4-private-prompt', clock_timestamp() + interval '1 day');
