-- A tool call that was running when the app stopped, and whose tool does not
-- allow a safe repeat, is recorded as outcome_unknown for review.
ALTER TABLE tool_invocations DROP CONSTRAINT tool_invocations_status_check;
ALTER TABLE tool_invocations ADD CONSTRAINT tool_invocations_status_check
    CHECK (status IN ('pending', 'approved', 'denied', 'blocked', 'running', 'succeeded', 'failed', 'outcome_unknown'));

-- A question belongs to one tool invocation, so a restarted run finds it again.
-- A pending question of a call that is still running is linked to it here.
ALTER TABLE questions ADD COLUMN invocation_id bigint REFERENCES tool_invocations (id);
UPDATE questions q SET invocation_id = m.inv
FROM (SELECT DISTINCT ON (i.id) i.id AS inv, q2.id AS qid
      FROM tool_invocations i JOIN questions q2 ON q2.run_id = i.run_id AND q2.question = i.args->>'question'
      WHERE i.tool = 'ask_owner' AND i.status = 'running' AND q2.status = 'pending'
      ORDER BY i.id, q2.id) m
WHERE q.id = m.qid;
CREATE UNIQUE INDEX questions_invocation ON questions (invocation_id) WHERE invocation_id IS NOT NULL;
