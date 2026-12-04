---
name: mcm-dev
description: Compact map of the MineCManager repo (Go Panel/Agent/Fleet, embedded web UI, remote.py, setup.py, Paper bridge). Load before any code change here to locate files and invariants without exploring.
---

# MineCManager — dev map (read this instead of exploring)

Go 1.25 monorepo, module `github.com/JIRAYUTRPY/MineCManager`. UI text is Thai. Deps: x/crypto/ssh, aws-sdk-go-v2 s3 (R2), modernc sqlite, yaml.v3. No frameworks: stdlib `net/http`, routing by `if path == ... && r.Method == ...`.

## Layout (biggest files first = read only the slice you need with grep/sed -n)
| Path | What |
|---|---|
| `cmd/panel/main.go` | `server`, `config` (panel.json keys/nodes), `scopes` map (l.68, **add new scope here**), `validate`, `authorize(r,scope)`, `allowedNode`, audit `record`, `handleAPI` (proxy /v1/* to agents, /v1/fleet/* → fleet.Service), `main` |
| `cmd/panel/accounts.go` | browser sessions/cookies, login limiter, `handle` entry, `accountAPI`: /v1/auth/{session,bootstrap,login,logout}, /v1/me/{password,preferences/<page>}, /v1/manage/{users,roles} (needs `users:manage`) |
| `cmd/panel/ui.go` | `pages` table (ID, Path, Title, Group, Scopes, pref Fields) → nav + access; `//go:embed web/*` |
| `cmd/panel/web/` | `layout.html` shell; `app.js` shared; `fleet.{html,js}`, `hosting.js`, `nodes.{html,js}`, `manage.{html,js}`, `panel.css` (vanilla JS) |
| `cmd/panel/admin.go` | keys/node registration admin API, atomic `persist`, audit page |
| `cmd/panel/updates.go` + `internal/updates` | GitHub release update targets (/v1/fleet/updates, update-targets) |
| `cmd/panel/init.go` | first-run init (admin-key.txt, vault.key) |
| `cmd/panel/transport.go`, `internal/transport` | mTLS client/server (TLS1.3) |
| `internal/accounts/` | SQLite users/roles/sessions/preferences (`store.go`, `manage.go`); `User.Has(scope)` |
| `internal/fleet/service.go` | `Service.Handle` routes /v1/fleet/{hosts,hosts/test,discover,zones,jobs,cloud,schedules}; `Run`/`tick` = single durable job worker + schedules |
| `internal/fleet/store.go` | AES-GCM vault state: Host, Cloud, Job, Schedule; `publicHost/publicJob` redact secrets |
| `internal/fleet/logs.go` | live console: `logf(ctx,…)` sink, per-job bounded log, `GET /v1/fleet/logs/<id>?since=N` (not audited); remote.py `log()` → `MCM_LOG` stdout frames, `run(..., live=True)` streams cmd output (no secrets!) |
| `internal/fleet/{ssh,enrollment}.go` | SSH runner w/ pinned fingerprint; host enroll/probe (public IP change re-queues dns-bind) |
| `internal/fleet/{cloudflare,cloudapi,hosting,storage}.go` | Hosting page: CF token/OAuth + capabilities, /v1/fleet/cloud* + zones routes, dns-bind/unbind, tunnel-setup/remove (token file for the compose `cloudflared` sidecar), panel-dns, R2/S3/custom storage (`storageClient`, derived R2 keys). Panel-side jobs listed in `cloudActions` + `Panel.panelJobs` (app.js). Docs: docs/hosting-th.md |
| `internal/remote/remote.py` | **embedded** Python run on VM via sudo; stdin frame `MCM_INPUT_V1`+JSON; `main(q)` dispatches `action`: metrics, servers, deploy, files/read/write, backup, restore, r2-restore, migrate (+rollback), backups, service, command |
| `cmd/vm-agent/` | **mcm-vm-agent** (root, 1/VM): dials out to the Panel (WebSocket+mTLS), streams `state`, runs jobs with `remote.py`, tails journals, hosts `internal/agentapi` per server |
| `internal/agentapi/` | per-server agent API (plugins, config, snapshots/backup, metrics, jar validation, paper proxy); `cmd/agent` = standalone per-server agent |
| `internal/agentproto/` | stdlib WebSocket + agent message types (`hello/state/job.*/tail/http.*`) |
| `internal/fleet/{hub,agent,events}.go` | agent endpoint + reverse SSH tunnels, `agentRunner`, node transport, SSE (`events`, `tail`, `logs/<id>/stream`); jobs need a connected agent (`RequireAgent`) |
| `paper-bridge/` | Java Paper plugin (Maven, Java 21) |
| `setup.py` | release installer: subcommands `panel`, `game`, `pair`, + update service ops; Ubuntu root |
| `api/openapi.yaml` (agent/panel), `api/fleet-openapi.yaml` | contracts — update when adding routes |
| `docs/*.md` | architecture.md, fleet-architecture.md (trust/paths), panel.md, Thai install/rbac/release docs |

## Auth model
- Two credential types: API keys (hashed, in panel.json, may be node-restricted) and human accounts (SQLite, role → scopes, session cookie).
- Scopes: admin:fleet, nodes:read/control, plugins:read/write, configs:read/write, backups:read/write/restore, admin:keys, admin:nodes, audit:read, players:read, inventory:read/write, resources:read, users:manage.
- `admin:fleet` = root over all VMs; fleet calls re-check authorization by actor at dispatch (`fleetGuard`).

## Invariants (don't break)
- Audit: fsync intent before dispatch, result before success; audit failure = fail-closed. Never auto-retry mutations.
- Atomic writes (stage+fsync+rename, 0600). Secrets never returned in API reads.
- remote.py: no shell interpolation of user values; ValueError messages only are shown; uses `/var/lib/minecmanager/control.lock`.
- Standalone `cmd/agent` never takes arbitrary commands. The Fleet VM agent is root by design (Panel = root of its VMs); it only accepts jobs from the Panel over mTLS + per-VM token.

## Adding things (checklist)
- New panel page: row in `pages` (ui.go) + section in web html/js + scope in `scopes` if new.
- New fleet action: case in `remote.py main` + job input handling in `service.go` + UI in `fleet.js` + `api/fleet-openapi.yaml` + test in `scripts/test-fleet-remote.py` / `service_test.go`.
- New panel/agent route: handler + openapi.yaml + test in `cmd/*/…_test.go`.

## Local env (this Mac)
- No Go/gofmt on host, and Python is 3.9 (remote.py needs 3.11+). Run checks in Docker: `docker run --rm -v "$PWD":/src -v mcm-gomod:/go/pkg/mod -v mcm-gocache:/root/.cache/go-build -w /src golang:1.25 sh -c '…'`.
- Dev Panel with hot reload: `docker compose -f compose.yaml -f compose.dev.yaml up -d` (watcher `deploy/panel-dev.sh`). Check it with `docker compose logs --tail=5 panel` and http://127.0.0.1:9080.
- `gh` is at /opt/homebrew/bin/gh. The remote is SSH.

## Verify (mirror CI, run cheapest first)
```bash
gofmt -l cmd internal          # must be empty
go vet ./... && go test -race ./...    # or narrow: go test ./internal/fleet -run X
python3 scripts/smoke-test.py           # real binaries, fake systemctl
python3 scripts/test-fleet-remote.py    # remote.py
```
Browser/Ubuntu tests (Playwright, OpenSSH) run in CI only; release: tag `v*` → `.github/workflows/release.yml`.

## Token-saving rules
- Don't Read large files whole (`api/openapi.yaml` 1900 lines, `setup.py` 31KB, `main.go` 15KB): `grep -n` then `sed -n a,bp`.
- Code style is dense one-liners; match it, keep diffs small.
- Git: branch `feat/<name>`, PR to main.
