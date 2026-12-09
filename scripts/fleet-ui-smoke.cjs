const { authenticate, logout, owner } = require('./browser-account.cjs');
const { chromium } = require('playwright');
(async () => {
  const browser = await chromium.launch({
    headless: true,
    ...(process.env.MCM_CHROMIUM ? { executablePath: process.env.MCM_CHROMIUM } : {})
  });
  const errors = [];
  try {
    const page = await browser.newPage({ viewport: { width: 1280, height: 900 } });
    page.on('pageerror', (e) => errors.push(e.message));
    // Accept confirmation modals (app.js #modal); an error modal stays open and blocks the next click.
    await page.addInitScript(() =>
      new MutationObserver(() => document.querySelector('#modal[open][data-kind="confirm"] [value="ok"]')?.click()).observe(document, {
        subtree: true,
        childList: true,
        attributes: true,
        attributeFilter: ['open']
      })
    );
    let patchPhase = 'installed',
      patchChecked = false,
      approvals = 0;
    await page.route('**/v1/fleet/update-targets', (route) => route.fulfill({ json: ['survival'] }));
    await page.route('**/v1/fleet/updates*', async (route) => {
      const request = route.request();
      const node = new URL(request.url()).searchParams.get('node');
      const input = request.postDataJSON();
      if (!node && !input) return route.fulfill({ json: { update_method: 'compose', available: false } });
      if (input) {
        if (node !== 'survival') throw Error('Update was sent to the wrong target');
        if (input.action === 'check') patchChecked = true;
        else if (input.action === 'apply' && input.version === 'v1.1.0') {
          ++approvals;
          patchPhase = 'queued';
        } else throw Error('Unexpected update approval');
      }
      const done = patchPhase === 'queued' && !input;
      if (done) patchPhase = 'succeeded';
      await route.fulfill({
        status: input?.action === 'apply' ? 202 : 200,
        json: {
          installed: done ? 'v1.1.0' : 'v1.0.0',
          latest: patchChecked ? 'v1.1.0' : 'v1.0.0',
          available: patchChecked && patchPhase === 'installed',
          phase: patchPhase
        }
      });
    });
    const base = process.env.MCM_FLEET_URL;
    await authenticate(page, base, owner, process.env.MCM_UI_KEY);
    await page.goto(base + '/fleet/updates');
    await page.locator('#composeUpdate').waitFor({ state: 'visible' });
    if (await page.locator('#applyRelease').isVisible()) throw Error('Compose showed the host update button');
    if (!(await page.locator('#composeUpdate').innerText()).includes('docker compose up -d --build panel'))
      throw Error('Compose rebuild instructions missing');
    await page.locator('#updateTarget').selectOption('survival');
    await page.waitForFunction(() => document.querySelector('#releaseInfo').textContent.includes('v1.0.0'));
    if (await page.locator('#applyRelease').isEnabled()) throw Error('Up-to-date install allowed update');
    await page.locator('#checkRelease').click();
    await page.locator('#applyRelease').click();
    await page.waitForFunction(() =>
      document.querySelector('#releaseInfo').textContent.includes('อัปเดตสำเร็จ')
    );
    if (approvals !== 1 || (await page.locator('#applyRelease').isEnabled()))
      throw Error('Duplicate or stale release approval');
    await page.goto(base + '/fleet');
    await page.locator('#hosts > details > summary').click();
    await page.locator('#hostID').fill('game');
    await page.locator('#privateIP').fill('192.0.2.1');
    await page.locator('#publicIP').fill('198.51.100.20');
    await page.locator('#fingerprint').fill('SHA256:' + 'A'.repeat(43));
    await page.locator('#trust').check();
    await page.locator('#password').fill('secret-password');
    await page.locator('#hostMenu summary').click();
    await page.locator('#addHost').click();
    await page.waitForFunction(() => document.querySelector('#jobConsole pre')?.textContent.includes('สำเร็จ: game'));
    if ((await page.locator('#jobConsole pre').innerText()).includes('secret-password')) throw Error('Console leaked password');
    if (await page.locator('#password').inputValue()) throw Error('SSH password not cleared');
    // Without an agent every VM action is locked, and the page says why.
    await page.waitForFunction(() => document.querySelector('#agentState')?.textContent === 'ยังไม่ติดตั้ง');
    await page.goto(base + '/fleet/minecraft');
    await page.locator('#host').selectOption('game');
    await page.waitForFunction(() => !document.querySelector('#agentBanner')?.hidden && document.querySelector('#deploy').disabled);
    // Install the VM agent (over SSH, once); it dials back and everything goes live.
    await page.goto(base + '/fleet');
    await page.locator('#installAgent').click();
    await page.waitForFunction(() => document.querySelector('#agentState')?.textContent === 'ออนไลน์');
    await page.waitForFunction(() => document.querySelector('#metricsView').textContent.includes('4 cores'));
    // Dashboard: live card from the agent.
    await page.goto(base + '/');
    await page.waitForFunction(() => document.querySelector('.vm-card[data-state="online"]')?.textContent.includes('4 cores'));
    if ((await page.locator('#vmSummary').innerText()) !== 'agent ออนไลน์ 1 / 1') throw Error('Dashboard summary wrong');
    if (await page.locator('main a.feature').count()) throw Error('Dashboard still lists menu links');
    await page.goto(base + '/fleet/minecraft');
    await page.locator('#host').selectOption('game');
    await page.waitForFunction(() => document.querySelector('#version option')?.textContent === '26.1.2 (ล่าสุด)');
    await page.locator('#version').selectOption('1.21.11');
    await page.locator('#eula').check();
    if (!(await page.locator('#serversEmpty').isVisible())) throw Error('Empty server list not explained');
    await page.locator('#deploy').click();
    await page.waitForFunction(() => document.querySelector('#jobConsole pre')?.textContent.includes('จบงาน: succeeded'));
    // The installed server appears in the list with its row actions.
    await page.waitForFunction(() => document.querySelector('#serverRows')?.textContent.includes('paper 1.21.11'));
    if (!(await page.locator('#deploy').isEnabled())) throw Error('Actions stayed locked with a live agent');
    // The sidebar shows the running release and commit; an agent of another version is flagged.
    if ((await page.locator('aside .build').textContent()).trim() !== 'MineCManager v0.5.1 · 702a194') throw Error('Panel version: ' + (await page.locator('aside .build').textContent()));
    await page.goto(base + '/fleet');
    await page.waitForFunction(() => document.querySelector('#agentInfo')?.textContent.includes('ไม่ตรงกับ Panel v0.5.1'));
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/version.png' });
    await page.goto(base + '/fleet/minecraft');
    await page.waitForFunction(() => document.querySelector('#serverRows')?.textContent.includes('paper 1.21.11') && !document.querySelector('#deploy')?.disabled);
    // Live log opens the log modal and streams the server journal through the agent; closing stops it.
    await page.locator('#serverRows button', { hasText: 'Live log' }).click();
    await page.waitForFunction(() => document.querySelector('#logModal[open] pre')?.textContent.includes('Done (1.0s)'));
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/log-modal.png' });
    await page.locator('#logModal [data-close]').click();
    if (await page.locator('#logModal').evaluate((d) => d.open)) throw Error('Log modal stayed open');
    // The row menu: start is disabled on a running server; Esc and outside clicks close it.
    const rowMenu = page.locator('#serverRows details.menu');
    await rowMenu.locator('summary').click();
    if (await rowMenu.locator('button', { hasText: 'เริ่ม' }).isEnabled()) throw Error('Start enabled on a running server');
    // The list stays the size of its items (a fixed list once took 100% of the viewport).
    await rowMenu.locator('[role=menu][style*="fixed"]').waitFor();
    const listBox = await rowMenu.locator('[role=menu]').boundingBox();
    if (listBox.width > 320 || listBox.height > 420) throw Error('Row menu too large: ' + JSON.stringify(listBox));
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/row-menu.png' });
    await page.keyboard.press('Escape');
    if (await rowMenu.evaluate((d) => d.open)) throw Error('Row menu stayed open after Esc');
    // Migrate (from the row menu): only the current release and newer; the typed server ID confirms it.
    await rowMenu.locator('summary').click();
    await rowMenu.locator('button', { hasText: 'เปลี่ยนเวอร์ชัน' }).click();
    await page.waitForFunction(() => document.querySelector('#migrateDialog[open] #migrateFrom')?.textContent.includes('survival ใช้ paper 1.21.11'));
    await page.waitForFunction(() => [...document.querySelectorAll('#migrateVersion option')].map((o) => o.value).join() === '26.1.2,1.21.11');
    await page.selectOption('#migrateVersion', '26.1.2');
    await page.locator('#migrate').click();
    await page.locator('#modal[open] input').fill('survival');
    await page.locator('#modal[open] [value="ok"]').click();
    await page.waitForFunction(() => document.querySelector('#serverRows td:nth-child(2)')?.textContent === 'paper 26.1.2');
    await rowMenu.locator('summary').click();
    await rowMenu.locator('button', { hasText: 'ย้อนกลับเป็น paper 1.21.11' }).click();
    await page.locator('#modal[open] input').fill('survival');
    await page.locator('#modal[open] [value="ok"]').click();
    await page.waitForFunction(() => document.querySelector('#serverRows td:nth-child(2)')?.textContent === 'paper 1.21.11');
    await rowMenu.locator('summary').click();
    if (await rowMenu.locator('button', { hasText: 'ย้อนกลับ' }).count()) throw Error('Rollback offered after rolling back');
    await page.keyboard.press('Escape');
    // Server settings: a form over eula.txt and server.properties, not a text file.
    await rowMenu.locator('summary').click();
    await rowMenu.locator('button', { hasText: 'ตั้งค่า server' }).click();
    await page.waitForFunction(() => document.querySelector('#settingsDialog[open] #set-motd')?.value === 'A Minecraft Server');
    if (await page.locator('#set-eula').isChecked()) throw Error('EULA shown as accepted');
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/settings.png' });
    await page.locator('#set-eula').check();
    await page.locator('#set-max-players').fill('30');
    await page.locator('#set-pvp').uncheck();
    await page.locator('#saveSettings').click();
    await page.waitForFunction(() => document.querySelector('#message')?.textContent.includes('max-players'));
    await rowMenu.locator('summary').click();
    await rowMenu.locator('button', { hasText: 'ตั้งค่า server' }).click();
    await page.waitForFunction(() => document.querySelector('#settingsDialog[open] #set-max-players')?.value === '30');
    if (!(await page.locator('#set-eula').isChecked()) || (await page.locator('#set-pvp').isChecked())) throw Error('Settings not saved');
    await page.locator('#settingsDialog button[value=cancel]').click();
    // Whitelist: real accounts only (checked with Mojang), from the row menu.
    await rowMenu.locator('summary').click();
    await rowMenu.locator('button', { hasText: 'Whitelist' }).click();
    await page.waitForURL(/\/nodes\/whitelist\?node=game-survival/);
    await page.waitForFunction(() => document.querySelector('#whitelistState')?.textContent.includes('whitelist เปิดอยู่'));
    await page.locator('#whitelistPlayers').fill('Notch, 853c80ef3c3749fdaa49938b674adae6');
    await page.locator('#whitelistAdd').click();
    await page.waitForFunction(() => document.querySelector('#whitelistRows')?.textContent.includes('069a79f4-44e9-4726-a5be-fca90e38aaf5'));
    if (!(await page.locator('#whitelistRows').textContent()).includes('jeb_')) throw Error('UUID not resolved to its name');
    await page.locator('#whitelistPlayers').fill('NotARealPlayer1');
    await page.locator('#whitelistAdd').click();
    await page.waitForFunction(() => document.querySelector('#modal[open][data-kind="error"] p')?.textContent.includes('no Minecraft Java account'));
    await page.locator('#modal [value="ok"]').click();
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/whitelist.png', fullPage: true });
    // (the harness confirms every confirm dialog itself)
    await page.locator('#whitelistRows tr', { hasText: 'Notch' }).locator('button', { hasText: 'ลบ' }).click();
    await page.waitForFunction(() => !document.querySelector('#whitelistRows').textContent.includes('Notch'));
    // The open API: the bootstrap key has no whitelist scope; a session with it adds by name.
    const denied = await page.request.post(base + '/v1/nodes/game-survival/whitelist', { data: { players: ['Notch'] }, headers: { Authorization: 'Bearer ' + process.env.MCM_UI_KEY } });
    if (denied.status() !== 403) throw Error('Whitelist API without scope returned ' + denied.status());
    const added = await page.request.post(base + '/v1/nodes/game-survival/whitelist', { data: { players: ['Notch'] }, headers: { 'X-MCM-Request': '1' } });
    const addedBody = await added.json();
    if (added.status() !== 200 || addedBody.applied !== 'live' || !addedBody.players.some((p) => p.name === 'Notch')) throw Error('Whitelist API: ' + JSON.stringify(addedBody));
    // RCON console, opened from the server's row menu.
    await page.goto(base + '/fleet/minecraft');
    await rowMenu.locator('summary').click();
    await rowMenu.locator('button', { hasText: 'คอนโซล RCON' }).click();
    await page.waitForURL(/\/nodes\/console\?node=game-survival/);
    await page.waitForFunction(() => document.querySelector('#node')?.value === 'game-survival');
    await page.locator('#rconQuick button', { hasText: 'list' }).first().click();
    await page.waitForFunction(() => document.querySelector('#rconLog')?.textContent.includes('There are 0 of a max of 20 players online'));
    await page.locator('#rconInput').fill('/say hello');
    await page.locator('#rconInput').press('Enter');
    await page.waitForFunction(() => document.querySelector('#rconLog')?.textContent.includes('> /say hello'));
    await page.locator('#rconInput').press('ArrowUp');
    if ((await page.locator('#rconInput').inputValue()) !== '/say hello') throw Error('Console history');
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/console.png', fullPage: true });
    // API keys: a bot key limited to one node, whitelist writes and two RCON commands.
    await page.goto(base + '/admin/keys');
    await page.waitForFunction(() => document.querySelector('#keyRows')?.textContent.includes('bootstrap'));
    await page.locator('#keyID').fill('discord-bot');
    await page.locator('#keyScopes input[value="whitelist:write"]').check();
    await page.locator('#keyScopes input[value="rcon:execute"]').check();
    await page.locator('#keyAllNodes').uncheck();
    await page.locator('#keyNodes input[value="game-survival"]').check();
    await page.locator('#rconCommands').fill('list, say');
    await page.locator('#keyScopes input[value="ranks:write"]').check();
    await page.locator('#rankGroups').fill('default, vip');
    await page.locator('#keyIPs').fill('127.0.0.1, ::1');
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/keys.png', fullPage: true });
    await page.locator('#createKey').click();
    await page.waitForFunction(() => document.querySelector('#newKeyToken')?.textContent.length >= 32);
    await page.waitForFunction(() => document.querySelector('#keyRows')?.textContent.includes('list, say'));
    const bot = { Authorization: 'Bearer ' + (await page.locator('#newKeyToken').textContent()) };
    const listed = await page.request.post(base + '/v1/nodes/game-survival/rcon', { data: { command: 'list' }, headers: bot });
    if (listed.status() !== 200 || !(await listed.json()).output.includes('players online')) throw Error('RCON API: ' + listed.status() + ' ' + (await listed.text()));
    const opped = await page.request.post(base + '/v1/nodes/game-survival/rcon', { data: { command: 'op someone' }, headers: bot });
    if (opped.status() !== 403) throw Error('RCON command outside the key limit returned ' + opped.status());
    const botAdd = await page.request.post(base + '/v1/nodes/game-survival/whitelist', { data: { players: ['jeb_'] }, headers: bot });
    if (botAdd.status() !== 200) throw Error('Bot whitelist add returned ' + botAdd.status());
    const botFleet = await page.request.get(base + '/v1/fleet/status', { headers: bot });
    if (botFleet.status() !== 403) throw Error('Bot key reached the Fleet API');
    // Ranks go through the bridge (LuckPerms API) and are read back; the key may grant only its groups.
    const ranked = await page.request.post(base + '/v1/nodes/game-survival/ranks', { data: { player: 'Notch', group: 'vip', action: 'set' }, headers: { ...bot, 'X-MCM-On-Behalf-Of': 'web:user/42' } });
    const rankedBody = await ranked.json();
    if (ranked.status() !== 200 || rankedBody.uuid !== '069a79f4-44e9-4726-a5be-fca90e38aaf5') throw Error('Rank API: ' + ranked.status() + ' ' + JSON.stringify(rankedBody));
    const admin = await page.request.post(base + '/v1/nodes/game-survival/ranks', { data: { player: 'Notch', group: 'admin', action: 'set' }, headers: bot });
    if (admin.status() !== 403) throw Error('Rank outside rank_groups returned ' + admin.status());
    const groups = await page.request.get(base + '/v1/nodes/game-survival/ranks/Notch', { headers: bot });
    const read = await groups.json();
    if (groups.status() !== 200 || read.groups.join() !== 'vip' || read.primary_group !== 'vip' || read.name !== 'Notch') throw Error('Rank info: ' + groups.status() + ' ' + JSON.stringify(read));
    const all = await page.request.get(base + '/v1/nodes/game-survival/ranks', { headers: bot });
    if (all.status() !== 200 || (await all.json()).groups.map((g) => g.name).join() !== 'mvp,vip,default') throw Error('Rank groups: ' + all.status());
    const unknown = await page.request.post(base + '/v1/nodes/game-survival/ranks', { data: { player: 'Notch', group: 'default', action: 'remove' }, headers: bot });
    if (unknown.status() !== 200 || (await unknown.json()).groups.join() !== 'vip') throw Error('Rank remove of an absent group: ' + unknown.status());
    // A key limited to some groups replaces only those on set: a staff group the admin added stays.
    const staff = await page.request.post(base + '/v1/nodes/game-survival/ranks', { data: { player: 'Notch', group: 'mvp', action: 'add' }, headers: { 'X-MCM-Request': '1' } });
    if (staff.status() !== 200 || (await staff.json()).groups.join() !== 'vip,mvp') throw Error('Admin rank add: ' + staff.status());
    const scoped = await page.request.post(base + '/v1/nodes/game-survival/ranks', { data: { player: 'Notch', group: 'default', action: 'set' }, headers: bot });
    if (scoped.status() !== 200 || (await scoped.json()).groups.join() !== 'mvp,default') throw Error('Scoped set stripped another group: ' + JSON.stringify(await scoped.json()));
    // A key bound to another address is refused from here.
    const elsewhere = await page.request.post(base + '/v1/keys', { data: { id: 'elsewhere', scopes: ['nodes:read'], allowed_ips: ['10.9.9.9'] }, headers: { 'X-MCM-Request': '1' } });
    const far = { Authorization: 'Bearer ' + (await elsewhere.json()).token };
    if ((await page.request.get(base + '/v1/nodes', { headers: far })).status() !== 403) throw Error('IP-bound key accepted from another address');
    // Edit the bot key in place (same secret): drop whitelist:write and add a label.
    await page.goto(base + '/admin/keys');
    await page.waitForFunction(() => document.querySelector('#keyRows')?.textContent.includes('discord-bot'));
    await page.locator('#keyRows tr', { hasText: 'discord-bot' }).locator('button', { hasText: 'แก้ไข' }).click();
    await page.waitForFunction(() => document.querySelector('#keyID').value === 'discord-bot' && document.querySelector('#keyID').readOnly);
    if (!(await page.locator('#keyScopes input[value="whitelist:write"]').isChecked())) throw Error('Edit form not pre-filled');
    await page.locator('#keyScopes input[value="whitelist:write"]').uncheck();
    await page.locator('#keyLabel').fill('Discord bot');
    await page.locator('#createKey').click();
    await page.waitForFunction(() => document.querySelector('#message')?.textContent.includes('แก้ไข key discord-bot แล้ว'));
    await page.waitForFunction(() => document.querySelector('#keyRows')?.textContent.includes('discord-bot · Discord bot'));
    const afterEdit = await page.request.post(base + '/v1/nodes/game-survival/whitelist', { data: { players: ['jeb_'] }, headers: bot });
    if (afterEdit.status() !== 403) throw Error('Removed scope still works after edit: ' + afterEdit.status());
    const stillRcon = await page.request.post(base + '/v1/nodes/game-survival/rcon', { data: { command: 'list' }, headers: bot });
    if (stillRcon.status() !== 200) throw Error('Same secret stopped working after edit: ' + stillRcon.status());
    // Server health: live tiles from the bridge, the VM's metrics and the players with their ping.
    await page.goto(base + '/nodes/health?node=game-survival');
    await page.waitForFunction(() => document.querySelector('#healthTiles')?.textContent.includes('19.5') && document.querySelector('#healthPlayers')?.textContent.includes('Notch'));
    const tiles = await page.locator('#healthTiles').textContent();
    if (!tiles.includes('12.5 ms') || !tiles.includes('450') || !tiles.includes('4 CPU') || !(await page.locator('#healthBanner').isHidden())) throw Error('Health tiles: ' + tiles);
    if ((await page.locator('.health-tile[data-state="ok"]').count()) < 2) throw Error('Health status colours');
    await page.locator('#healthRange [data-range="7d"]').click();
    await page.waitForFunction(() => document.querySelector('#healthRange [data-range="7d"]').getAttribute('aria-pressed') === 'true');
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/health.png', fullPage: true });
    // Every server on a VM with an agent is an agent node (plugins, config, …) through the agent.
    await page.goto(base + '/nodes/plugins?node=game-survival');
    await page.waitForFunction(() => document.querySelector('#node')?.value === 'game-survival');
    // The node's plugins list themselves; the catalog follows its platform and release.
    await page.waitForFunction(() => document.querySelector('#pluginRows')?.textContent.includes('Fake.jar'));
    await page.waitForFunction(() => document.querySelector('#catalogTarget')?.textContent.includes('paper 1.21.11'));
    await page.waitForFunction(() => document.querySelector('#catalogList option')?.textContent.startsWith('LuckPerms'));
    await page.locator('#catalogInstall').click();
    await page.waitForFunction(() => document.querySelector('#message')?.textContent.includes('LuckPerms.jar: ติดตั้งแล้ว'));
    // A plugin that lists only an older release of the line: hidden until the box is ticked, then
    // badged; its plugin.yml needs NightCore, which is offered as a search before installing.
    await page.locator('#catalogQuery').fill('excellent');
    await page.waitForFunction(() => document.querySelector('#catalogInfo')?.textContent.includes('ลองติ๊ก'));
    if (!(await page.locator('#catalogLineLabel').textContent()).includes('1.21.11')) throw Error('Line checkbox label');
    await page.locator('#catalogLine').check();
    await page.waitForFunction(() => document.querySelector('#catalogList option')?.textContent.includes('ExcellentEconomy') && document.querySelector('#catalogList option').textContent.includes('ระบุล่าสุด 1.21.10'));
    await page.locator('#catalogInstall').click();
    await page.waitForFunction(() => !document.querySelector('#catalogCheck').hidden && document.querySelector('#catalogCheck').textContent.includes('NightCore'));
    const check = await page.locator('#catalogCheck').textContent();
    if (!check.includes('ระบุล่าสุด 1.21.10') || !check.includes('PlaceholderAPI')) throw Error('Catalog check: ' + check);
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/catalog-check.png', fullPage: true });
    await page.locator('#catalogCheck button', { hasText: 'ค้นหา NightCore' }).click();
    await page.waitForFunction(() => document.querySelector('#catalogQuery').value === 'NightCore' && document.querySelector('#catalogList option')?.textContent.startsWith('NightCore'));
    await page.locator('#catalogQuery').fill('excellent');
    await page.waitForFunction(() => document.querySelector('#catalogList option')?.textContent.startsWith('ExcellentEconomy'));
    await page.locator('#catalogInstall').click();
    await page.locator('#catalogProceed').click();
    await page.waitForFunction(() => document.querySelector('#message')?.textContent.includes('ExcellentEconomy.jar: ติดตั้งแล้ว'));
    await page.goto(base + '/');
    await page.waitForFunction(() => document.querySelector('.vm-servers')?.textContent.includes('survival · paper 1.21.11'));
    // Server status page lists Fleet-installed servers with their controls.
    await page.goto(base + '/nodes');
    await page.waitForFunction(() => document.querySelector('#fleetServerRows')?.textContent.includes('gamesurvivalpaper 1.21.11'));
    if (await page.locator('#fleetServerRows button', { hasText: 'เริ่ม' }).isEnabled()) throw Error('Start enabled on a running server');
    // Fleet servers are not repeated in the Agent nodes section below the Fleet table.
    await page.waitForFunction(() => !document.querySelector('#agentNodesEmpty').hidden && document.querySelector('#agentNodeControls').hidden);
    await page.locator('#fleetServerRows details.menu summary').click();
    await page.locator('#fleetServerRows button', { hasText: 'สถานะ service' }).click();
    await page.waitForFunction(() => document.querySelector('#output')?.textContent.includes('ok'));
    await page.goto(base + '/fleet/jobs');
    await page.waitForFunction(() => document.querySelector('#jobRows').textContent.includes('deploy'));
    await page.waitForFunction(() => document.querySelector('#jobRows [data-status="succeeded"]'));
    // A past job's log opens in the log modal.
    await page.locator('#jobRows button', { hasText: 'ดู log' }).first().click();
    await page.waitForFunction(() => document.querySelector('#logModal[open] pre')?.textContent.includes('จบงาน'));
    await page.keyboard.press('Escape');
    await page.goto(base + '/fleet/files');
    await page.locator('#host').selectOption('game');
    await page.locator('#path').fill('/srv/minecmanager/survival/server.properties');
    await page.locator('#readFile').click();
    await page.waitForFunction(() => document.querySelector('#fileContent').value === 'motd=before\n');
    await page.locator('#fileContent').fill('motd=browser\n');
    await page.locator('#saveFile').click();
    await page.waitForFunction(() => document.querySelector('#output').textContent.includes('previous_copy'));
    await page.goto(base + '/fleet/backups');
    await page.locator('#host').selectOption('game');
    await page.locator('#backupNow').click();
    await page.waitForFunction(() => document.querySelector('#output').textContent.includes('backup'));
    await page.locator('#saveSchedule').click();
    await page.waitForFunction(() => document.querySelector('#output').textContent.includes('every_hours'));
    // Hosting: connect Cloudflare with a pasted token, bind a game domain, pick R2 storage.
    await page.goto(base + '/fleet/hosting');
    await page.waitForFunction(() => !document.querySelector('#cfConnect').hidden);
    await page.locator('#cfToken').fill('browser-cloudflare-token-123');
    await page.locator('#cfConnectBtn').click();
    await page.waitForFunction(() => document.querySelector('#cfInfo').textContent.includes('Browser Co') && document.querySelector('#cfInfo').textContent.includes('✓ Tunnel'));
    if (await page.locator('#cfToken').inputValue()) throw Error('Token left in the form');
    await page.waitForFunction(() => document.querySelector('#domainRows').textContent.includes('survival'));
    await page.locator('#domainRows button', { hasText: 'ผูกโดเมน' }).first().click();
    await page.locator('#bindSub').fill('play');
    await page.locator('#bindBtn').click();
    await page.waitForFunction(() => document.querySelector('#domainRows').textContent.includes('play.example.net') && document.querySelector('#domainRows').textContent.includes('198.51.100.20'));
    await page.waitForFunction(() => !document.querySelector('#stBucketPick').hidden && document.querySelector('#stBucketPick').options.length > 1);
    await page.locator('#stBucketPick').selectOption('mc-backups');
    await page.locator('#stSave').click();
    await page.waitForFunction(() => document.querySelector('#stInfo').textContent.includes('mc-backups · key จาก Cloudflare token'));
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/hosting.png', fullPage: true });
    // With an account connected the deploy form offers a domain.
    await page.goto(base + '/fleet/minecraft');
    await page.waitForFunction(() => !document.querySelector('#deployDomain').hidden && document.querySelector('#deployZone').textContent.includes('example.net'));
    await page.goto(base + '/fleet/jobs');
    await page.locator('#jobStatus').selectOption('succeeded');
    await page.waitForFunction(() => document.querySelector('#jobRows').textContent.includes('backup'));
    await page.locator('nav a[href="/fleet"]').click();
    await page.locator('nav a[href="/fleet/jobs"]').click();
    if ((await page.locator('#jobStatus').inputValue()) !== 'succeeded')
      throw Error('Job status filter lost');
    await page.screenshot({ path: '/tmp/mcm-fleet-desktop.png', fullPage: true });
    // Every main page fits each width without sideways scrolling. MCM_SHOTS=<dir> also saves
    // a screenshot per page and width for design review.
    const pages = [['dashboard', '/'], ['hosts', '/fleet'], ['minecraft', '/fleet/minecraft'], ['files', '/fleet/files'], ['hosting', '/fleet/hosting'], ['status', '/nodes'], ['whitelist', '/nodes/whitelist?node=game-survival'], ['console', '/nodes/console?node=game-survival'], ['health', '/nodes/health?node=game-survival'], ['keys', '/admin/keys'], ['jobs', '/fleet/jobs'], ['backups', '/fleet/backups'], ['account', '/account']];
    const widths = process.env.MCM_SHOTS ? [1920, 1280, 1024, 768, 390] : [1280, 768, 390];
    for (const width of widths) {
      await page.setViewportSize({ width, height: width < 600 ? 844 : 900 });
      for (const [name, path] of pages) {
        await page.goto(base + path);
        await page.waitForLoadState('load');
        await page.waitForTimeout(process.env.MCM_SHOTS ? 800 : 300); // live streams never go idle
        if (name === 'hosts') await page.locator('#hosts > details > summary').click();
        // Every dropdown on the page opens within the viewport and at a menu's size.
        for (const summary of await page.locator('details.menu:visible > summary').all()) {
          await summary.click();
          await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
          const box = await summary.locator('xpath=..').locator('[role=menu]').boundingBox();
          if (box && (box.width > 320 || box.height > 420 || box.x < 0 || box.x + box.width > width))
            throw Error(name + ' ' + width + 'px: dropdown ' + JSON.stringify(box));
          await page.keyboard.press('Escape');
        }
        const over = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth);
        if (over > 0) throw Error(name + ' overflows ' + width + 'px by ' + over + 'px');
        if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/' + name + '-' + width + '.png', fullPage: true });
      }
    }
    // Phone layout: navigation hides behind the menu button.
    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(base + '/fleet/minecraft');
    if (await page.locator('#sideNav').isVisible()) throw Error('Phone navigation not collapsed');
    await page.locator('#navToggle').click();
    if (!(await page.locator('#sideNav a[href="/fleet/jobs"]').isVisible())) throw Error('Phone navigation does not open');
    await page.screenshot({ path: '/tmp/mcm-fleet-mobile.png', fullPage: true });
    await logout(page, base);
    if (errors.length) throw Error(errors.join('\n'));
    console.log(
      'PASS fleet UI: host creation, metrics, deploy, file editing, backup, schedules, logout and mobile layout (remote runner mocked)'
    );
  } catch (e) {
    // Page errors usually explain a timeout better than the timeout itself.
    if (errors.length) console.error('page errors:\n' + errors.join('\n'));
    throw e;
  } finally {
    await browser.close();
  }
})().catch((e) => {
  console.error(e);
  process.exit(1);
});
