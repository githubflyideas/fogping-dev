// Browser test for chart colour schemes, the Aqua theme, the read-only
// role lock and the registration expiry warning, against the real server
// from TestBrowserServer with /api/registration mocked.
const {test} = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const {spawn} = require('node:child_process');
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

function startServer() {
  const child = spawn('go', ['test', '-count=1', '-run', '^TestBrowserServer$'], {
    cwd: path.join(__dirname, '..'),
    env: {...process.env, BROWSER_TEST_SERVE: 'cluster'},
    stdio: ['ignore', 'pipe', 'inherit'],
    detached: true,
  });
  return new Promise((resolve, reject) => {
    let out = '';
    const timer = setTimeout(() => reject(new Error('server did not start\n' + out)), 120000);
    child.stdout.on('data', b => {
      out += b;
      const f = out.match(/BROWSER_TEST_LEADER_URL=(\S+)/);
      if (f) { clearTimeout(timer); resolve({child, url: f[1]}); }
    });
    child.on('exit', code => reject(new Error('server exited ' + code + '\n' + out)));
  });
}

test('colour schemes, aqua theme, readonly lock, expiry warning', {timeout: 180000}, async () => {
  const {child, url} = await startServer();
  const browser = await chromium.launch();
  const errors = [];
  let reg = {available: true, registered: false, node_limit: 3};
  try {
    const page = await browser.newPage({viewport: {width: 1280, height: 900}});
    await page.addInitScript(() => { localStorage.setItem('fp_lang', 'en'); });
    page.on('pageerror', e => errors.push(e.message));
    await page.route(/\/api\/registration$/, async r => {
      if (r.request().method() === 'GET') {
        await r.fulfill({contentType: 'application/json', body: JSON.stringify(reg)});
      } else await r.continue();
    });
    await page.goto(url + '/#/settings/branding');
    await page.locator('#scopeSeg').waitFor();

    // Locked schemes carry the lock and preview without being stored.
    const phosphor = page.locator('#scopeSeg [data-scope-v="phosphor"]');
    assert.match(await phosphor.getAttribute('class'), /locked/);
    await phosphor.click();
    assert.equal(await page.evaluate(() => document.documentElement.dataset.scope), 'phosphor');
    assert.match(await page.locator('#scopeNote').textContent(), /route66traffic66@gmail\.com/);
    assert.notEqual(await page.evaluate(() => localStorage.getItem('fp_scope')), 'phosphor');
    // Leaving Settings ends the preview.
    await page.goto(url + '/#/');
    await page.waitForFunction(() => document.documentElement.dataset.scope === 'blue');

    // Free cyan scheme stores and survives reload; legend follows the vars.
    await page.goto(url + '/#/settings/branding');
    await page.locator('#scopeSeg [data-scope-v="cyan"]').click();
    assert.equal(await page.evaluate(() => localStorage.getItem('fp_scope')), 'cyan');
    await page.reload();
    await page.waitForFunction(() => document.documentElement.dataset.scope === 'cyan');
    const smoke = await page.evaluate(() => getComputedStyle(document.documentElement).getPropertyValue('--smoke').trim());
    assert.equal(smoke, '#22d3ee');

    // Aqua page theme is free.
    await page.locator('#themeSeg [data-theme-v="aqua"]').click();
    assert.equal(await page.evaluate(() => document.documentElement.dataset.theme), 'aqua');
    assert.equal(await page.evaluate(() => localStorage.getItem('fp_theme')), 'aqua');

    // Read-only role is locked in the account form while unregistered.
    await page.goto(url + '/#/settings/accounts');
    const roDisabled = await page.evaluate(() =>
      document.querySelector('#accRole option[value="readonly"]').disabled);
    assert.equal(roDisabled, true);
    assert.match(await page.locator('#accRoleLocked').textContent(), /route66traffic66@gmail\.com/);

    // Expiry warning inside 30 days.
    reg = {available: true, registered: true, node_limit: 10, licensee: 'test',
      id: '0123456789abcdef', nodes: 10,
      expires: Math.floor(Date.now() / 1000) + 10 * 86400};
    await page.goto(url + '/#/settings/registration');
    await page.reload();
    await page.locator('#regExpiry').waitFor({state: 'visible'});
    assert.match(await page.locator('#regExpiry').textContent(), /expires in 10 days/);

    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
    process.kill(-child.pid, 'SIGTERM');
  }
});
