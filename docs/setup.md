[Arbeiterschaft](../README.md) / [Guides](../README.md#guides)

# Setup and maintenance

[Run an app](#run-an-app) ·
[First use](#first-use) ·
[Provider keys from the environment](#provider-keys-from-the-environment) ·
[Choose models for tasks and agents](#choose-models-for-tasks-and-agents) ·
[Backup and restore](#backup-and-restore) ·
[Develop](#develop)

## Run an app

Install and start Docker Desktop or Docker Engine with Compose. Run the commands in this guide from the root of your repository copy.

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

## First use

1. `./start` opens account setup with a one-time token supplied automatically. Choose a password of at least 12 characters. Manual fallback: `docker compose exec app /arbeiter token claim` prints a token you can paste into the claim page.
2. The next page asks you to connect your AI provider. Choose OpenRouter (or a custom provider), supply credentials, and select or enter a model ID. **Test and save** makes a small, potentially paid tool-call request. On success it saves the connection and profile together and sets the first app default. Failed tests save nothing. Existing defaults and agent overrides stay unchanged. You can resume from **Continue setup** on Tasks, or manage providers in **Settings → Providers**.
3. Select **Start your first task**, enter your request, and start it. Open `/tasks/<id>` from any signed-in browser.

Lost password: `docker compose exec app /arbeiter token reset`, then open `/recover/`. A reset signs out every session
and lifts a sign-in lockout.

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

## Backup and restore

```sh
scripts/backup.sh [dir]          # db.dump + installation.key
scripts/restore.sh <dir>         # into fresh volumes of a new installation, before the app first starts
```

The dump holds encrypted provider keys. `installation.key` decrypts them. Keep the two copies apart and restrict access.
If the key is lost and no backup exists, stop the app and run `docker compose run --rm app credential-reset`.
It creates a new key and deletes all stored provider keys. Other data stays. A password reset cannot recover the key.

## Develop

Run these commands from the repository root. For database tests, set `TEST_DATABASE_URL` to a disposable PostgreSQL database. The tests replace its public schema.

```sh
(cd web && npm ci && npm run build)   # static export to web/out
cp -r web/out/. internal/ui/dist/     # embedded by the Go build
go test ./...
```
