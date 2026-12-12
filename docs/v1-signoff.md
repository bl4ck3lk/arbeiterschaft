# V1 sign-off record

Revision: `main` at `febe767` (all nine v1 PRs and the follow-up PRs #12 to #15). Observations dated 2026-12-02 and 2026-12-03.
This record lists what was observed and what was not.
**Release is not signed off.** Check 2 is observed through OpenRouter only. Part of check 3 is open: Firefox and Safari, and a review of the UI with real model events.

## 1. Portability and isolation: observed

Three fixture apps built from `main` and run at once (`alpha` 38401, `beta` 38402, `gamma` 38403), each with its own agents,
skills, tools and model. No change to shared runtime, schema or frontend.

| Item | Result |
|---|---|
| Distinct definitions and tools per app | observed: `alpha` has `main` with `files__ping`; `beta` has `main` (delegates to `reviewer`) and `notes__save`; `gamma` has `main` with the `style` skill and no tools. Each app lists only its own. |
| Separate cookies, settings, credentials and task histories; sign-out of one leaves the others signed in | observed in one Chromium browser: each origin showed only its own task and model; after signing out of `beta`, `alpha` and `gamma` stayed signed in |
| Credential rotation and model change in one app | observed: rotating `alpha`'s key (`has_key` false to true) and changing its model to `alpha-model-2` left `beta` and `gamma` unchanged; the key survived a container recreate |
| Idle memory, before the first sign-in | app 17 MiB resident (local binary, same code), measured once |
| Idle memory, after a sign-in | app 150 MiB, db 45 MiB per stack (`docker stats`, three stacks, a few tasks each). The first password hash allocates 64 MiB (argon2id) and the Go heap stays resident afterwards. The 2026-12-02 figure of 14 to 22 MiB was taken before any sign-in. |
| Disk per stack | pgdata 48 MiB, data 4 KiB, key 8 KiB |
| Shared image sizes | app 33.2 MB, `postgres:17-alpine` 416 MB |
| Conditions | Docker 29.9.3, Compose 5.7.0, macOS on arm64 (Docker Desktop VM, 14 CPUs, 7.7 GiB). Not a clean-host measurement. |

## 2. One real model handoff: observed through OpenRouter

Observed 2026-12-03 against a local build of `main` at `a858212` (local binary, PostgreSQL 17, task limit 20,000 tokens, 8 turns).
Both connections used `https://openrouter.ai/api` with one OpenRouter key, so the check ran through one gateway.

| Format | Model | Test tool call | Delegation task |
|---|---|---|---|
| OpenAI Chat Completions | `openai/gpt-4.1-mini` | ok | The main agent called `delegate`. The reviewer answered. The main agent quoted the answer. Completed, 3 turns, 615 tokens. |
| Anthropic Messages | `anthropic/claude-haiku-4.5` | ok | Same sequence. Completed, 3 turns, 2,351 tokens. |

**Not observed:** a direct call to the OpenAI or Anthropic endpoints. OpenRouter translates between formats on its side.
A model choosing between several delegates, a model asking a question, and a tool outside `delegate` were not tried.

## 3. One complete owner journey: observed in one browser

Observed in Chromium on one machine: create an agent and edit it in the editor, start a task, approve a pending action,
follow the timeline, answer an agent question, message the main agent, pause and resume, raise a budget, reopen the stable
task link. The 2026-12-03 run used the restyled UI (PR #15). **Second device, observed 2026-12-03 (reported by the owner, not recorded by me):** a phone on the same Wi-Fi network opened the app at the Mac's LAN address
over plain HTTP, signed in, and opened a task that the Mac had started, using its `/tasks/<id>` link. The phone browser was not recorded.
**Not observed:** a tunnel or HTTPS origin, Firefox and Safari on desktop, and the UI review with events from a real model.

## 4. Repeatable failure checks: observed

Go tests, run with `-race`, against PostgreSQL 17 (permission boundaries, invalid definitions, structured results,
cancellation, limits, duplicate triggers, model outages, restart recovery, a worker that loses its lease).

Against recreated containers with persistent volumes (2026-12-03, `docker compose kill app`, then `up -d --force-recreate app`):

| State at the kill | Result after the recreate |
|---|---|
| Pending approval | still pending, approved in the browser, task completed |
| Pending question | still open, answered in the browser, task completed |
| Paused task (with a pending approval) | still paused; resumed and approved, task completed |
| Model call in progress (main agent) | attempt marked interrupted and retried; task completed about 39 s after the recreate |
| Delegation in progress (child model call) | timeline shows "Repeated delegate after a restart with its original key"; the child resumed, the main agent used its result, task completed about 36 s after the recreate |

Not repeated in containers (Go tests only, with a second runtime on the same database): crash after a tool acts, crash
after the result was saved, a worker that loses its lease.

## Known limits

- A restarted run takes up to the lease (30 s) plus the poll interval (5 s) to resume. About 36 to 39 s was observed.
- A resumed run keeps its saved agent and skill text. Tools, delegates, rules, triggers and the model choice are read
  again, so a tightened permission applies to a resumed run. Retry uses the current definition unless the agent
  changed between chat and decision mode. In that case, it retains the saved instructions and mode.
- A delegation open at a restart continues, but a tool the child already started can run again only if it is repeat safe.
- Per-write fencing after a lapsed lease is not implemented. A heartbeat stops a worker within a third of the lease.
- The first sign-in raises app memory to about 150 MiB because of the password hash.
- One recovery-area test failed once locally and one control test failed once in CI (`TestPauseHoldsAcrossRestartAndResumeContinues`, `calls=0`).
  The CI failure had a known cause (fixed waits) and was fixed. The local failure's output was not captured; I think it had the same cause. It has not been reproduced.
- Moving a `Needs input` question between tasks, side questions, Telegram and notifications are v1.1.

## Not verified (deployment paths)

A specific reverse proxy, TLS termination, and hosts other than Docker Desktop on macOS.
