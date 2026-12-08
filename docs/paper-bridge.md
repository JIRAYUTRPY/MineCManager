# Paper runtime bridge

The optional `paper-bridge/` module supports **Paper 1.21.x (Java 21) and Paper 26.x (Java 25)** (`api-version: '1.21'`). One jar serves both: it is Java 21 bytecode compiled against Paper API `1.21.1-R0.1-20250328.161643-128`, the oldest 1.21 build, so it uses no API newer than every supported server, and CI (`paper-api-26`) also compiles the same source against Paper API `26.3.build.273-stable` with Java 25 to catch API removals. It was verified loading on Paper 1.21.6 and on Paper 26.3 build 273 (Java 25): it enables, and players, resources, the offline-player 404 and the token check answer as on 1.21. It uses public Bukkit/Paper APIs and the standard main-thread scheduler; Folia is not supported. Fleet installs it with `agent-install` (see fleet-architecture.md).

Build with `mvn -B -ntp -f paper-bridge/pom.xml verify`, or obtain the `mcm-paper-bridge` artifact from the PR CI. Install the resulting JAR through the stopped-server plugin upload workflow. Set the same independently generated `MCM_PAPER_TOKEN` (at least 32 characters) in the Minecraft and Agent systemd environment files; do not reuse the agent or panel token. Restart both services to load environment changes, then start Minecraft. The plugin refuses to enable without its token and listens only on **127.0.0.1:9082**. Do not publish this port.

## Panel routes

| Route | Scope | Behavior |
|---|---|---|
| GET /v1/nodes/{id}/paper/players | players:read | Online UUID/name list |
| GET /v1/nodes/{id}/paper/players/{uuid}/inventory | inventory:read | Slots, item material/count/name, per-slot SHA-256 |
| PUT /v1/nodes/{id}/paper/players/{uuid}/inventory/{slot} | inventory:write | Compare current item hash, then replace the selected slot |
| GET /v1/nodes/{id}/paper/resources | resources:read | Bounded live aggregates of loaded ground item entities and online player inventories |

Inventory writes accept `{ "material":"DIAMOND", "amount":1, "display_name":"Event reward", "lore":["Special edition"] }` and `If-Match: "<current slot hash>"`. Slot is 0–40, amount must be an integer within the material's legal stack size, display name is at most 128 characters, and lore is at most 16 lines of 256 characters. `amount: 0` clears a slot (use `AIR` or an item material). Stale/missing hashes return 412. Reads include all current metadata in the comparison hash, even metadata not represented in the abbreviated UI. A replacement creates a **new** item and does not preserve unlisted enchantments/PDC/custom metadata from the old item.

All Bukkit reads/writes are dispatched on the main server thread. HTTP has a bounded worker pool; agent body size is 16 KiB and bridge scheduling waits at most three seconds. A timeout can still have an unknown outcome if a mutation already started, so reread the slot before retrying. The panel records the player UUID/slot operation under the calling key and request ID; no arbitrary Minecraft commands or operator elevation endpoint exists.

These are **administrative** inventory permissions, not a player self-service login system. Node-restricted keys still have access to all online players on that node when granted inventory scope. Do not issue these scopes to ordinary players expecting UUID ownership enforcement.

Resource responses explicitly identify their scope. They exclude offline inventories, unloaded chunks and container/block inventories, and set `truncated` after 10,000 ground entities or 1,000 players. Aggregation is on demand and can add tick cost; avoid frequent polling on large worlds. A durable complete-world index and historical MongoDB analytics remain separate work.

CI compiles the plugin and tests request validation. Go tests verify proxy routing/credentials and scope separation. Real Paper startup, online player movement/concurrent inventory changes and world performance require a disposable game server acceptance run before production.

API references used: [Paper project setup](https://docs.papermc.io/paper/dev/project-setup/), [scheduler](https://docs.papermc.io/paper/dev/scheduler/), [PlayerInventory](https://jd.papermc.io/paper/1.21.11/org/bukkit/inventory/PlayerInventory.html).

## Ranks (LuckPerms)

With LuckPerms installed (`softdepend`), the bridge also serves rank routes through the LuckPerms API. The LuckPerms classes are loaded by name only when LuckPerms is enabled, so the bridge runs without it (the routes then answer 409).

| Bridge route (agent `/v1/paper/…`) | Panel route | Effect |
|---|---|---|
| `GET groups` | `GET /v1/nodes/{id}/ranks` | Every group: name, display_name, weight |
| `GET players/{uuid}/groups` | `GET /v1/nodes/{id}/ranks/{player}` | Parent groups (global context, no expiry) and primary group; offline players work |
| `POST players/{uuid}/groups` `{group, action: set\|add\|remove, name?}` | `POST /v1/nodes/{id}/ranks` | Changes the groups, then reads them back; an unknown group is 422 |

Verified on Paper 26.3 build 273 with LuckPerms 5.5.71: list, read of a never-joined player, set/add/remove read back (confirmed by `lp user … parent info`), unknown group 422, invalid body 400.

## Health

`GET /v1/health` (agent `/v1/paper/health`): TPS 1/5/15 min, MSPT avg/p95/max (last 100 ticks), players with ping, JVM heap, per-world loaded chunks/entities/tile entities, uptime and version. One short main-thread snapshot; read-only. The Panel samples it every minute (see health-th.md). Verified on Paper 26.3 build 273.

## Offline inventory

`GET players/{uuid}/inventory` answers live while the player is online (`"source": "live"`, with `sha256` per main slot for edits) and otherwise the newest snapshot (`"source": "snapshot"`, `captured_at`, read-only, no `sha256`). Both include `ender_chest` (27 slots, always read-only) and per item `enchantments`, `stored_enchantments` (books), `damage`/`max_damage` and `lore` when set. No snapshot yet → 404 `{"code": "no_snapshot"}`; a PUT for an offline player → 404 `{"code": "offline"}`.

Snapshots are collected on the main thread and written off it, one JSON file per UUID in `plugins/MineCManagerBridge/snapshots/` (atomic replace), on quit, every 5 minutes for online players and on server stop. Files not refreshed for 180 days are deleted when the plugin starts. There is no backfill: a player gets a snapshot the next time they leave. Shulker box and bundle contents are not included.
