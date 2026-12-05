# Fleet control plane (v0.3)

The panel-only Compose deployment serves the Thai UI at `/fleet`. After account login, the overview links to the scoped Agent/Paper pages at `/nodes`; integrations use `/v1/nodes`. Fleet does not auto-register its servers with that API: it is an additional privileged host control plane.

## Trust and execution

- A dedicated `admin:fleet` scope grants access to all enrolled hosts, OS operations and cloud credentials. Node-restricted administrative keys are rejected by existing config validation. This is intentionally a root-administrator trust boundary, not a multi-tenant sandbox.
- Host enrollment accepts a private and/or public IP, password or private key, SSH port, username and independently confirmed SHA256 host fingerprint. Discovery aborts the handshake before authentication. Each connection tries the private IP first, then the public IP. It moves on only when an IP is unreachable or presents a different host key. Credentials are sent only after the pinned key matches, so an authentication failure is final. Each execution verifies the pinned fingerprint. A test-only request reads CPU, RAM, disk and uptime through sudo. Create and replace requests run the same probe before committing credentials and recheck authorization and the observed registration before saving. Changing the SSH endpoint or fingerprint waits for pending jobs to finish (409).
- Credentials, job bodies/results, schedules and Cloudflare configuration live in one AES-256-GCM authenticated vault. The random nonce changes for each atomic write. The separate 32-byte key is required to recover state. Secret fields are omitted from reads. File permissions and backup encryption remain part of key protection.
- A single durable worker claims jobs before contacting a VM. Authorization is checked again by actor ID at dispatch. Audit intent must sync before execution. Result audit failure means an unknown outcome, not safe-to-retry. Interrupted work is never automatically replayed; queued work can continue after restart.
- VM commands carry the fixed, embedded Python program over SSH. JSON input is framed on stdin; user values are not interpolated into shell command text. A password may be consumed by sudo, and the frame parser also handles passwordless sudo. SSH key authentication requires passwordless sudo unless a password is also supplied.
- VM operations require root/sudo. The metrics probe reads kernel counters without creating a state directory or taking the VM lock. Other operations use `/var/lib/minecmanager/control.lock`. Jobs still share the Panel worker. SSH has network/handshake timeouts, jobs have a 45-minute context, OS commands have a 120-second limit, remote stdout and editor sizes are bounded.
- OS command execution is deliberately arbitrary root Bash after explicit confirmation. It is not appropriate for untrusted plugin admins. The terminal is non-interactive; no PTY/WebSocket terminal, automatic firewall safety rollback, or package-management transaction UI is implemented.

## Live console

Jobs and host enrollment stream progress to a console in the UI. The UI polls `GET /v1/fleet/logs/<id>?since=N` every second, like Jenkins progressive console text. Enrollment uses `?log=<random hex>` and reads `enroll-<hex>`. The remote program writes `MCM_LOG <json string>` lines on stdout. The SSH runner routes them to the console and keeps the rest of stdout as the result. Remote stderr stays discarded. Only commands marked `live=True` stream their own output: apt, systemctl, and the new server's journal until Minecraft prints `Done`. Do not mark commands that can print secrets. Console polls are not audited. Logs are bounded: 5000 lines in memory per run, 50 runs kept in memory, and the last 100 lines persisted in the vault for the 200 most recent jobs.

## Paths and platform behavior

| Path | Purpose |
|---|---|
| Panel `/data/panel.json` | Existing API key digests and Agent registrations |
| Panel `/data/accounts.sqlite3` | Human accounts, role grants, sessions and per-user page selections |
| Panel `/data/fleet.vault` | Encrypted host/cloud/job/schedule state |
| Panel `/data/vault.key` | Raw 32-byte AES key, never regenerate for an existing vault |
| Panel `/data/admin-key.txt` | Initial administrative credential; protect/rotate after setup. `MCM_ADMIN_KEY` (32+ chars) replaces it on every start, for hosts without a shell. Only its SHA-256 is stored, and setting it re-enables a revoked `bootstrap` key. |
| Panel `/data/audit.jsonl` | Existing fsynced intent/result journal |
| VM `/srv/minecmanager/<id>` | Game files, write access restricted by service sandbox |
| VM `/etc/systemd/system/mcm-<id>.service` | Generated service |
| VM `/var/lib/minecmanager/servers/*.json` | Build, port, RAM and path metadata |
| VM `/var/lib/minecmanager/backups/<id>` | Archives and SHA256 sidecars |
| VM `/var/lib/minecmanager/file-history` | Original versions of edited OS files |

Minecraft services currently share the `mcm-game` Linux user; systemd restricts writes to each server root but this is not tenant-level confidentiality isolation. Deploy refuses existing paths/units; a failed install retains partial artifacts. Memory reservation uses managed metadata, not a guarantee against other workloads or JVM native-memory pressure. Java major comes from Mojang release metadata; only 17/21/25 are supported. Upstream availability and apt packages determine whether a requested version can deploy.

## Hosting: Cloudflare, Tunnel and storage

One Cloudflare credential drives all hosting work, stored in the vault and never returned: an API token (recommended; the Hosting page links to Cloudflare's token form with the permissions selected: Zone Read, DNS Edit, Cloudflare Tunnel Edit, Workers R2 Storage Edit, Account Settings Read) or, when `MCM_CF_OAUTH_CLIENT_ID` names an OAuth client registered on the account, an OAuth access/refresh token (PKCE S256, state bound to the signed-in user, refreshed before expiry). Whoever holds `admin:fleet` can therefore change DNS, the Panel's public hostname and backup storage on that account. Cloudflare calls go to fixed official HTTPS hosts and run on the Panel as audited jobs with a live console.

- **Game domains** (`dns-bind`): A/AAAA to the VM's public IP, always DNS only (Cloudflare's proxy does not carry Minecraft TCP), plus `_minecraft._tcp` SRV when the port is not 25565. Records are upserted by type+name, so re-binding never duplicates. A changed public IP re-queues `dns-bind` for that VM's domains; removing a VM queues `dns-unbind`. A deploy with `dns_zone` chains `dns-bind`; a DNS failure does not fail the deploy. Opening the game port in the VM/cloud firewall stays the operator's job.
- **Panel domain**: `tunnel-setup` creates a remotely managed Cloudflare Tunnel, routes the hostname to `MCM_TUNNEL_ORIGIN` (compose: `http://panel:9090`), sets a proxied CNAME and writes the tunnel token to `MCM_TUNNEL_TOKEN_FILE` (0600, on a volume shared only with the `cloudflared` service, which runs as the Panel's uid). Tunnel traffic arrives on the separate `MCM_TUNNEL_LISTEN` listener, the only one that trusts `Cf-Connecting-Ip`, so the login limiter and audit see the visitor's IP. A public Panel exposes its login page to the internet: use strong passwords and preferably Cloudflare Access in front. `panel-dns` is the alternative for a Panel with its own public IP. VM agents keep using the SSH reverse tunnel (or `MCM_AGENT_URL`): their mutual TLS cannot pass through Cloudflare's edge.
- **Storage**: Cloudflare R2 (account endpoint; S3 keys derived from the API token — access key ID = token ID, secret = SHA-256 of the token — or explicit keys), AWS S3 (region) or any S3-compatible endpoint (path-style). `storage-test` proves write/read/delete. The worker sends the VM a one-hour presigned PUT URL, never the keys. The VM streams its stopped-server archive directly to the bucket; single PUT, no multipart/resume; local backups remain if upload fails. Bucket retention is the provider's lifecycle setting, independent of the local count. Listing returns up to 1,000 objects.

Backup briefly stops/restarts a running game; no live save-off/save-all integration is assumed. Symlinks/special files are refused. Backup and restore require a loaded unit in a stable active or inactive state. Restore checks again before replacing the root. Local restore verifies SHA256, uses safe tar extraction and stages a new root while preserving the old one. R2 restore downloads to the VM, verifies the operator-provided original backup SHA256, then uses that flow. Restore remains stopped and has a two-rename crash window. File history, previous roots, audit and vault backups require operator retention/monitoring.

### Version migration

`migrate` moves a server to a newer release, or from vanilla to Paper/Purpur, or between Paper and Purpur. It never moves a server to an older release, because Minecraft cannot open a world saved by a newer one. It also refuses any move to or from Fabric, and from Paper or Purpur to vanilla: mods and plugins do not carry over, and vanilla cannot read Paper's split Nether and End.

The migration runs in this order, so the server stays up while the new JAR downloads:
1. Resolve the new JAR upstream, download it and verify its checksum. Install the required Java if it is missing.
2. Stop the server and archive the whole tree into the normal backup folder.
3. Swap `server.jar` and update the unit's `ExecStart` Java.
4. Record `previous` (the old release and the archive) in the server record.
5. Start the server again if it was running, and wait for Done.

If any step fails before the swap, the staged JAR is removed and the old release starts again.

`rollback:true` restores the pre-migration archive through the normal restore flow, then puts back the previous Java and record. Restore keeps the migrated tree as a previous root.

Backup retention can prune the pre-migration archive. Rollback then refuses and names the missing file. Plugins, mods and the Paper bridge are only listed as warnings; the operator must check that each one supports the new release. The VM agent embeds `remote.py`, so a VM needs an agent built with this action.

## VM agent (Jenkins-style inbound agent)

After a VM is added (SSH fingerprint and credentials checked), the only thing SSH does is install **mcm-vm-agent**. Every later operation goes through the agent, and the API refuses jobs for a VM whose agent is not connected (`409`). Hosting jobs (Cloudflare, storage) run on the Panel and are not affected.

- **Install (`vm-agent-install`, once per VM, over SSH).**
  - The Panel ships the binary for the VM's architecture, built into the Panel image (`MCM_AGENT_BUNDLE`), together with a client certificate from the vault CA (CN `mcm-vm-agent-<host>`) and a 64-hex token. For Paper 1.21.x and 26.x servers it also ships the Paper bridge.
  - The binary, certificate and token are added to the job only at dispatch and never stored in the job record.
  - On the VM it writes `/opt/minecmanager-agent/mcm-vm-agent`, `/etc/mcm-agent/{agent.json,paper.env,tls/}` (all `0600` root) and the unit `mcm-vm-agent.service` (`User=root`, `Restart=always`).
  - Every server tree becomes group `mcm-game` writable with setgid directories, and game units get `UMask=0007`, so files written by the agent stay usable by the game.
  - The older per-server `mcm-agent.service` and its polkit rule are removed.
- **Trust.** The agent runs as **root** and replaces SSH for everything: deploy, service control, files, OS commands, backups and the agent API of every server. Whoever controls the Panel, or holds `admin:fleet`, is root on every VM with an agent.
- **Connection.** The agent dials out to the Panel and keeps one WebSocket (`internal/agentproto`, RFC 6455, stdlib only) over TLS 1.3:
  - The Panel's agent endpoint (`MCM_AGENT_LISTEN`, default `127.0.0.1:47811`) requires a client certificate from the vault CA and checks that its CN, the `X-Mcm-Host` header and the token from the vault all belong to the same VM.
  - The newest connection for a VM replaces the old one. Agents reconnect with backoff from 1 to 30 s.
  - If `MCM_AGENT_URL` is set (a URL the VMs can reach), agents dial it directly.
  - Otherwise the Panel holds an **SSH reverse tunnel** per VM (`tcpip-forward` of VM `127.0.0.1:47811`) with keepalives, and the agent dials `https://127.0.0.1:47811` on its own VM. Agents verify the Panel certificate name `mcm-panel` in both cases.
- **Messages.**
  - `hello`: the first message after connecting.
  - `state`: sent every 2 s when changed, and at least every 10 s. It carries metrics read from `/proc` and the Fleet servers with their `systemctl is-active` state.
  - `job.run`/`job.log`/`job.done`: the same `remote.py` (`internal/remote`) and stdin frame as SSH, with `MCM_LOG` lines streamed. Jobs on a dropped connection fail as disconnected and are never retried.
  - `tail.start`/`tail`: `journalctl -f` of one server.
  - `http.req`/`http.res`: the per-server agent API (`internal/agentapi`), hosted in-process for each server.
- **Nodes.** Every server reported by a connected agent becomes node `<host>-<server>` (`fleet: true` in `panel.json`, no token env), so the plugin, config, snapshot and player pages work for every Fleet server. Node requests travel over the agent connection.
- **Realtime to the browser (server-sent events).**
  - `GET /v1/fleet/events` pushes `status` (every VM: agent, live metrics, servers) and `jobs` (without results) whenever they change.
  - `GET /v1/fleet/logs/<id>/stream` streams a job console.
  - `GET /v1/fleet/tail?host=&server=` streams a server's journal. Opening a tail is audited.
- **Bridge.** The bridge supports Paper 1.21.x and 26.x (`api-version: '1.21'`, Java 21 bytecode built against paper-api 1.21.1; CI also compiles it against the 26.x API). It is installed for those servers and loads on their next restart. The release gate lives in `bridgeRelease` (agent.go), `BRIDGE_RELEASE` (remote.py) and `bridgeFits` (app.js).

## Validation and remaining acceptance

Go tests cover authenticated vault persistence, redaction, revocation, audit failure, job restart semantics, schedule dispatch, host validation, S3 signing, DNS defaults, real SSH protocol host-key verification, input framing and initialization. Python tests exercise filesystem edits, stale writes, backup/restore checksums, server restart on failure, deployment validation and bounded command execution in temporary directories. Browser CI covers UI operations with a mocked runner and enrolls a loopback OpenSSH host from Chromium on a disposable Ubuntu 24.04 runner. The latter uses the Panel binary, a generated SSH key and the running system manager. It checks rejected credentials, fingerprint mismatch, real metrics, backup of an active fixture service, its restart, verified restore and preservation of the previous root.

The Ubuntu test service runs a small process and contains a sample world file. Gameplay, DNS changes and transfers to a live R2 bucket require acceptance with the selected game build and provider account.

## Server settings, whitelist and RCON

- `settings` and `whitelist` jobs edit eula.txt, a fixed set of server.properties keys and whitelist.json as typed values (never free text); files stay `mcm-game`-owned and 0660.
- Whitelist adds are resolved with Mojang on the Panel; the VM only receives verified `{uuid, name}` pairs.
- A running server picks changes up over RCON on 127.0.0.1. RCON gets a random 43-character password, and a unit drop-in (`40-mcm-rcon.conf`, `ExecStartPre=+`) adds an iptables/ip6tables rule dropping non-loopback traffic to the RCON port before every start. The agent's config API masks `rcon.password` and keeps it when the mask is saved back.
- `whitelist:read` / `whitelist:write` actors (sessions or node-restricted API keys) may run only `whitelist-list` / `whitelist` jobs, through `/v1/nodes/{node}/whitelist`; the worker re-checks scope and node at dispatch (`ActionGuard`).
- `rcon:execute` actors run `rcon` jobs (one command, one line, ≤1000 bytes) through `/v1/nodes/{node}/rcon`. A key's `rcon_commands` (first word) is enforced on request and again at dispatch; the audit records the command name only.
- Ranks (`/v1/nodes/{node}/ranks`, `ranks:read` / `ranks:write`) are not Fleet jobs: the Panel resolves the player with Mojang, checks the key's `rank_groups`, and calls the node's Paper bridge through its agent (`/v1/paper/groups`, `/v1/paper/players/<uuid>/groups`). The bridge uses the LuckPerms API (storage, not commands), so offline players work and every change is read back; RCON could not carry LuckPerms' asynchronous replies.
- Keys may carry `allowed_ips` (checked in `authorize`, against Cf-Connecting-Ip on the tunnel listener). `X-MCM-On-Behalf-Of` is audited as `on_behalf_of`; limited API requests also record their Fleet `job`.
