CREATE TABLE mcp_servers (
    id               bigserial PRIMARY KEY,
    name             text NOT NULL UNIQUE,
    url              text NOT NULL,
    token_ciphertext bytea,
    status           text NOT NULL DEFAULT 'unknown' CHECK (status IN ('unknown', 'ok', 'offline')),
    last_error       text,
    last_checked     timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now()
);

-- Tools last discovered on each server. They stay listed while the server is offline.
CREATE TABLE mcp_tools (
    server_id   bigint NOT NULL REFERENCES mcp_servers (id) ON DELETE CASCADE,
    name        text NOT NULL,
    identity    text NOT NULL,
    usable      boolean NOT NULL,
    description text NOT NULL DEFAULT '',
    schema      jsonb NOT NULL DEFAULT '{"type":"object"}',
    PRIMARY KEY (server_id, name),
    UNIQUE (identity)
);

CREATE TABLE tool_invocations (
    id              bigserial PRIMARY KEY,
    task_id         text NOT NULL REFERENCES tasks (id),
    run_id          bigint NOT NULL REFERENCES runs (id),
    attempt_id      bigint REFERENCES attempts (id),
    call_id         text NOT NULL,
    tool            text NOT NULL,
    args            jsonb NOT NULL,
    args_sha256     text NOT NULL,
    decision        text NOT NULL CHECK (decision IN ('allow', 'ask', 'block')),
    decision_source text NOT NULL,
    rule            jsonb,
    status          text NOT NULL CHECK (status IN ('pending', 'approved', 'denied', 'blocked', 'running', 'succeeded', 'failed')),
    actor           text,
    result          text,
    error           text,
    created_at      timestamptz NOT NULL DEFAULT now(),
    decided_at      timestamptz,
    finished_at     timestamptz
);
CREATE INDEX tool_invocations_task ON tool_invocations (task_id, id);

-- An approval binds to the original tool and exact arguments, so neither may change.
CREATE FUNCTION keep_invocation_call() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.tool IS DISTINCT FROM OLD.tool OR NEW.args IS DISTINCT FROM OLD.args OR NEW.args_sha256 IS DISTINCT FROM OLD.args_sha256 THEN
        RAISE EXCEPTION 'tool and arguments of an invocation cannot change';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER tool_invocations_keep_call BEFORE UPDATE ON tool_invocations
    FOR EACH ROW EXECUTE FUNCTION keep_invocation_call();
