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
    // The installed server appears in the list and the controls point at it.
    await page.waitForFunction(() => document.querySelector('#serverRows')?.textContent.includes('paper 1.21.11'));
    if ((await page.locator('#service').inputValue()) !== 'mcm-survival.service') throw Error('Installed server not selected');
    if (!(await page.locator('#deploy').isEnabled())) throw Error('Actions stayed locked with a live agent');
    // Live log streams the server journal through the agent.
    await page.locator('#serverRows button', { hasText: 'Live log' }).click();
    await page.waitForFunction(() => document.querySelector('#jobConsole pre')?.textContent.includes('Done (1.0s)'));
    // Migrate: only the current release and newer are offered; the typed server ID confirms it.
    await page.waitForFunction(() => document.querySelector('#migrateFrom')?.textContent.includes('survival ใช้ paper 1.21.11'));
    await page.waitForFunction(() => [...document.querySelectorAll('#migrateVersion option')].map((o) => o.value).join() === '26.1.2,1.21.11');
    await page.selectOption('#migrateVersion', '26.1.2');
    await page.locator('#migrate').click();
    await page.locator('#modal[open] input').fill('survival');
    await page.locator('#modal[open] [value="ok"]').click();
    await page.waitForFunction(() => document.querySelector('#serverRows')?.textContent.includes('paper 26.1.2'));
    await page.waitForFunction(() => document.querySelector('#migrateRollback:not([hidden])')?.textContent.includes('paper 1.21.11'));
    await page.locator('#migrateRollback').click();
    await page.locator('#modal[open] input').fill('survival');
    await page.locator('#modal[open] [value="ok"]').click();
    await page.waitForFunction(() => document.querySelector('#serverRows')?.textContent.includes('paper 1.21.11') && document.querySelector('#migrateRollback').hidden);
    // Every server on a VM with an agent is an agent node (plugins, config, …) through the agent.
    await page.goto(base + '/nodes/plugins?node=game-survival');
    await page.waitForFunction(() => document.querySelector('#node')?.value === 'game-survival');
    // The node's plugins list themselves; the catalog follows its platform and release.
    await page.waitForFunction(() => document.querySelector('#pluginRows')?.textContent.includes('Fake.jar'));
    await page.waitForFunction(() => document.querySelector('#catalogTarget')?.textContent.includes('paper 1.21.11'));
    await page.waitForFunction(() => document.querySelector('#catalogList option')?.textContent.startsWith('LuckPerms'));
    await page.locator('#catalogInstall').click();
    await page.waitForFunction(() => document.querySelector('#message')?.textContent.includes('LuckPerms.jar: ติดตั้งแล้ว'));
    await page.goto(base + '/');
    await page.waitForFunction(() => document.querySelector('.vm-servers')?.textContent.includes('survival · paper 1.21.11'));
    // Server status page lists Fleet-installed servers with their controls.
    await page.goto(base + '/nodes');
    await page.waitForFunction(() => document.querySelector('#fleetServerRows')?.textContent.includes('gamesurvivalpaper 1.21.11'));
    if (await page.locator('#fleetServerRows button', { hasText: 'เริ่ม' }).isEnabled()) throw Error('Start enabled on a running server');
    // Fleet servers are not repeated in the Agent nodes section below the Fleet table.
    await page.waitForFunction(() => !document.querySelector('#agentNodesEmpty').hidden && document.querySelector('#agentNodeControls').hidden);
    await page.locator('#fleetServerRows button', { hasText: 'Logs' }).click();
    await page.waitForFunction(() => document.querySelector('#output')?.textContent.includes('ok'));
    await page.goto(base + '/fleet/jobs');
    await page.waitForFunction(() => document.querySelector('#jobRows').textContent.includes('deploy'));
    await page.waitForFunction(() => document.querySelector('#jobRows [data-status="succeeded"]'));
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
    // Optional design review: MCM_SHOTS=<dir> saves the main pages at desktop width.
    if (process.env.MCM_SHOTS) {
      for (const [name, path] of [['dashboard', '/'], ['hosts', '/fleet'], ['minecraft', '/fleet/minecraft'], ['status', '/nodes'], ['jobs', '/fleet/jobs'], ['backups', '/fleet/backups'], ['account', '/account']]) {
        await page.goto(base + path);
        await page.waitForLoadState('load');
        await page.waitForTimeout(800); // live streams never go idle; let the first events render
        if (name === 'hosts') await page.locator('#hosts > details > summary').click();
        await page.screenshot({ path: process.env.MCM_SHOTS + '/' + name + '.png', fullPage: true });
      }
    }
    await page.setViewportSize({ width: 390, height: 844 });
    if (process.env.MCM_SHOTS) {
      await page.goto(base + '/fleet/minecraft');
      await page.waitForTimeout(800);
      await page.screenshot({ path: process.env.MCM_SHOTS + '/mobile-minecraft.png', fullPage: true });
    }
    if (await page.evaluate(() => document.documentElement.scrollWidth > innerWidth))
      throw Error('Mobile overflow');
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
