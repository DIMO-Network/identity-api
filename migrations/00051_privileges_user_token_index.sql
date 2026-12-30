-- +goose Up
-- +goose StatementBegin
-- Returns the vehicle ids an address holds privileges on in id order, with the expiry, from the index alone.
CREATE INDEX privileges_user_address_token_id_expires_at_idx ON privileges (user_address, token_id, expires_at);
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX privileges_user_address_token_id_expires_at_idx;
-- +goose StatementEnd
