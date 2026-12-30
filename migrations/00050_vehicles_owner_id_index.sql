-- +goose Up
-- +goose StatementBegin
-- Returns an owner's vehicle ids in id order, so a page of them is read from the index alone.
CREATE INDEX vehicles_owner_address_id_idx ON vehicles (owner_address, id);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX vehicles_owner_address_id_idx;
-- +goose StatementEnd
