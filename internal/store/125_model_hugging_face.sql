-- One optional Hugging Face token for each project environment, for models that
-- need an account. It is sealed with the installation's key and never returned.
CREATE TABLE model_hugging_face_tokens (
 project text NOT NULL, environment text NOT NULL,
 sealed bytea NOT NULL CHECK(octet_length(sealed) BETWEEN 37 AND 1024),
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(project,environment),
 FOREIGN KEY(project,environment) REFERENCES environments(project,name) ON DELETE CASCADE
);
INSERT INTO schema_migrations(version) VALUES(125);
