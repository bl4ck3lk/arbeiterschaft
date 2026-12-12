-- A question from an agent to the owner. It is saved before the owner sees it.
CREATE TABLE questions (
    id          bigserial PRIMARY KEY,
    task_id     text   NOT NULL REFERENCES tasks (id),
    run_id      bigint NOT NULL REFERENCES runs (id),
    question    text   NOT NULL,
    status      text   NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'answered', 'cancelled')),
    answer      text,
    created_at  timestamptz NOT NULL DEFAULT now(),
    answered_at timestamptz
);
CREATE INDEX questions_task ON questions (task_id, id);

-- Owner messages to the main agent. The runtime hands them over between model calls,
-- so a message never lands between a tool call and its result.
CREATE TABLE task_nudges (
    id         bigserial PRIMARY KEY,
    task_id    text NOT NULL REFERENCES tasks (id),
    text       text NOT NULL,
    status     text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered')),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX task_nudges_pending ON task_nudges (task_id) WHERE status = 'pending';
