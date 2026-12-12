![Arbeiterschaft · AI workforce. A crane lifts the app icon.](docs/images/banner.png)

**Run a team of AI agents on your own machine.** Give the main agent a task in your browser.
It can ask you a question, hand work to another agent you configure, or wait for permission to use a tool.

[Quick start](#quick-start) · [Try the example](#try-the-example) · [How it works](#how-it-works) · [Guides](#guides) · [Release status](#release-status)

<picture>
  <source media="(max-width: 600px)" srcset="docs/images/ask-mobile.png">
  <img alt="The agent asks when the volunteers and tools should be ready. You enter Friday, May 16." src="docs/images/ask.png">
</picture>

*Example with fictional data. The meeting notes leave out a deadline, so the agent pauses to ask.*

<details>
<summary>See the finished brief after you reply</summary>

<picture>
  <source media="(max-width: 600px)" srcset="docs/images/done-mobile.png">
  <img alt="The finished brief gives Maya and Lee until Friday, May 16 to confirm volunteers and collect tools." src="docs/images/done.png">
</picture>

</details>

## Quick start

Start Docker Desktop or Docker Engine with Compose. Use a terminal on macOS or Linux.
On Windows, use WSL with Docker integration enabled.

```sh
git clone https://github.com/bl4ck3lk/arbeiterschaft.git
cd arbeiterschaft
./start
```

The first build can take several minutes. When the browser opens, create an account and connect a model provider.
Keep the setup link private. It can contain a one-time token.

**Costs and data.** The app runs locally. Model requests go to the provider you select.
Provider tests and tasks can incur charges.

Run `./stop` to stop the app and keep your data. Run `./start` again to return to your workspace.

## Try the example

Select **Start your first task**. Paste this request into **New task** and select **Start task**.

> Draft a short project brief for the repair café at the library. Maya will recruit volunteers.
> Lee will collect tools. Ask me for the deadline before writing the brief.

When the task shows **Needs input**, enter **Friday, May 16** and select **Send answer**. The agent can now include the date
and both assignments in the brief. The exact wording depends on your model.

## How it works

The Go server runs the agents and saves task history in PostgreSQL. You can close the browser and return
to the same task. If a tool needs approval, you can inspect its arguments before you decide.

```mermaid
flowchart TD
    UI[Your browser] <-->|Tasks and approvals| App[Go server]
    App <--> DB[(PostgreSQL)]
    App --> Main[Main agent]
    Main -->|Delegate work| Helper[Optional agents]
    Main --> Runtime[Model calls and tool permissions]
    Helper --> Runtime
    Runtime --> Provider[Model provider]
    Runtime --> Tools[Built-in tools and MCP servers]
    style App fill:#c7222e,stroke:#17191a,color:#ffffff
    style UI fill:#f1ecdf,stroke:#17191a,color:#17191a
    style Helper fill:#d1ddd8,stroke:#17191a,color:#19332d
```

For example, you can configure a reviewer to check the draft. The reviewer sees the input the main agent
sends it and its own instructions. Both agents share the task’s token and turn limits.

## Guides

- **[Setup and maintenance](docs/setup.md)** covers provider keys, model selection, backups and local development.
- **[Agents, skills and tools](docs/agents.md)** explains how to add a reviewer, set approval rules and connect Model Context Protocol (MCP) servers.
- **[Running and recovering tasks](docs/tasks.md)** covers questions, token and turn limits, retries and restarts.

## Release status

[![CI](https://github.com/bl4ck3lk/arbeiterschaft/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/bl4ck3lk/arbeiterschaft/actions/workflows/ci.yml) · [MIT license](LICENSE)

Release checks are incomplete. The [sign-off record](docs/v1-signoff.md) lists what was tested and what remains open.
The [v1 plan](v1-plan.md), [initial checks](docs/m1-exit-check.md) and sign-off record refer to development before this public snapshot.
