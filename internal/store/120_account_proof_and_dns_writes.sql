-- The person inviting sees the invitation link, so opening it proves nothing
-- about the address. A mailed link carries its own token, kept here, which only
-- the mailbox receives.
ALTER TABLE invites ADD COLUMN mail_digest bytea;

-- Until now a copied invitation link also marked the address verified, and
-- nothing recorded how a link was delivered. These accounts keep working and
-- keep their alarm emails, but the mark does not count as proof when a provider
-- sign-in or a mailed password reset asks whether the address was proven.
-- Registration, a mailed reset and a provider sign-in are recorded proofs. An
-- account without a password never had one that somebody else could know.
ALTER TABLE identities ADD COLUMN email_proof_unknown boolean NOT NULL DEFAULT false;
UPDATE identities i SET email_proof_unknown=true
 WHERE i.email IS NOT NULL AND i.email_verified AND i.password_hash IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM audit_events a WHERE a.identity_id=i.id AND a.action IN ('account.register','account.password.reset'))
 AND NOT EXISTS(SELECT 1 FROM oauth_identities o WHERE o.identity_id=i.id);
-- An earlier release that still runs against this schema, or runs again after a
-- rollback, does not know the column. Its accounts must not count as proven.
ALTER TABLE identities ALTER COLUMN email_proof_unknown SET DEFAULT true;

-- A provider sign-in may already have joined an account whose password was set
-- through a copied link. That cannot be told apart from one person doing both,
-- so it is left alone and listed in the audit log for an administrator.
INSERT INTO audit_events(identity_id,action,resource,metadata)
 SELECT 'system','account.review',i.id,'{"reason":"a provider sign-in joined this account after its password was set through an invitation link"}'::jsonb
 FROM identities i
 WHERE i.email IS NOT NULL AND i.password_hash IS NOT NULL AND NOT i.owner
 AND EXISTS(SELECT 1 FROM oauth_identities o WHERE o.identity_id=i.id)
 AND EXISTS(SELECT 1 FROM audit_events a WHERE a.identity_id=i.id AND a.action='invite.accept')
 AND NOT EXISTS(SELECT 1 FROM audit_events a WHERE a.identity_id=i.id AND a.action IN ('account.register','account.password.reset'));

-- Records Hakopod wrote at a DNS provider for one application. Without the
-- permission to manage DNS providers, only these may be replaced.
CREATE TABLE dns_record_writes (
 application_id text NOT NULL REFERENCES applications(id) ON DELETE CASCADE,
 provider_id text NOT NULL REFERENCES dns_providers(id) ON DELETE CASCADE,
 type text NOT NULL CHECK (type IN ('TXT','CNAME')),
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 253),
 value text NOT NULL CHECK (char_length(value) BETWEEN 1 AND 2048),
 written_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (application_id,provider_id,type,name)
);
CREATE INDEX dns_record_writes_provider ON dns_record_writes(provider_id);
