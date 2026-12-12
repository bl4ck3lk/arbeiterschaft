[Arbeiterschaft](../README.md) / [Guides](../README.md#guides)

# Running and recovering tasks

[Tasks, questions and control](#tasks-questions-and-control) ·
[Task limits and recovery](#task-limits-and-recovery) ·
[Recovery after a restart](#recovery-after-a-restart)

## Tasks, questions and control

Tasks is the home screen: one row per task, title search, a status filter, and a badge when a question or an
approval waits. A task page shows the input, the saved timeline, live text, the linked runs and each model call.

- **Questions.** Every agent can call `ask_owner`. The question is saved first, the task shows **Needs input**, and
  only the asking run waits. The answer goes back to that run.
- **Approvals.** A pending tool call appears as a card on the task page, bound to its exact arguments.
- **Message the main agent.** A message is read before the next model call, never between a tool call and its
  result. On a finished task, it reopens the task.
- **Retry.** A failed task can be retried without any model call. The new attempt links to the failed one.
- **Pause and Resume.** A pause takes effect at the next model-call boundary and holds across restart.

## Task limits and recovery

Each task has a token limit and a turn limit. Settings holds the defaults and task creation can override them.
A limit is copied onto the task, so changing the defaults later does not move it. A turn is one model call.

Before each model call, the runtime reserves capacity in PostgreSQL. A call must fit above a wrap-up reserve (10% of
the token limit, at least 8192 tokens, and one turn). When ordinary work no longer fits, one tool-less wrap-up call
writes a progress note, and the task becomes **Budget exhausted**. The owner can **Raise limit** (spend is kept and
the run resumes) or **Cancel**. The state survives restart.

A call that ends without reported usage (crash, broken stream, cancellation) is charged at its full reservation and
labeled estimated. A crash or broken stream marks the attempt **Interrupted** and the runtime retries it as a linked
attempt on the same budget, up to three times in a row. A cancelled call is not retried. Runs are claimed by a worker
with a lease; after a restart, open reservations are settled and the run continues from its saved messages.

A resumed run keeps the instruction text (agent and skills) it started with. Tools, delegates, rules, triggers and the
model choice use current definitions and settings, including any task override, so tightening a permission also limits a run that resumes.
**Retry** uses the latest instructions unless the agent changed between chat and decision mode. In that case,
the task keeps its original instructions and mode. The timeline shows the revision used.

## Recovery after a restart

A run that stops with its process is claimed again when its lease expires. It continues from its saved messages.
Each tool call is saved with its arguments before dispatch. After a restart:

- a call waiting for approval stays pending and actionable, and a question stays open;
- a call that had not started is dispatched from its stored arguments;
- a call that was running is repeated only if its tool declares repetition safe, which means the tool enforces the
  idempotency key `tools.IdempotencyKey(ctx)` of the original invocation. Otherwise it is recorded as
  **Outcome unknown**, the agent is told, and nothing runs twice. Approval alone does not authorize a repeat;
- a call whose result was saved gets that result again without a new dispatch.
- a delegation continues: the caller repeats its `delegate` call with the original invocation, and the child run resumes from its saved messages.

Paused tasks stay paused. See the [sign-off record](v1-signoff.md) for the recovery checks.
