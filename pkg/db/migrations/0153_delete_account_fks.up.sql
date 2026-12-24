-- +goose Up
-- +goose StatementBegin
-- Deleting an account failed for everyone who had used the assistant.
-- 0005 gave chat_sessions.user_id two foreign keys: one inline without a delete
-- rule, one below it with ON DELETE CASCADE. The first one refused the delete.
ALTER TABLE chat_sessions
    DROP CONSTRAINT IF EXISTS chat_sessions_user_id_fkey,
    DROP CONSTRAINT IF EXISTS chat_sessions_user_id_fkey1;
ALTER TABLE chat_sessions
    ADD CONSTRAINT chat_sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users (id) ON DELETE CASCADE;

-- Fee records are kept for the books and only lose the person, as they already
-- do for the subscription and the payment.
ALTER TABLE platform_fees
    DROP CONSTRAINT IF EXISTS platform_fees_creator_id_fkey,
    DROP CONSTRAINT IF EXISTS platform_fees_subscriber_id_fkey;
ALTER TABLE platform_fees
    ADD CONSTRAINT platform_fees_creator_id_fkey FOREIGN KEY (creator_id) REFERENCES users (id) ON DELETE SET NULL,
    ADD CONSTRAINT platform_fees_subscriber_id_fkey FOREIGN KEY (subscriber_id) REFERENCES users (id) ON DELETE SET NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
-- Nothing to undo: the old rules only blocked account deletion.
SELECT 1;
-- +goose StatementEnd
