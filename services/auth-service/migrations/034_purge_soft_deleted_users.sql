-- +goose Up
-- Deleting a user used to be a soft delete: the row stayed, with an email and
-- username that are unique across every row, so a deleted user's address
-- could never sign up again. Deletes are now real (UserRepository.Delete).
-- This removes the users already soft-deleted; their roles, sessions, API
-- keys, OAuth links, OTPs and app memberships cascade.
DELETE FROM users WHERE deleted_at IS NOT NULL;

-- +goose Down
-- The deleted rows cannot be restored.
SELECT 1;
