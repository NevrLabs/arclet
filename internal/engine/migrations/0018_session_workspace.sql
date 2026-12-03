ALTER TABLE arclet_core.session
  ADD COLUMN workspace_binding jsonb,
  ADD CONSTRAINT session_workspace_binding_shape CHECK (workspace_binding IS NULL OR (
    CASE WHEN workspace_binding->>'mode' IN ('cwd', 'default') THEN
      jsonb_typeof(workspace_binding) = 'object'
      AND workspace_binding - ARRAY['mode', 'path', 'dev', 'ino', 'scope'] = '{}'::jsonb
      AND jsonb_typeof(workspace_binding->'path') = 'string'
      AND octet_length(workspace_binding->>'path') BETWEEN 1 AND 4096
      AND (workspace_binding->>'path') COLLATE "C" ~ '^/([^/]+(/[^/]+)*)?$'
      AND (workspace_binding->>'path') COLLATE "C" !~ '(^|/)\.{1,2}(/|$)'
      AND jsonb_typeof(workspace_binding->'dev') = 'string'
      AND (workspace_binding->>'dev') COLLATE "C" ~ '^(0|[1-9][0-9]{0,19})$'
      AND (length(workspace_binding->>'dev') < 20 OR (workspace_binding->>'dev') COLLATE "C" <= '18446744073709551615')
      AND jsonb_typeof(workspace_binding->'ino') = 'string'
      AND (workspace_binding->>'ino') COLLATE "C" ~ '^(0|[1-9][0-9]{0,19})$'
      AND (length(workspace_binding->>'ino') < 20 OR (workspace_binding->>'ino') COLLATE "C" <= '18446744073709551615')
      AND jsonb_typeof(workspace_binding->'scope') = 'string'
      AND octet_length(workspace_binding->>'scope') BETWEEN 1 AND 1024
    ELSE workspace_binding = '{"mode":"disabled"}'::jsonb END
  ) IS TRUE);

CREATE FUNCTION arclet_core.check_session_workspace_binding() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF OLD.workspace_binding IS NOT NULL AND NEW.workspace_binding IS DISTINCT FROM OLD.workspace_binding THEN
    RAISE EXCEPTION 'session workspace binding is immutable' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;

CREATE TRIGGER session_workspace_binding BEFORE UPDATE OF workspace_binding ON arclet_core.session
  FOR EACH ROW EXECUTE FUNCTION arclet_core.check_session_workspace_binding();

ALTER TABLE arclet_core.workspace_undo ADD COLUMN root_path text;
