// Browser test for the Plugins settings tab: the five official plugins
// ship in the package and load by default; a missing runtime and the
// --no-probes state are shown as such; a loaded plugin shows in the type
// list with its badge and default port.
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

const OFFICIAL = [
  {type: 'dns', label: 'DNS', icon: 'globe', language: 'Python', default_port: 53, runtime: {interpreter: 'python3', min: '3.6', recommended: '3.15'}},
  {type: 'ldap', label: 'LDAP', icon: 'directory', language: 'Go', default_port: 389},
  {type: 'smtp', label: 'SMTP', icon: 'mail', language: 'Ruby', default_port: 25, runtime: {interpreter: 'ruby', min: '2.5', recommended: '4.0'}},
  {type: 'ssh', label: 'SSH', icon: 'terminal', language: 'Bash', default_port: 22, runtime: {interpreter: 'bash', min: '5.0', recommended: '5.3', note: 'GNU coreutils (timeout, sed, head)'}},
  {type: 'traceroute', label: 'TRACE', icon: 'route', language: 'Rust', default_port: 0},
];

test('plugins tab discovery and loaded plugin in type list', {timeout: 180000}, async () => {
  const {child, url} = await startServer();
  const browser = await chromium.launch();
  const errors = [];
  const ALL = ['dns', 'ldap', 'smtp', 'ssh', 'traceroute'];
  let plugins = {enabled: true, dir: '/opt/fogping/probes', loaded: ALL, installed: ALL, rejected: [], official: OFFICIAL};
  try {
    const page = await browser.newPage({viewport: {width: 1024, height: 768}});
    await page.addInitScript(() => { localStorage.setItem('fp_lang', 'en'); });
    page.on('pageerror', e => errors.push(e.message));
    await page.route(/\/api\/plugins$/, async r => {
      await r.fulfill({contentType: 'application/json', body: JSON.stringify(plugins)});
    });
    await page.goto(url + '/#/settings/plugins');
    await page.waitForFunction(() => document.querySelectorAll('#plugBody tr').length === 5);
    assert.match(await page.locator('#plugStatus').textContent(), /--no-probes/);
    assert.match(await page.locator('#plugStatus').textContent(), /Directory: \/opt\/fogping\/probes \(next to the binary first/);
    assert.match(await page.locator('#plugBody').textContent(), /DNS/);
    assert.doesNotMatch(await page.locator('#plugBody').textContent(), /Not installed|Missing runtime|Refused/);
    assert.match(await page.locator('#plugCard').textContent(), /nothing to install/);
    // Script plugins name their runtime versions: minimum and recommended.
    const body = await page.locator('#plugBody').textContent();
    assert.match(body, /python3 3\.6\+ · 3\.15 recommended/);
    assert.match(body, /ruby 2\.5\+ · 4\.0 recommended/);
    assert.match(body, /bash 5\.0\+ · 5\.3 recommended · GNU coreutils/);

    // All five loaded: no hint on the targets page.
    await page.goto(url + '/#/targets');
    await page.waitForFunction(() => document.getElementById('plugHint').hidden);

    // Missing runtime: marked with the interpreter named, and the
    // targets page points at the tab.
    plugins = {enabled: true, dir: 'probes', loaded: ['ldap', 'traceroute'], installed: ALL,
      rejected: [{name: 'smtp', reason: 'missing runtime: ruby is not installed on this machine', runtime: 'ruby'}],
      official: OFFICIAL};
    await page.reload(); // plugin state is read at page load
    await page.goto(url + '/#/settings/plugins');
    await page.waitForFunction(() => document.querySelector('#plugBody').textContent.includes('Missing runtime'));
    assert.match(await page.locator('#plugBody').textContent(), /Missing runtime \(ruby\)/);
    // Too-old runtime: found/minimum named, install hint shown.
    plugins = {enabled: true, dir: 'probes', loaded: ['ldap', 'traceroute'], installed: ALL,
      rejected: [{name: 'smtp', reason: 'runtime too old: ruby 2.0.0 is installed, this plugin needs 2.5 or newer (recommended 4.0)',
        runtime: 'ruby', runtime_found: '2.0.0', runtime_min: '2.5', runtime_recommended: '4.0'}],
      official: OFFICIAL};
    await page.reload();
    await page.goto(url + '/#/settings/plugins');
    await page.waitForFunction(() => document.querySelector('#plugBody').textContent.includes('Runtime too old'));
    assert.match(await page.locator('#plugBody').textContent(), /Runtime too old \(ruby 2\.0\.0 < 2\.5\)/);
    assert.match(await page.locator('#plugRejected').textContent(), /Install or upgrade ruby \(2\.5 or newer, 4\.0 recommended\)/);
    await page.goto(url + '/#/targets');
    await page.waitForFunction(() => !document.getElementById('plugHint').hidden);
    assert.match(await page.locator('#plugHint').textContent(), /DNS/);

    // Loaded plugin: badge in the type list, default port filled in.
    plugins = {enabled: true, dir: 'probes', loaded: ['dns'], installed: ['dns'],
      rejected: [{name: 'smtp', reason: 'no executable file named "probe"'}], official: OFFICIAL};
    await page.route(/\/api\/probe-types$/, async r => {
      const res = await r.fetch();
      const types = await res.json();
      types.push({type: 'dns', label: 'DNS', uses_port: true, plugin: true, icon: 'globe', default_port: 53,
        options: [{key: 'query', label: 'Name to look up', kind: 'string', required: true, placeholder: 'example.com',
          labels: {zh: '要查询的名称'}}]});
      await r.fulfill({contentType: 'application/json', body: JSON.stringify(types)});
    });
    await page.reload();
    await page.waitForFunction(() =>
      [...document.querySelectorAll('#fType option')].some(o => o.value === 'dns'));
    const dnsOpt = await page.evaluate(() =>
      [...document.querySelectorAll('#fType option')].find(o => o.value === 'dns').textContent);
    assert.match(dnsOpt, /plugin/);
    await page.selectOption('#fType', 'dns');
    assert.equal(await page.locator('#fPort').inputValue(), '53');
    assert.equal(await page.locator('#o_query').getAttribute('placeholder'), 'example.com');

    await page.goto(url + '/#/settings/plugins');
    await page.waitForFunction(() => document.querySelector('#plugBody').textContent.includes('Loaded'));
    assert.match(await page.locator('#plugRejected').textContent(), /smtp/);

    // --no-probes: installed but not enabled, and the status line says so.
    plugins = {enabled: false, dir: 'probes', loaded: [], installed: ALL, rejected: [], official: OFFICIAL};
    await page.reload();
    await page.waitForFunction(() => document.querySelector('#plugBody').textContent.includes('Installed, not enabled'));
    assert.match(await page.locator('#plugStatus').textContent(), /Plugins are off/);
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
    process.kill(-child.pid, 'SIGKILL');
  }
});
