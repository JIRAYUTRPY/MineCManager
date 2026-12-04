# Plugin and configuration operations

All agent routes use an agent bearer token. The panel exposes the same suffix under `/v1/nodes/{nodeId}` with separate scopes. Stop the Minecraft unit before install/edit/delete/rollback; the agent checks for exact `inactive` state and serializes these operations against service starts. Restart explicitly after checking the change. There is no hot reload or automatic restart.

## Plugins

- `GET /plugins`: regular `.jar` files with size and SHA-256.
- `GET /plugins/{filename}`: `{plugin, versions}`. A deleted plugin with saved history returns `plugin: null`.
- `PUT /plugins/{filename}`: `Content-Type: application/java-archive`, maximum 16 MiB. New files publish without overwriting another file. Existing files require `If-Match: "<current SHA-256>"`.
- `POST /plugins/{filename}` with `{ "version":"<saved SHA-256>" }`: rollback. Supply current `If-Match`; for a deleted target use `If-None-Match: *`.
- `DELETE /plugins/{filename}`: require matching `If-Match`, save current bytes, then remove the active JAR.

JAR checks include valid ZIP entries/CRC, no traversal/symlinks/duplicate entries, bounded expanded size (256 MiB), entry count (10,000), and a root `plugin.yml` or `paper-plugin.yml` containing name, version and main. This checks structure, not compatibility, bytecode correctness, signatures or safety. Only install trusted plugins.

Versions are SHA-256 blobs under `MCM_STATE_ROOT/versions/<hash-of-relative-path>/<content-hash>`. Restore verifies the blob checksum. Retention is manual: do not delete blobs required by an intended rollback. Config and plugin histories are independent of full server backups.

## Configuration

`GET /config?path=plugins/Example/config.yml` returns UTF-8 content, SHA-256 and version hashes. `PUT` uses the raw text body, a matching quoted `If-Match`, and a 1 MiB limit. `POST` uses `{ "version":"..." }` to roll back. Reads return an ETag; successful writes return the new hash. A stale/missing precondition returns 412 without writing.

Only existing `server.properties`, `bukkit.yml`, `spigot.yml`, or `.yml/.yaml/.json/.properties` files beneath `plugins/` and `config/` are editable. Absolute paths, traversal and symlinks are rejected. JSON and single-document YAML syntax are validated; properties files are checked for UTF-8/NUL only. Plugin-specific config semantics are not validated. Binary JAR modifications require replacing the artifact, not editing Java bytecode through this API.

## Catalog (Modrinth)

On the plugins page, selecting a node lists its installed plugins and loads a catalog that fits the node's platform and Minecraft release:

- **Platform and release.** For Fleet nodes these come live from the VM agent. A self-installed agent is assumed to run Paper and gets no release filter.
- **What is listed.** Paper and Purpur list Bukkit-compatible plugins. Fabric lists server-side mods, which go into `mods/`. Vanilla has no catalog.
- **Endpoints.**
  - `GET /v1/nodes/{node}/catalog?q=` (`plugins:read`) searches Modrinth. Results are cached for 10 minutes and sorted by downloads, or by relevance when there is a query.
  - `POST /v1/nodes/{node}/catalog {"project": "<slug or id>"}` (`plugins:write`, audited) picks the newest version for that loader and release.
- **How the Panel installs.**
  - It downloads the primary file from `cdn.modrinth.com` only, up to 16 MiB, and verifies its sha512.
  - It installs the file through the node's agent API, like a custom upload, so the server must be stopped and the JAR is validated (`plugin.yml`/`paper-plugin.yml`, or `fabric.mod.json` for mods).
  - Required dependencies are installed too, up to two levels deep.
  - An existing file with the same name is reported as already present and is not overwritten.
- **The page itself.** It offers to stop the server, install and start it again. Custom JAR upload, rollback and delete stay below the catalog.
