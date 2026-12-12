# arbeiterschaft
A template for self-hosted agent applications with a browser interface.

This public snapshot starts with a fresh history. The [v1 plan](v1-plan.md) and [sign-off record](docs/v1-signoff.md) refer to the original development history.

## Status

All nine v1 PRs are merged. The release is not signed off: see [docs/v1-signoff.md](docs/v1-signoff.md) for what was observed and what is still open. Results of the milestone 1 checks: [docs/m1-exit-check.md](docs/m1-exit-check.md).

## Run an app

Install and start Docker Desktop (or Docker Engine with Compose). On macOS or Linux, run this from a copy of the repository:

```sh
./start
```

The first run builds the app, chooses an unused app ID and local port, saves `.env`, and opens your browser. It can take several minutes. You do not need Go or Node installed. Complete the three browser steps: **Create your account → Connect your AI provider → Start your first task**. Provider tests and tasks can incur provider charges.

Run `./start` again to start an existing installation and open it. It preserves settings and data, and rebuilds changed code. The terminal prints the app URL. If the browser cannot open, it also prints a setup link. Keep that link private: it can contain a one-time account claim token. If the link expires or you reload before creating your account, run `./start` again.

```sh
./stop                       # stop the app; keep settings and data
docker compose logs app      # inspect startup errors
```

Build output is saved in `bin/start.log`. If a build fails, `./start` prints the last part of that log.

Use one repository copy per app. Automatic setup records the installation in `~/.arbeiterschaft/installations.json`, avoids registered IDs and ports, and checks whether the local port is free. An existing `.env` is never overwritten. Windows users can run the scripts in WSL with Docker integration enabled; native Windows shells are not supported.

Give each app its own hostname. Browsers share cookies between ports on one hostname.
Names under `.localhost` resolve to loopback in most browsers. Some systems need an
`/etc/hosts` entry. The app port is published on `127.0.0.1` only.

To choose the ID, port, or origin yourself, use the manual setup command instead (requires Go):

```sh
go build -o bin/arbeiter ./cmd/arbeiter
bin/arbeiter setup -id myapp -port 8081 -origin http://myapp.localhost:8081
./start
```

## Develop

```sh
(cd web && npm ci && npm run build)   # static export to web/out
cp -r web/out/. internal/ui/dist/     # embedded by the Go build
go test ./...                         # set TEST_DATABASE_URL to run migration tests
```

## First use

1. `./start` opens account setup with a one-time token supplied automatically. Choose a password of at least 12 characters. Manual fallback: `docker compose exec app /arbeiter token claim` prints a token you can paste into the claim page.
2. The next page asks you to connect your AI provider. Choose OpenRouter (or a custom provider), supply credentials, and select or enter a model ID. **Test and save** makes a small, potentially paid tool-call request. On success it saves the connection and profile together and sets the first app default. Failed tests save nothing. Existing defaults and agent overrides stay unchanged. You can resume from **Continue setup** on Tasks, or manage providers in **Settings → Providers**.
3. Select **Start your first task**, enter your request, and start it. Open `/tasks/<id>` from any signed-in browser.

Lost password: `docker compose exec app /arbeiter token reset`, then open `/recover/`. A reset signs out every session
and lifts a sign-in lockout.

## Backup and restore

```sh
scripts/backup.sh [dir]          # db.dump + installation.key
scripts/restore.sh <dir>         # into fresh volumes of a new installation, before the app first starts
```

The dump holds encrypted provider keys. `installation.key` decrypts them. Keep the two copies apart and restrict access.
If the key is lost and no backup exists, stop the app and run `docker compose run --rm app credential-reset`.
It creates a new key and deletes all stored provider keys. Other data stays. A password reset cannot recover the key.

## Definitions

Agents and skills are Markdown files with YAML front matter (`description`, `tools`, `delegates`, `skills`,
`model_profile`, `result_schema`, `skill_mode`, `questions`, `on_missing_decision_model`). Put them in
`definitions/<app id>/agents/*.md` and `skills/*.md` — or use ADK-style skill directories at
`definitions/<app id>/skills/<name>/SKILL.md` with optional `references/`, `assets/`, and `scripts/` subdirectories.
Portable `SKILL.md` front matter (`name`, `description`, `license`, `compatibility`, `metadata`, `allowed-tools`) is
preserved on import and export, and bundled resources are stored immutably alongside each skill revision and editable
in the browser editor. The first startup imports them. After that the browser editor changes them; every save is a new
immutable revision, and a save is rejected if someone else saved first.

By default (`skill_mode: progressive`), an agent receives a compact `<available_skills>` catalog in its system prompt
and calls the built-in `load_skill` and `load_skill_resource` tools on demand, pinned to the revisions captured when
the run started. For long results, both tools return a next byte offset. The agent can repeat the call with that
`offset` to continue reading. Set `skill_mode: eager` on an agent to inline full skill bodies into the system prompt instead.

An agent can also define structured `questions:` (`choice`, `score`, or `noul`) to run as a single-pass decision agent
on a System One model. When used as a delegate, setting `on_missing_decision_model: skip` lets a caller skip the
decision delegate cleanly if no decision model is configured.

Example ADK skill directory (`definitions/<app id>/skills/code-review/SKILL.md` + `references/checklist.md`) and an
agent using it:

```yaml
# definitions/<app id>/agents/reviewer.md
---
description: Reviews code changes against the team checklist.
skills: [code-review]          # progressive by default (set skill_mode: eager to inline)
---
Load the code-review skill and its checklist reference when reviewing changes.
```

Example single-pass decision agent (`choice`, `score`, and `noul` questions):

```yaml
# definitions/<app id>/agents/triage.md
---
description: Classifies incoming requests with a System One decision model.
on_missing_decision_model: skip   # optional for non-critical delegates (default: fail)
questions:
  queue:
    type: choice
    instructions: Which team should handle this request?
    criteria:
      billing: Invoices, refunds, and subscription changes
      support: Product bugs and usage questions
  urgency:
    type: score
    instructions: How urgent is this request?
    criteria: [low, medium, high]
  needs_human:
    type: noul
    instructions: Does this request require immediate human review?
---
```

Move definitions between apps:

```sh
docker compose exec app /arbeiter export /data/defs   # current revisions to Markdown
docker compose exec app /arbeiter import              # publish files in the import directory that differ
```

Use a dedicated export directory. Repeated exports replace each bundled skill's `references/`, `assets/` and
`scripts/` directories and remove the obsolete Markdown file when a skill changes format.

## Tools and approvals

Register an MCP server (streamable HTTP) in Settings while the app runs. Its tools are discovered and listed; an
offline server shows which tools are unavailable, to the owner and to the agent. Assign tools by exact identity
(`server__tool`) in an agent's `tools:` list. The runtime enforces the assignment itself. Per-agent rules decide
each call: `block` beats `ask`, and `ask` beats `allow`. A call that matches no rule takes the tool's default
(`ask` for external tools).

The app does not follow redirects from an MCP server. It reaches loopback only when the URL names it
(`127.0.0.1`, `localhost`); a hostname that resolves to loopback is refused. Private networks stay reachable,
because MCP servers often run next to the app. The agent sees only a fixed status for an offline tool
("its server is offline"); the server's own error text is shown to the owner only. A server may offer at most
128 tools; longer descriptions are cut and tools with a schema over 16 KiB are dropped.

### Web tools

Two built-in tools give agents web access. The default main agent lists both. An installation that existed before
this change keeps its main agent: add `web_search` and `web_fetch` to its `tools:` list in the browser editor.

- `web_search` sends the query to Brave Search and returns titles, URLs and snippets. Save a Brave Search API key in
  **Settings → Web search**. The key is stored encrypted. Each search can incur a charge from Brave. Default: `allow`.
- `web_fetch` reads one public page over HTTP or HTTPS and returns its text, up to 24,000 characters. It connects
  only to public addresses, checked after DNS resolution on every connection. It refuses loopback, private networks
  and cloud metadata addresses. It follows at most 5 redirects on the same host. A redirect to another host is
  returned to the agent as a new URL, so following it takes a new call that the policy decides again. Arguments
  other than `url` are refused. Default: `ask`, because a fetched URL can carry task data
  to any server.
- A `web_fetch` call runs without approval in two cases. The timeline shows the decision source.
  - `owner_message`: the exact URL is in text you wrote in this task: the task input, a message to the main agent,
    or an answer to a question. Markdown link targets count.
  - `search_result`: the exact URL is in a `web_search` result of this task, and you already approved a `web_fetch`
    to the same host in this task.

  Any other URL still waits for approval. A page can tell the agent to fetch a URL that carries task data, but that
  URL is new. Search results alone do not qualify: an attacker can get many static pages indexed and make the agent
  choose among them with a query built from task data. The first fetch from each host therefore needs your
  approval. An agent rule for `web_fetch` takes precedence over these checks. Add
  `{tool: web_fetch, decision: allow}` to an agent's `rules:` to skip all approvals.

Both tools return their output framed as untrusted data.

The **Network** page lists each HTTP request that the two tools sent, newest first: time, tool, URL, the IP address
and port that was dialed, the HTTP status, the duration and the task. Each redirect hop is its own row. A request
that the address check stopped shows as "Refused" with the address it tried. Filter by host, task, tool or result,
or select a host in the host summary. URLs can contain task data, so the page needs sign-in like the rest of the
app. Rows older than 30 days are deleted when a new row is saved. Model provider and MCP server traffic is not
listed.

```yaml
tools: [files__write, shell]
rules:
  - {tool: files__write, decision: block, args: {path: {regex: "/etc/.*"}}}   # regex must match the whole value
  - {tool: files__write, decision: allow, args: {path: {equals: "/tmp/notes.txt"}}}
  - {tool: shell, decision: allow, argv_prefix: [git, status]}                 # only for tools that declare an argv field
```

A pending call waits on the task page. An approval applies to that call and its exact arguments only.
Tool output reaches the model between nonce-tagged markers and is marked untrusted. Pending approvals wait in
the database, and a restart keeps them pending (see "Recovery after a restart").

### Database tools (MCP Toolbox)

The repository includes an opt-in [MCP Toolbox for Databases](https://github.com/googleapis/genai-toolbox) sidecar
configured in `toolbox/tools.yaml`. Plain `./start` does not launch it until you opt in with one command:

```sh
scripts/setup-toolbox-db.sh
```

That script builds and starts `db` and `app` (applying any pending migrations), creates or updates the least-privilege
`arbeiter_ro` Postgres role (saving `TOOLBOX_DB_PASSWORD` to `.env`), starts the `toolbox` sidecar
(`docker compose --profile toolbox up -d toolbox`), registers `http://toolbox:5000/mcp` via
`arbeiter mcp register toolbox http://toolbox:5000/mcp`, and imports `toolbox/ops-analyst.example.md` as the
`ops-analyst` agent only if it does not exist. The script uses `arbeiter import --seed-agent ops-analyst` with
the example on standard input. It leaves the import directory and existing definitions alone.
Use `scripts/setup-toolbox-db.sh --db-only` if you only want
to provision or rotate the `arbeiter_ro` database role.

`arbeiter_ro` receives read-only `SELECT` access strictly on observability and definition tables (`tasks`, `runs`,
`attempts`, `reservations`, `task_events`, `tool_invocations`, `egress_log`, `definitions`, `definition_revisions`,
`skill_resources`). Sensitive tables (`owner`, `auth_tokens`, `sessions`, `connections`, `mcp_servers`) remain
inaccessible.

Discovered tools (`toolbox__list-recent-tasks`, `toolbox__task-token-summary`, `toolbox__recent-tool-calls`,
`toolbox__recent-network-egress`) appear under **Settings → External tools (MCP)** and can be assigned to any agent
(or delegated to `ops-analyst`). You can also register any streamable HTTP MCP server from the CLI with
`docker compose exec -T app /arbeiter mcp register <name> <url>`.

To query your own databases (PostgreSQL, MySQL, BigQuery, AlloyDB, Spanner, etc.), add sources and parameterized SQL
tools to `toolbox/tools.yaml` and pass any extra connection variables through `compose.yaml` (or an override file).
For local development or interactive testing against the same config, you can also run the `toolbox` binary directly
with `--config toolbox/tools.yaml --stdio` or `--ui`.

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

## Delegation and follow-ups

An agent with `delegates: [other]` gets a `delegate` tool. The caller names an allowed agent and gives explicit
input. The delegate sees only that input and its own instructions. It runs under the same task budget, and its result
returns to the caller as untrusted tool output. A failed delegate returns its error to the caller and stays in the
timeline. Delegates may delegate in turn, up to a depth limit of 3. An agent with a `result_schema` must return JSON
that matches it, or its run fails.

```yaml
triggers:
  - {on: run.completed, agent: reviewer}   # start a follow-up when this agent saves a result
```

A trigger row commits in the same transaction as the saved result. A dispatcher reserves one slot under the task's
cap on triggered runs (5) and enqueues the follow-up in one transaction. A repeat of the same event and trigger
creates no second run. When the cap is reached, the follow-up is recorded as skipped with its cause. The task stays
running while follow-ups are active, and ends as **Completed with errors** if one failed.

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

Paused tasks stay paused. See `docs/v1-signoff.md` for what was and was not observed.

## Provider keys from the environment

In **Providers → Add provider**, choose **Environment variable** to store a variable name instead of an encrypted key. Only names in the comma-separated `APP_PROVIDER_KEY_ENVS` list are selectable. Missing or empty values stop requests; the app does not fall back to another credential. Values never appear in the settings response.

The supplied Compose file exposes `OPENROUTER_API_KEY` by default. Set it in the installation's `.env`, then recreate the app container with `docker compose up -d --force-recreate app`. Keep `.env` private. For another variable, add its name to `APP_PROVIDER_KEY_ENVS` and explicitly pass its value into the app service in a Compose override. A host variable alone is not available inside the container. Expose provider keys only, never unrelated application secrets.

Changing an environment value requires recreating the container. The saved connection continues to reference the same name. Back up the environment credentials separately; database backups contain only their names. **Rotate key** switches an existing connection to an encrypted stored key. **Remove key** removes either credential source.

## Choose models for tasks and agents

Settings holds providers and the app's default model. The model button opens a searchable dialog of current models with provider names. Search by model or provider, use arrow keys and Enter to select, refresh the list, or enter an exact ID when discovery is unavailable. OpenRouter lists are filtered for tool support. Selecting a model reuses or saves its provider/model pair without making a paid test call. Saved models and optional tool-call tests are under each provider.

A new task can choose a model before it starts. A task page can change that choice at the main agent's next model call, after any in-flight call and its tool results finish. The choice survives reloads, retries and restarts. It does not start a finished task or alter delegate models. Each attempt records the model actually used.

An agent editor has its own model control. The order for a root run is: task choice, agent override, the definition's `model_profile`, then the app default. Other runs omit the task choice. Clearing a choice restores inheritance. A deleted saved model causes an explicit error instead of silently using another model. Switching models retains the conversation; the new provider must support that history and its tools.

### Decision models and decision tasks

Settings also holds a **Default decision model** for structured System One decision models (such as `typesafe/jev-1.14`
on OpenRouter). You can select a decision model directly from an existing OpenRouter provider connection without
duplicating your API key or base URL, or connect a custom System One provider.

On the Tasks page, switch to **Decision** mode to submit standalone structured questions (`choice`, `score`, or `noul`)
directly to the decision model, or invoke decision agents as delegates from chat agents. Decision runs execute in a
single pass, return structured JSON results, can trigger `triggers:` follow-up runs on completion, and do not accept
follow-up chat messages. If a required decision model is not configured, the run reports an explicit error instead of
silently falling back to a chat model (unless an optional delegate opts into `on_missing_decision_model: skip`).
