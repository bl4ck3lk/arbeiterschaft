ALTER TABLE installation ADD COLUMN key_check bytea;

CREATE TABLE connections (
    id             bigserial PRIMARY KEY,
    name           text NOT NULL UNIQUE,
    api_format     text NOT NULL CHECK (api_format IN ('openai', 'anthropic', 'scripted')),
    base_url       text NOT NULL,
    key_ciphertext bytea,
    created_at     timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE profiles (
    id            bigserial PRIMARY KEY,
    name          text NOT NULL UNIQUE,
    connection_id bigint NOT NULL REFERENCES connections (id),
    model         text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);

-- default_profile, and override:<agent> for owner overrides of an agent's profile.
CREATE TABLE settings (
    key   text PRIMARY KEY,
    value text NOT NULL
);

CREATE TABLE definitions (
    id               bigserial PRIMARY KEY,
    kind             text NOT NULL CHECK (kind IN ('agent', 'skill')),
    name             text NOT NULL,
    current_revision bigint,
    UNIQUE (kind, name)
);

CREATE TABLE definition_revisions (
    id            bigserial PRIMARY KEY,
    definition_id bigint NOT NULL REFERENCES definitions (id),
    body          text NOT NULL,
    author        text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);

ALTER TABLE definitions ADD FOREIGN KEY (current_revision) REFERENCES definition_revisions (id);

CREATE FUNCTION forbid_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION '% rows are immutable', TG_TABLE_NAME; END $$;
CREATE TRIGGER definition_revisions_immutable BEFORE UPDATE OR DELETE ON definition_revisions
    FOR EACH ROW EXECUTE FUNCTION forbid_change();

CREATE TABLE tasks (
    id         text PRIMARY KEY,
    title      text NOT NULL,
    input      text NOT NULL,
    status     text NOT NULL DEFAULT 'running',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE runs (
    id                  bigserial PRIMARY KEY,
    task_id             text NOT NULL REFERENCES tasks (id),
    agent               text NOT NULL,
    definition_revision bigint REFERENCES definition_revisions (id),
    status              text NOT NULL DEFAULT 'running',
    result              text,
    error               text,
    created_at          timestamptz NOT NULL DEFAULT now(),
    finished_at         timestamptz
);

CREATE TABLE attempts (
    id          bigserial PRIMARY KEY,
    run_id      bigint NOT NULL REFERENCES runs (id),
    profile     text NOT NULL,
    model       text NOT NULL,
    status      text NOT NULL DEFAULT 'running',
    error       text,
    input_tokens  int,
    output_tokens int,
    started_at  timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz
);

CREATE TABLE task_events (
    id         bigserial PRIMARY KEY,
    task_id    text NOT NULL REFERENCES tasks (id),
    type       text NOT NULL,
    payload    jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX task_events_task ON task_events (task_id, id);
