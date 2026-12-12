-- Where a run came from: the task's root run, a delegation, or a triggered follow-up.
ALTER TABLE runs
    ADD COLUMN kind          text   NOT NULL DEFAULT 'root' CHECK (kind IN ('root', 'delegate', 'followup')),
    ADD COLUMN parent_run_id bigint REFERENCES runs (id),
    ADD COLUMN depth         int    NOT NULL DEFAULT 0,
    ADD COLUMN input         text,
    ADD COLUMN trigger_event bigint REFERENCES task_events (id),
    ADD COLUMN trigger_id    text;

-- Each root task has a finite cap on triggered runs. All follow-ups share it.
ALTER TABLE tasks
    ADD COLUMN trigger_cap   int NOT NULL DEFAULT 5,
    ADD COLUMN triggered_runs int NOT NULL DEFAULT 0;

-- One row per (saved event, trigger). It is written in the same transaction as the
-- saved work, so a crash cannot lose a committed event. The unique key stops
-- a second delivery of the same trigger from creating a second run.
CREATE TABLE trigger_deliveries (
    id            bigserial PRIMARY KEY,
    task_id       text   NOT NULL REFERENCES tasks (id),
    event_id      bigint NOT NULL REFERENCES task_events (id),
    trigger_id    text   NOT NULL,
    source_run_id bigint NOT NULL REFERENCES runs (id),
    target_agent  text   NOT NULL,
    status        text   NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered', 'skipped')),
    skipped_cause text,
    run_id        bigint REFERENCES runs (id),
    created_at    timestamptz NOT NULL DEFAULT now(),
    UNIQUE (event_id, trigger_id)
);
