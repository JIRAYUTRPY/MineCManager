const assert = require('node:assert/strict');
const { chromium } = require('playwright');
const { authenticate, logout, owner } = require('./browser-account.cjs');

(async () => {
  const base = 'http://127.0.0.1:9080';
  const browser = await chromium.launch({ headless: true, executablePath: process.env.MCM_CHROMIUM });
  try {
    const page = await browser.newPage({ viewport: { width: 1280, height: 900 } });
    const errors = [];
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
    await authenticate(page, base, owner, process.env.MCM_UI_KEY);
    const go = async (path) => {
      await page.goto(base + path);
      if (path.startsWith('/nodes'))
        await page.waitForFunction(() => document.querySelector('#node')?.value === 'local');
    };
    const output = (text) =>
      page.waitForFunction(
        (expected) => document.querySelector('#output').textContent.includes(expected),
        text
      );

    await go('/nodes');
    await page.locator('[data-action="status"]').click();
    await output('inactive');
    // An HTML error page from Cloudflare (or a dropped connection) shows one line, not the page.
    const statusURL = '**/v1/nodes/local/status';
    await page.route(statusURL, (route) => route.fulfill({ status: 502, contentType: 'text/html', body: '<!DOCTYPE html><html><head><title>example.com | 502: Bad gateway</title></head><body>Cloudflare Ray ID</body></html>' }));
    await page.locator('[data-action="status"]').click();
    await page.waitForFunction(() => document.querySelector('#modal[open][data-kind="error"] p')?.textContent.startsWith('Panel ไม่ตอบ (จาก Cloudflare) · 502'));
    if ((await page.locator('#modal p').textContent()).includes('<')) throw Error('HTML shown in the error');
    await page.locator('#modal [value="ok"]').click();
    await page.unroute(statusURL);
    await page.route(statusURL, (route) => route.abort('connectionrefused'));
    await page.locator('[data-action="status"]').click();
    await page.waitForFunction(() => document.querySelector('#modal[open][data-kind="error"] p')?.textContent.startsWith('เชื่อมต่อ Panel ไม่ได้'));
    await page.locator('#modal [value="ok"]').click();
    await page.unroute(statusURL);
    await go('/nodes/config');
    // server.properties opens as a form by itself; each field rewrites only its own line.
    await page.waitForFunction(() => document.querySelector('#propsForm:not([hidden]) input[data-line]')?.value === 'after');
    if (await page.locator('#configContent').isVisible()) throw Error('server.properties shown as text, not a form');
    if (process.env.MCM_SHOTS) await page.screenshot({ path: process.env.MCM_SHOTS + '/config-form.png', fullPage: true });
    if (!(await page.locator('#propsForm label.managed input').first().isDisabled())) throw Error('RCON fields editable');
    await page.locator('#propsForm input[data-line]').first().fill('browser-test: ok');
    await page.locator('#saveConfig').click();
    await output('restart_required');
    await page.locator('#configMode').click();
    await page.waitForFunction(() => document.querySelector('#configContent').value.startsWith('motd=browser-test\\: ok\n#Minecraft'));
    const text = await page.locator('#configContent').inputValue();
    if (text.includes('smoke-secret') || !text.includes('rcon.password=********')) throw Error('RCON password not masked');
    await page.locator('#configContent').fill(text.replace(/^motd=.*$/m, 'motd=browser-test'));
    await page.locator('#configMode').click();
    await page.waitForFunction(() => document.querySelector('#propsForm input[data-line]')?.value === 'browser-test');
    await page.locator('#saveConfig').click();
    await output('restart_required');
    await go('/nodes/plugins');
    await page.locator('#plugins').click();
    await output('Smoke.jar');
    await go('/nodes/players');
    await page.locator('#players').click();
    await output('SmokePlayer');
    const uuid = '00000000-0000-0000-0000-000000000001';
    await page.locator('#playerUUID').fill(uuid);
    await page.locator('#inventory').click();
    await output('sha256');
    await page.locator('#material').fill('EMERALD');
    await page.locator('#writeItem').click();
    await output('EMERALD');

    await go('/admin/roles');
    await page.locator('#roleName').fill('support');
    await page.locator('#grants [value="nodes:read"]').check();
    await page.locator('#grants [value="players:read"]').check();
    await page.locator('#grants [value="inventory:read"]').check();
    await page.locator('#saveRole').click();
    await page.waitForFunction(() => document.querySelector('#selectedRole').value === 'support');
    await go('/admin/users');
    const support = { username: 'staff', password: 'browser-test-staff-passphrase' };
    await page.locator('#newUser').fill(support.username);
    await page.locator('#newRole').selectOption('support');
    await page.locator('#initialPassword').fill(support.password);
    await page.locator('#createUser button').click();
    await page.waitForFunction(() => document.querySelector('#userList').textContent.includes('staff'));
    await page.screenshot({ path: '/tmp/mcm-desktop.png', fullPage: true });
    await page.setViewportSize({ width: 390, height: 844 });
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false);
    await page.screenshot({ path: '/tmp/mcm-mobile.png', fullPage: true });
    await logout(page, base);

    await authenticate(page, base, support);
    assert.equal(await page.locator('nav a[href="/admin/users"]').count(), 0);
    assert.equal((await page.goto(base + '/admin/users')).status(), 403);
    await go('/nodes/players');
    assert.equal(await page.locator('#playerUUID').inputValue(), '');
    assert.equal(await page.locator('#writeItem').count(), 0);
    await page.locator('#players').click();
    await output('SmokePlayer');
    await logout(page, base);
    await page.goto(base + '/nodes');
    assert.equal(new URL(page.url()).pathname, '/login');
    await authenticate(page, base);
    await go('/nodes/players');
    assert.equal(await page.locator('#playerUUID').inputValue(), uuid);
    // Forgotten password: reset the owner with the admin key from the login page, then log in.
    await logout(page, base);
    await Promise.all([page.waitForURL(base + '/reset-password'), page.locator('a[href="/reset-password"]').click()]);
    await page.locator('#bootstrapKey').fill('wrong-key');
    await page.locator('#username').fill(owner.username);
    await page.locator('#password').fill('reset-owner-passphrase');
    await page.locator('#authForm button').click();
    await page.waitForFunction(() => document.querySelector('#modal[open][data-kind="error"] p')?.textContent.includes('Admin key'));
    await page.locator('#modal [value="ok"]').click();
    await page.locator('#bootstrapKey').fill(process.env.MCM_UI_KEY);
    await Promise.all([page.waitForURL(base + '/'), page.locator('#authForm button').click()]);
    assert.equal(await page.locator('.identity a').textContent(), owner.username);
    assert.deepEqual(errors, []);
    console.log(
      'PASS owner setup, node/config/plugin/inventory flows, custom role, staff login, direct page denial, isolated saved choices, logout, admin-key password reset and mobile layout'
    );
  } finally {
    await browser.close();
  }
})().catch((e) => {
  console.error(e);
  process.exitCode = 1;
});
