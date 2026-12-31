-- Device codes, sign-in challenges and OAuth clients can be created without
-- signing in. The creator holds keyed hashes of the sender's networks, from large
-- to small, or of the user, so that a crowded table drops the rows of its
-- largest sender first. The key lives in memory only.
ALTER TABLE device_codes ADD COLUMN creator text NOT NULL DEFAULT '';
ALTER TABLE auth_challenges ADD COLUMN creator text NOT NULL DEFAULT '';
ALTER TABLE oauth_clients ADD COLUMN creator text NOT NULL DEFAULT '';
-- Only a client that a user approved counts for the lasting limit. Before this
-- version a client was only marked as used when a user authorized it.
ALTER TABLE oauth_clients ADD COLUMN approved_at timestamptz;
ALTER TABLE oauth_clients ADD COLUMN grant_expires_at timestamptz;
UPDATE oauth_clients SET approved_at=last_used_at,grant_expires_at=last_used_at+interval '12 hours' WHERE last_used_at>created_at;
