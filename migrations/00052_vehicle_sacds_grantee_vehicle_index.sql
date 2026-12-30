-- +goose Up
-- +goose StatementBegin
-- Returns the vehicle ids a grantee holds SACDs on in id order, with the expiry, from the index alone.
CREATE INDEX vehicle_sacds_grantee_vehicle_id_expires_at_idx ON vehicle_sacds (grantee, vehicle_id, expires_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX vehicle_sacds_grantee_vehicle_id_expires_at_idx;
-- +goose StatementEnd
