# Rank structure (LuckPerms) for sdc-survival

Groups for `sdc-mcp-01-sdc-survival`. Apply the commands below in order, through the Panel's RCON console (Minecraft → คอนโซล RCON) or `POST /v1/nodes/{node}/rcon`, one command per request. They are **idempotent**: running them again leaves the same result. LuckPerms answers asynchronously, so RCON shows no reply; check the result afterwards with `GET /v1/nodes/{node}/ranks` (needs the Paper bridge) or `lp export`.

| Group | Weight | Parent | Prefix | Who | Permissions |
|---|---|---|---|---|---|
| default | 0 | | | Not linked, not whitelisted | Server defaults |
| member | 10 | | `[Member]` | Linked on the website and bought the whitelist | Inherited by every rank above |
| vip | 20 | member | `[VIP]` | Paid | none yet (perks TBD) |
| svip | 30 | vip | `[SVIP]` | Paid more | none yet (perks TBD) |
| editor | 40 | | `[Editor]` | Builder, added on top of another rank | none yet (WorldEdit later, disabled for now) |
| mod | 100 | member | `[Mod]` | Moderator | Vanilla moderation commands (below) |
| admin | 200 | mod | `[Admin]` | Server admin | `*` (everything) |

Tracks: `donor` = member → vip → svip, `staff` = mod → admin. `editor` is on no track and is added next to the player's other rank.

## Commands

```
lp creategroup member
lp creategroup vip
lp creategroup svip
lp creategroup editor
lp creategroup mod
lp creategroup admin
lp group default setweight 0
lp group member setweight 10
lp group vip setweight 20
lp group svip setweight 30
lp group editor setweight 40
lp group mod setweight 100
lp group admin setweight 200
lp group member setdisplayname Member
lp group vip setdisplayname VIP
lp group svip setdisplayname SVIP
lp group editor setdisplayname Editor
lp group mod setdisplayname Mod
lp group admin setdisplayname Admin
lp group vip parent add member
lp group svip parent add vip
lp group mod parent add member
lp group admin parent add mod
lp group member meta setprefix 10 "&7[Member] "
lp group vip meta setprefix 20 "&6[VIP] "
lp group svip meta setprefix 30 "&e[SVIP] "
lp group editor meta setprefix 40 "&b[Editor] "
lp group mod meta setprefix 100 "&2[Mod] "
lp group admin meta setprefix 200 "&c[Admin] "
lp group mod permission set minecraft.command.kick true
lp group mod permission set minecraft.command.ban true
lp group mod permission set minecraft.command.pardon true
lp group mod permission set minecraft.command.banlist true
lp group mod permission set minecraft.command.teleport true
lp group mod permission set minecraft.command.list true
lp group admin permission set * true
lp createtrack donor
lp createtrack staff
lp track donor append member
lp track donor append vip
lp track donor append svip
lp track staff append mod
lp track staff append admin
```

Why each part is idempotent: `creategroup`/`createtrack` refuse an existing name, `setweight`/`setdisplayname`/`permission set` overwrite, `meta setprefix` replaces the prefix at that priority, `parent add` and `track append` refuse a duplicate. LuckPerms prints a notice for each refusal; nothing changes.

## Notes

- **mod** gets only vanilla commands, because the server has no moderation plugin (only LuckPerms and Simple Voice Chat): kick, ban/pardon by name, ban list, teleport (`/tp`), player list. **Mute, temporary bans and vanish need a plugin** such as EssentialsX; once one is installed, add its nodes to mod, e.g. `essentials.mute`, `essentials.tempban`, `essentials.vanish`. IP bans (`minecraft.command.ban-ip`) stay with admin.
- **vip perks:** `/hat` (plugin MineCManagerHat, see [paper-hat.md](paper-hat.md)): `lp group vip permission set minecmanager.hat true`; svip inherits it.
- **admin** gets `*`: every permission of every plugin, including LuckPerms' own commands. It is the managed equivalent of op: it can be revoked through LuckPerms, shows in the audit, and doesn't depend on `ops.json`. Don't also op admins.
- **Prefixes** are stored in LuckPerms but only show in chat and the tab list with a formatter plugin (e.g. LPC or EssentialsX Chat). Paper does not render LuckPerms prefixes by itself.
- **Website key** `web-ranks` may set only `member`, `vip` and `svip` (`rank_groups`). With such a limit, `set` replaces only those groups, so a moderator who buys VIP keeps `mod` and `editor`. `mod`, `editor` and `admin` are set by hand in the Panel.
- **Membership approval** on the website = `POST /v1/nodes/{node}/whitelist {"players": [name]}` then `POST /v1/nodes/{node}/ranks {"player": name, "group": "member", "action": "set"}`. Upgrades use `set` with `vip`/`svip` (they inherit member). To end a membership: `DELETE /v1/nodes/{node}/whitelist/{player}`, then `remove` each of member, vip and svip the player has (a player with no group left falls back to `default`).
