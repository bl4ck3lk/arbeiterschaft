-- Limits are copied onto the task when it is created, so later Settings changes do not move them.
ALTER TABLE tasks
    ADD COLUMN token_limit bigint NOT NULL DEFAULT 0,
    ADD COLUMN turn_limit  int    NOT NULL DEFAULT 0,
    ADD COLUMN wrap_tokens bigint NOT NULL DEFAULT 0,
    ADD COLUMN wrap_turns  int    NOT NULL DEFAULT 0;

-- Tasks that exist now get the standard limits (200000 tokens, 20 turns, a wrap-up reserve of
-- 20000 tokens and one turn), so a task from before this change is not stopped at once as Budget exhausted.
UPDATE tasks SET token_limit = 200000, turn_limit = 20, wrap_tokens = 20000, wrap_turns = 1;

-- A run waits as 'queued' until a worker claims it with a lease.
ALTER TABLE runs
    ADD COLUMN claimed_by  text,
    ADD COLUMN lease_until timestamptz;
ALTER TABLE runs ALTER COLUMN status SET DEFAULT 'queued';

-- One attempt is one model call. A retry after an interrupted call links to it.
ALTER TABLE attempts
    ADD COLUMN retry_of        bigint REFERENCES attempts (id),
    ADD COLUMN interrupted     boolean NOT NULL DEFAULT false,
    ADD COLUMN usage_estimated boolean NOT NULL DEFAULT false;

-- Every model call reserves capacity before it is sent. An unresolved
-- reservation stays charged, also across restart.
CREATE TABLE reservations (
    id           bigserial PRIMARY KEY,
    task_id      text   NOT NULL REFERENCES tasks (id),
    run_id       bigint NOT NULL REFERENCES runs (id),
    attempt_id   bigint UNIQUE REFERENCES attempts (id),
    tokens       bigint NOT NULL,
    wrap_up      boolean NOT NULL DEFAULT false,
    status       text   NOT NULL DEFAULT 'reserved' CHECK (status IN ('reserved', 'settled')),
    spent_tokens bigint,
    estimated    boolean NOT NULL DEFAULT false,
    created_at   timestamptz NOT NULL DEFAULT now(),
    settled_at   timestamptz
);
CREATE INDEX reservations_task ON reservations (task_id);

-- The conversation of a run, so a restarted worker continues from saved state.
CREATE TABLE run_messages (
    run_id  bigint NOT NULL REFERENCES runs (id),
    seq     int    NOT NULL,
    message jsonb  NOT NULL,
    PRIMARY KEY (run_id, seq)
);
