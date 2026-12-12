-- A delegate run remembers the tool call of its caller that started it. After a restart the caller
-- repeats that call, finds the run again and lets it continue from its saved conversation.
ALTER TABLE runs ADD COLUMN invocation_id bigint REFERENCES tool_invocations (id);
CREATE UNIQUE INDEX runs_invocation ON runs (invocation_id) WHERE invocation_id IS NOT NULL;
