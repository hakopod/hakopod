CREATE TABLE model_gateway (
 id boolean PRIMARY KEY DEFAULT true CHECK(id),
 application_id text UNIQUE REFERENCES applications(id) ON DELETE SET NULL,
 grant_id text REFERENCES api_keys(id),
 public boolean NOT NULL DEFAULT false,
 status text NOT NULL DEFAULT 'deploying' CHECK(status IN ('absent','deploying','ready','error')),
 message text NOT NULL DEFAULT '',
 config_digest text NOT NULL DEFAULT '', observed_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE models (
 id text PRIMARY KEY, project text NOT NULL, environment text NOT NULL, name text NOT NULL,
 application_id text UNIQUE REFERENCES applications(id) ON DELETE SET NULL,
 application text NOT NULL, engine text NOT NULL CHECK(engine IN ('ollama')),
 selection jsonb NOT NULL,
 desired text NOT NULL DEFAULT 'running' CHECK(desired IN ('running','stopped','deleted')),
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 status text NOT NULL DEFAULT 'deploying' CHECK(status IN ('deploying','downloading','loading','publishing','ready','error','stopping','stopped','deleting','deleted')),
 error_code text NOT NULL DEFAULT '', message text NOT NULL DEFAULT '', next_step text NOT NULL DEFAULT '',
 -- What the registry has now, while error_code is upstream_changed.
 upstream_digest text NOT NULL DEFAULT '',
 completed_bytes bigint NOT NULL DEFAULT 0, total_bytes bigint NOT NULL DEFAULT 0,
 weights_cached boolean NOT NULL DEFAULT false, published boolean NOT NULL DEFAULT false,
 attempts integer NOT NULL DEFAULT 0, next_attempt_at timestamptz NOT NULL DEFAULT now(),
 identity_id text NOT NULL REFERENCES identities(id), key_id text NOT NULL REFERENCES api_keys(id),
 lease text NOT NULL DEFAULT '', lease_until timestamptz, observed_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now(), deleted_at timestamptz
);
-- A deleted model keeps its history after its environment is removed.
CREATE TRIGGER scope_parent_exists BEFORE INSERT OR UPDATE OF project,environment ON models FOR EACH ROW EXECUTE FUNCTION require_live_environment();
CREATE UNIQUE INDEX models_live_names ON models(name) WHERE deleted_at IS NULL;
CREATE INDEX models_scope ON models(project,environment) WHERE deleted_at IS NULL;
CREATE INDEX models_work ON models(next_attempt_at) WHERE deleted_at IS NULL;
CREATE TABLE model_keys (
 id text PRIMARY KEY, kind text NOT NULL CHECK(kind IN ('application','access')), name text NOT NULL,
 application_id text REFERENCES applications(id) ON DELETE CASCADE,
 model_id text REFERENCES models(id) ON DELETE CASCADE,
 models text[] NOT NULL DEFAULT '{}', requests_per_minute bigint NOT NULL DEFAULT 0 CHECK(requests_per_minute BETWEEN 0 AND 100000),
 key_hash text NOT NULL UNIQUE,
 -- Only application keys are read back; an access key's value is never stored.
 sealed_key bytea,
 created_at timestamptz NOT NULL DEFAULT now(),
 CHECK((kind='application')=(application_id IS NOT NULL)), CHECK((kind='access')=(model_id IS NOT NULL)), CHECK((kind='application')=(sealed_key IS NOT NULL))
);
CREATE INDEX model_keys_model ON model_keys(model_id) WHERE kind='access';
CREATE UNIQUE INDEX model_keys_application ON model_keys(application_id) WHERE kind='application';
INSERT INTO schema_migrations(version) VALUES(116);
