-- +goose Up
-- +goose StatementBegin
-- Each index returns one address's vehicle ids in id order, so a page of the
-- vehicles an address can access is read from the index alone. They also cover
-- the lookups that the single-column indexes from 00041 serve.
CREATE INDEX vehicles_owner_address_id_idx ON vehicles (owner_address, id);
CREATE INDEX privileges_user_address_token_id_expires_at_idx ON privileges (user_address, token_id, expires_at);
CREATE INDEX vehicle_sacds_grantee_vehicle_id_expires_at_idx ON vehicle_sacds (grantee, vehicle_id, expires_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX vehicle_sacds_grantee_vehicle_id_expires_at_idx;
DROP INDEX privileges_user_address_token_id_expires_at_idx;
DROP INDEX vehicles_owner_address_id_idx;
-- +goose StatementEnd
