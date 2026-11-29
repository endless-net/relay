-- name: Register :one
INSERT INTO relay_instances(relay_id,boot_id,mesh_addr,lease_expires_at)
VALUES(sqlc.arg(relay_id),sqlc.arg(boot_id),sqlc.arg(mesh_addr),sqlc.arg(expires))
ON CONFLICT(relay_id) DO UPDATE SET boot_id=EXCLUDED.boot_id,
mesh_addr=EXCLUDED.mesh_addr,lease_expires_at=EXCLUDED.lease_expires_at
WHERE (relay_instances.boot_id=EXCLUDED.boot_id AND relay_instances.lease_expires_at>sqlc.arg(now_at))
OR (relay_instances.boot_id<>EXCLUDED.boot_id AND relay_instances.lease_expires_at<=sqlc.arg(now_at))
RETURNING *;

-- name: LockRegistry :exec
SELECT pg_advisory_xact_lock(901009);

-- name: KnownBoot :one
SELECT boot_id FROM relay_instance_boots WHERE relay_id=sqlc.arg(relay_id) AND boot_id=sqlc.arg(boot_id);

-- name: RecordBoot :exec
INSERT INTO relay_instance_boots(relay_id,boot_id) VALUES(sqlc.arg(relay_id),sqlc.arg(boot_id)) ON CONFLICT DO NOTHING;

-- name: InstanceCount :one
SELECT count(*) FROM relay_instances;

-- name: ActiveSessionCount :one
SELECT count(*) FROM node_session_leases WHERE relay_id=sqlc.arg(relay_id) AND boot_id=sqlc.arg(boot_id) AND NOT released;

-- name: RegistryReadiness :one
SELECT clock_timestamp()::timestamptz AS observed_at,
    (has_table_privilege('relay_instances', 'SELECT')
    AND has_table_privilege('relay_instances', 'INSERT')
    AND has_table_privilege('relay_instances', 'UPDATE')
    AND has_table_privilege('relay_instance_boots', 'SELECT')
    AND has_table_privilege('relay_instance_boots', 'INSERT')
    AND has_table_privilege('node_session_leases', 'SELECT')
    AND has_table_privilege('node_session_leases', 'INSERT')
    AND has_table_privilege('node_session_leases', 'UPDATE')
    AND (has_sequence_privilege('relay_epoch_seq', 'USAGE')
        OR has_sequence_privilege('relay_epoch_seq', 'UPDATE')))::boolean AS permitted;

-- name: Heartbeat :one
UPDATE relay_instances SET lease_expires_at=sqlc.arg(expires)
WHERE relay_id=sqlc.arg(relay_id) AND boot_id=sqlc.arg(boot_id)
AND lease_expires_at>sqlc.arg(now_at) RETURNING *;

-- name: Peers :many
SELECT * FROM relay_instances WHERE relay_id<>sqlc.arg(relay_id)
AND lease_expires_at>sqlc.arg(now_at) ORDER BY relay_id LIMIT 64;

-- name: LockInstance :one
SELECT * FROM relay_instances WHERE relay_id=sqlc.arg(relay_id) FOR UPDATE;

-- name: Acquire :one
INSERT INTO node_session_leases(network_id,node_id,relay_id,boot_id,epoch,released)
VALUES(sqlc.arg(network_id),sqlc.arg(node_id),sqlc.arg(relay_id),sqlc.arg(boot_id),nextval('relay_epoch_seq'),false)
ON CONFLICT(network_id,node_id) DO UPDATE SET relay_id=EXCLUDED.relay_id,
boot_id=EXCLUDED.boot_id,epoch=EXCLUDED.epoch,released=false
WHERE node_session_leases.released OR NOT EXISTS (
    SELECT 1 FROM relay_instances i WHERE i.relay_id=node_session_leases.relay_id
    AND i.boot_id=node_session_leases.boot_id AND i.lease_expires_at>sqlc.arg(now_at)
) RETURNING *;

-- name: Release :exec
UPDATE node_session_leases SET released=true
WHERE network_id=sqlc.arg(network_id) AND node_id=sqlc.arg(node_id)
AND relay_id=sqlc.arg(relay_id) AND boot_id=sqlc.arg(boot_id) AND epoch=sqlc.arg(epoch);

-- name: Resolve :one
SELECT s.* FROM node_session_leases s JOIN relay_instances i ON i.relay_id=s.relay_id
AND i.boot_id=s.boot_id WHERE s.network_id=sqlc.arg(network_id) AND s.node_id=sqlc.arg(node_id)
AND NOT s.released AND i.lease_expires_at>sqlc.arg(now_at);

-- name: BootSessions :many
SELECT * FROM node_session_leases WHERE relay_id=sqlc.arg(relay_id)
AND boot_id=sqlc.arg(boot_id) AND NOT released ORDER BY network_id,node_id;

-- name: ReadInstance :one
SELECT * FROM relay_instances WHERE relay_id=sqlc.arg(relay_id);
