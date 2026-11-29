-- +goose Up
ALTER TABLE node_session_leases ADD COLUMN released boolean;
UPDATE node_session_leases SET released = lease_expires_at <= statement_timestamp();
ALTER TABLE node_session_leases ALTER COLUMN released SET NOT NULL;
DROP INDEX node_session_leases_relay_expiry;
ALTER TABLE node_session_leases DROP COLUMN lease_expires_at;
CREATE INDEX node_session_leases_active_boot ON node_session_leases(relay_id, boot_id)
    WHERE NOT released;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
    RAISE EXCEPTION 'Restore a verified backup to recover per-session expiry';
END $$;
-- +goose StatementEnd
