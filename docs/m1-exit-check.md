# Milestone 1 exit check

Run on 2026-12-02 against two fixture apps (`alpha`, `beta`, `APP_ENABLE_SCRIPTED=1`) and a
restored third (`gamma`). Chromium via Playwright, macOS, Docker 29.

## Observed

| Check | Result |
|---|---|
| Scripted task runs in each app; answer survives page reload and container recreation | pass |
| Sign out of alpha leaves beta signed in (one browser profile) | pass |
| Cookie names differ per app (`arb_alpha_session`, `arb_beta_session`); cookies are host-only | pass |
| Anonymous page, API and event-stream requests are refused (303 / 401) | pass |
| Page of beta cannot start a task or change settings in alpha (`Origin` check; response unreadable) | pass |
| Forged `Host` / `X-Forwarded-*` headers do not change the accepted origin | pass |
| Claim and reset tokens work once; repeated failed sign-ins are throttled | pass (Go tests, curl) |
| Provider key with changed ciphertext fails to decrypt | pass (Go test) |
| Key lost: app stops with restore guidance; restoring the key backup restores the credential | pass |
| Key lost, no backup: `credential-reset` deletes provider keys, keeps tasks and sessions; re-entered key works | pass |
| Dump + key restored into fresh volumes of a second installation: tasks, definitions, profile, settings, credential | pass |
| Streamed text reaches the browser before the call ends; deltas are not saved | pass (Go test with delayed scripted model) |
| Broken stream saves no partial message | pass (Go test) |
| Adapters tested against recorded streams: errors by class, cut inside a tool call, no usage, idle timeout, cancel | pass (Go tests) |

## Not done in this milestone

- **Firefox and Safari** were not run. Chromium resolved `*.localhost` names without an `/etc/hosts` entry.
- **Real provider check** (actual provider request and recorded model match the profile) needs a provider key. Not run.
  The tests use a recorded-stream server and a mock provider.
- **Fixture UI review with screenshots** (answer ready while a delegate awaits approval) needs delegation and approvals.
  It is done against live behavior in the Tasks UI PR.
- Shared-hostname ports: cookie names differ by app ID, so two apps on `localhost` with different ports do not
  overwrite each other's cookie. Each app still receives the other's cookie (ports do not isolate cookies); use one hostname per app.
