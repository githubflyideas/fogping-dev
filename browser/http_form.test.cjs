// Browser test for the HTTP target form: the port defaults to the
// scheme's own (443 https / 80 http), follows scheme changes until the
// user types their own, and a pasted URL is split into its fields.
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

test('http form port defaults follow the scheme', {timeout: 180000}, async () => {
  const {child, url} = await startServer();
  const browser = await chromium.launch();
  const errors = [];
  let posted = null;
  try {
    const page = await browser.newPage({viewport: {width: 1280, height: 900}});
    await page.addInitScript(() => { localStorage.setItem('fp_lang', 'en'); });
    page.on('pageerror', e => errors.push(e.message));
    await page.route(/\/api\/targets$/, async r => {
      if (r.request().method() === 'POST') {
        posted = JSON.parse(r.request().postData());
        await r.fulfill({contentType: 'application/json', body: '{}'});
      } else await r.continue();
    });
    await page.goto(url + '/#/targets');
    await page.locator('#fType').waitFor();
    // The console finishes its start-up requests before it resets the form;
    // selecting a type earlier can be overwritten by that reset.
    await page.waitForLoadState('networkidle');
    await page.selectOption('#fType', 'http');
    assert.equal(await page.locator('#fPort').inputValue(), '443');
    assert.equal(await page.locator('#o_expect_status').inputValue(), '');
    await page.selectOption('#o_scheme', 'http');
    assert.equal(await page.locator('#fPort').inputValue(), '80');
    // A typed port is never overwritten by a scheme change.
    await page.locator('#fPort').fill('8080');
    await page.selectOption('#o_scheme', 'https');
    assert.equal(await page.locator('#fPort').inputValue(), '8080');
    // A pasted URL splits into scheme, host, port and path; its port wins.
    await page.locator('#fHost').fill('http://example.org:8443/health?x=1');
    await page.locator('#fHost').dispatchEvent('change');
    assert.equal(await page.locator('#fHost').inputValue(), 'example.org');
    assert.equal(await page.locator('#o_scheme').inputValue(), 'http');
    assert.equal(await page.locator('#fPort').inputValue(), '8443');
    assert.equal(await page.locator('#o_path').inputValue(), '/health?x=1');
    // Headers are a multiline field, the Basic password a password field;
    // both travel in options on submit.
    assert.equal(await page.locator('#o_headers').evaluate(e => e.tagName), 'TEXTAREA');
    assert.equal(await page.locator('#o_auth_password').getAttribute('type'), 'password');
    await page.locator('#o_headers').fill('X-Api-Key: s3cret\nX-Custom: yes');
    await page.locator('#o_auth_user').fill('alice');
    await page.locator('#o_auth_password').fill('wonder');
    await page.locator('#fSave').click();
    await page.waitForFunction(() => window.__posted !== undefined).catch(() => {});
    await page.waitForTimeout(500);
    assert.equal(posted.port, 8443);
    assert.equal(posted.host, 'example.org');
    assert.match(posted.options.headers, /X-Api-Key: s3cret/);
    assert.equal(posted.options.auth_user, 'alice');
    assert.equal(posted.options.auth_password, 'wonder');
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
    try { process.kill(-child.pid, 'SIGKILL'); } catch {}
  }
});
