-- +goose Up
-- Baseline at legacy version 2. Finish the previous migration chain before upgrading a partial database.
-- +goose StatementBegin
DO $baseline$
BEGIN
    IF EXISTS (SELECT FROM public.goose_db_version WHERE is_applied AND version_id > 0) THEN
        RAISE EXCEPTION 'Incomplete relay migration history: apply the previous migrations through version 2 first';
    END IF;
END
$baseline$;
-- +goose StatementEnd

CREATE SEQUENCE relay_epoch_seq AS bigint MINVALUE 1 NO CYCLE;
CREATE TABLE relay_instances (
    relay_id text PRIMARY KEY,
    boot_id text NOT NULL,
    mesh_addr text NOT NULL,
    lease_expires_at timestamptz NOT NULL
);
CREATE TABLE relay_instance_boots (
    relay_id text NOT NULL,
    boot_id text NOT NULL,
    PRIMARY KEY (relay_id,boot_id)
);
CREATE TABLE node_session_leases (
    network_id text NOT NULL,
    node_id text NOT NULL,
    relay_id text NOT NULL REFERENCES relay_instances(relay_id),
    boot_id text NOT NULL,
    epoch bigint NOT NULL CHECK (epoch > 0),
    lease_expires_at timestamptz NOT NULL,
    PRIMARY KEY (network_id,node_id)
);

CREATE INDEX node_session_leases_relay_expiry
    ON node_session_leases (relay_id, lease_expires_at);

-- +goose Down
-- +goose StatementBegin
DO $baseline$
BEGIN
    RAISE EXCEPTION 'A baseline cannot be rolled back; restore a verified backup';
END
$baseline$;
-- +goose StatementEnd
