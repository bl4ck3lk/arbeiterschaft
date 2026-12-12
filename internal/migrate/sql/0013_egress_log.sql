-- One row per outbound HTTP request that a built-in web tool made, including
-- each redirect hop. Rows older than 30 days are deleted when a new row is saved.
CREATE TABLE egress_log (
    id            bigserial PRIMARY KEY,
    invocation_id bigint REFERENCES tool_invocations (id) ON DELETE CASCADE,
    task_id       text REFERENCES tasks (id) ON DELETE CASCADE,
    tool          text NOT NULL,
    method        text NOT NULL,
    url           text NOT NULL,
    host          text NOT NULL,
    -- The IP address and port that was dialed, also when the address check refused it.
    address       text NOT NULL DEFAULT '',
    outcome       text NOT NULL CHECK (outcome IN ('response', 'refused', 'failed')),
    status        int,
    error         text NOT NULL DEFAULT '',
    duration_ms   int NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX egress_log_created ON egress_log (created_at);
CREATE INDEX egress_log_host ON egress_log (host, id);
CREATE INDEX egress_log_task ON egress_log (task_id, id);
