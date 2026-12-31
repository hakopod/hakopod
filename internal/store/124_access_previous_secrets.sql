-- An access policy that nobody confirms goes back to the previous one, and then
-- needs the secrets that one was saved with. A policy that is on trial during
-- the update keeps the behaviour it was saved with.
ALTER TABLE installation_access_policy ADD COLUMN previous_secrets bytea;
UPDATE installation_access_policy SET previous_secrets=secrets WHERE pending_until IS NOT NULL;
