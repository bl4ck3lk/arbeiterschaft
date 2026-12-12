[Arbeiterschaft](../README.md) / [Guides](../README.md#guides)

# Agents, skills and tools

[Definitions](#definitions) ·
[Delegation and follow-ups](#delegation-and-follow-ups) ·
[Tools and approvals](#tools-and-approvals)

## Definitions

Agents and skills are Markdown files with YAML front matter (`description`, `tools`, `delegates`, `skills`,
`model_profile`, `result_schema`, `skill_mode`, `questions`, `on_missing_decision_model`). Put them in
`definitions/<app id>/agents/*.md` and `skills/*.md` — or use ADK-style skill directories at
`definitions/<app id>/skills/<name>/SKILL.md` with optional `references/`, `assets/`, and `scripts/` subdirectories.
Portable `SKILL.md` front matter (`name`, `description`, `license`, `compatibility`, `metadata`, `allowed-tools`) is
preserved on import and export, and bundled resources are stored immutably alongside each skill revision and editable
in the browser editor. The first startup imports them. Each save in the browser editor creates a new
immutable revision. The editor rejects the save if someone else saved first.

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

Two built-in tools give agents web access. The default main agent lists both. If your existing main agent lacks
these tools, add `web_search` and `web_fetch` to its `tools:` list in the browser editor.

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
the database, and a restart keeps them pending (see [Recovery after a restart](tasks.md#recovery-after-a-restart)).

### Database tools (MCP Toolbox)

The repository includes an optional [MCP Toolbox for Databases](https://github.com/googleapis/genai-toolbox) sidecar
configured in `toolbox/tools.yaml`. To enable it, run this command from the repository root.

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
