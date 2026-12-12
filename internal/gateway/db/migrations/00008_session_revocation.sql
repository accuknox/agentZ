-- +goose Up
-- +goose StatementBegin
CREATE FUNCTION notify_gateway_session_revocation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF TG_OP = 'DELETE' OR NEW.expires_at < OLD.expires_at
      OR NEW.user_id <> OLD.user_id OR NEW.id <> OLD.id THEN
    PERFORM pg_notify('agentz_stream_authorization',
      'session:' || encode(sha256(convert_to(OLD.id, 'UTF8')), 'hex'));
  END IF;
  RETURN NULL;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER gateway_session_revocation
AFTER DELETE OR UPDATE OF expires_at, user_id, id ON sessions
FOR EACH ROW EXECUTE FUNCTION notify_gateway_session_revocation();

-- +goose Down
DROP TRIGGER gateway_session_revocation ON sessions;
DROP FUNCTION notify_gateway_session_revocation();
