ALTER TABLE arclet_core.session
  ADD COLUMN parent_id text REFERENCES arclet_core.session(id),
  ADD CONSTRAINT session_no_self_parent CHECK (parent_id <> id);

CREATE FUNCTION arclet_core.check_session_parent() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'UPDATE' THEN
    IF NEW.parent_id IS DISTINCT FROM OLD.parent_id THEN
      RAISE EXCEPTION 'session parent is immutable' USING ERRCODE = '23514';
    END IF;
  ELSIF NEW.parent_id IS NOT NULL AND NOT EXISTS (
    SELECT FROM arclet_core.session WHERE id = NEW.parent_id AND parent_id IS NULL
  ) THEN
    RAISE EXCEPTION 'session parent must be a root session' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;

CREATE TRIGGER session_parent BEFORE INSERT OR UPDATE OF parent_id ON arclet_core.session
  FOR EACH ROW EXECUTE FUNCTION arclet_core.check_session_parent();

ALTER TABLE arclet_core.submission
  ADD COLUMN report boolean NOT NULL DEFAULT false,
  DROP CONSTRAINT submission_request_id_format,
  ADD CONSTRAINT submission_request_id_format CHECK (
    request_id COLLATE "C" ~ '^([A-Za-z0-9_-]{1,64}|child:[A-Za-z0-9_-]{1,64}:[A-Za-z0-9_-]{1,64})$'
  );
