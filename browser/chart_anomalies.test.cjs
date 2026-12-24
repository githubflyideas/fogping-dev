// Browser test for the chart scrub tooltip and the anomalies page, against
// the real leader from TestBrowserServer (BROWSER_TEST_SERVE=cluster) with
// /api/series mocked to a known shape: steady replies, one recent loss
// stretch inside the 6h window, and one old loss stretch days outside it
// that must never be listed for 6h.
// Run: cd browser && npm ci && npm test
const {test} = require('node:test');
const assert = require('node:assert/strict');
const path = require('node:path');
const {spawn} = require('node:child_process');
const {chromium} = require(process.env.PLAYWRIGHT_MODULE || 'playwright');

function startCluster() {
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
      const l = out.match(/BROWSER_TEST_LEADER_URL=(\S+)/), f = out.match(/BROWSER_TEST_URL=(\S+)/);
      if (l && f) { clearTimeout(timer); resolve({child, leader: l[1], follower: f[1]}); }
    });
    child.on('exit', code => reject(new Error('server exited ' + code + '\n' + out)));
  });
}

function seriesBody() {
  const now = Math.floor(Date.now() / 1000);
  const rounds = [];
  // Old loss stretch, 3 days ago: outside every window up to 24h.
  for (let t = now - 3 * 86400; t < now - 3 * 86400 + 600; t += 60) {
    rounds.push({t, s: 4, r: 2, ms: [30, 32], b: true});
  }
  // The last 6 hours, one round a minute; a loss stretch 30-20 min ago.
  for (let t = now - 21600; t <= now; t += 60) {
    const lossy = t >= now - 1800 && t < now - 1200;
    rounds.push(lossy
      ? {t, s: 4, r: 2, ms: [30, 32], b: true}
      : {t, s: 4, r: 4, ms: [30, 31, 32, 33]});
  }
  return {tier: 'raw', rounds};
}

test('chart tooltip follows the crosshair and anomalies stay in window', {timeout: 180000}, async () => {
  const {child, follower: leader} = await startCluster(); // follower summary carries the targets
  const browser = await chromium.launch();
  const errors = [];
  const seriesMinutes = [];
  const seriesURLs = [];
  try {
    const page = await browser.newPage({viewport: {width: 1280, height: 900}});
    await page.addInitScript(() => { localStorage.setItem('fp_lang', 'en'); localStorage.setItem('fp_range', '6h'); });
    page.on('console', m => { if (m.type() === 'error') errors.push(m.text()); });
    page.on('pageerror', e => errors.push(e.message));
    await page.route(/\/api\/series\?/, async r => {
      const u = new URL(r.request().url());
      seriesMinutes.push(Number(u.searchParams.get('minutes')));
      seriesURLs.push(u.search);
      await r.fulfill({contentType: 'application/json', body: JSON.stringify(seriesBody())});
    });
    await page.goto(leader + '/#/');
    const svg = page.locator('.fp svg').first();
    await svg.waitFor();
    await page.waitForFunction(() => {
      const s = document.querySelector('.fp svg');
      return s && s._scrub && s.querySelector('.xhair');
    });

    // Hover the middle of the chart: the tooltip appears next to the
    // crosshair, not stuck at the panel's left edge.
    const box = await svg.boundingBox();
    await page.mouse.move(box.x + box.width * 0.55, box.y + box.height * 0.45);
    const tip = page.locator('.fp-tip').first();
    await tip.waitFor();
    assert.match(await tip.textContent(), /p50/);
    const geom = await page.evaluate(() => {
      const s = document.querySelector('.fp svg');
      const t = document.querySelector('.fp-tip');
      const line = s.querySelector('.xhair .xl');
      const sr = s.getBoundingClientRect(), tr = t.getBoundingClientRect();
      const crossX = sr.left + Number(line.getAttribute('x1')) * (sr.width / s._scrub.W);
      return {crossX, tipLeft: tr.left, tipRight: tr.right, dotR: Number(s.querySelector('.xhair .xd').getAttribute('r'))};
    });
    assert.ok(geom.tipLeft > geom.crossX - 220 && geom.tipLeft < geom.crossX + 60,
      `tooltip at ${geom.tipLeft}, crosshair at ${geom.crossX}`);
    assert.ok(geom.dotR >= 4, 'crosshair dot is visible');

    // Oscilloscope chart (1.9.2): true-sample smoke scatter paths exist
    // (no fog polygons), the legend says samples on the raw tier, the
    // tooltip carries min/avg/max, mdev and the lost/sent count, and the
    // hover detail card grows the chart to 420px.
    const scope = await page.evaluate(() => {
      const s = document.querySelector('.fp svg');
      const paths = [...s.querySelectorAll('path')].filter(p => (p.getAttribute('style') || '').includes('--smoke'));
      return {
        scatter: paths.length,
        dots: paths.reduce((n, p) => n + (p.getAttribute('d').match(/M/g) || []).length, 0),
        polygons: s.querySelectorAll('polygon').length,
        legend: document.querySelector('#lgSmoke').textContent,
        bg: getComputedStyle(s).backgroundColor,
      };
    });
    // Consecutive loss rounds stay separate bars with a gap between
    // them, never one merged red wall (6h window, one round a minute).
    const bars = await page.evaluate(() => [...document.querySelector('.fp svg').querySelectorAll('.loss-bar')]
      .map(r => ({x: Number(r.getAttribute('x')), w: Number(r.getAttribute('width'))}))
      .sort((a, b) => a.x - b.x));
    assert.ok(bars.length >= 10, `loss bars: ${bars.length}`);
    for (let i = 1; i < bars.length; i++)
      assert.ok(bars[i].x - (bars[i - 1].x + bars[i - 1].w) >= 0.85,
        `gap between loss bars ${i - 1} and ${i}: ${JSON.stringify(bars)}`);
    assert.ok(scope.scatter >= 1 && scope.dots > 100, `smoke scatter: ${JSON.stringify(scope)}`);
    assert.equal(scope.polygons, 0, 'fog polygons are gone');
    assert.match(scope.legend, /samples/);
    const tipText = await tip.textContent();
    assert.match(tipText, /min .*avg .*max/);
    assert.match(tipText, /mdev/);
    assert.match(tipText, /loss: .*%/);
    // Hovering the chart alone no longer opens the detail card; the
    // target name (left-aligned) does.
    assert.equal(await page.locator('.fp-pop').count(), 0, 'chart hover must not open the card');
    const nameBox = await page.locator('.fp-head h2 span').first().boundingBox();
    const panelBox = await page.locator('.fp').first().boundingBox();
    assert.ok(nameBox.x - panelBox.x < 40, `name is left-aligned (${nameBox.x - panelBox.x}px from panel edge)`);
    await page.mouse.move(nameBox.x + 4, nameBox.y + nameBox.height / 2);
    await page.locator('.fp-pop').first().waitFor();
    await page.waitForFunction(() => document.querySelector('.fp svg').getBoundingClientRect().height >= 419);
    await page.mouse.move(5, 5);
    await page.waitForFunction(() => !document.querySelector('.fp-pop'));

    // Range buttons run 5m..90d; 5m asks the API for 5 minutes.
    const rangeBtns = await page.locator('#range button').allTextContents();
    assert.deepEqual(rangeBtns, ['5m','15m','30m','1h','3h','6h','12h','24h','3d','7d','14d','30d','60d','90d']);
    await page.locator('#range button[data-r="5m"]').click();
    await page.waitForFunction(() => document.querySelector('#range button[data-r="5m"]').getAttribute('aria-pressed') === 'true');

    // Search window: over 7 days is refused in words; a valid past
    // window queries the API with from/to.
    const dt = sec => { const d = new Date(sec * 1000); const q = n => String(n).padStart(2, '0');
      return `${d.getFullYear()}-${q(d.getMonth() + 1)}-${q(d.getDate())}T${q(d.getHours())}:${q(d.getMinutes())}`; };
    const nowSec = Math.floor(Date.now() / 1000);
    await page.fill('#winFrom', dt(nowSec - 8 * 86400));
    await page.fill('#winTo', dt(nowSec));
    await page.locator('#winForm button[type="submit"]').click();
    assert.match(await page.locator('#winErr').textContent(), /7 days/);
    await page.fill('#winFrom', dt(nowSec - 3 * 86400));
    await page.fill('#winTo', dt(nowSec - 3 * 86400 + 3600));
    await page.locator('#winForm button[type="submit"]').click();
    await page.waitForFunction(() => !document.querySelector('#winClear').hidden);
    await page.waitForTimeout(600);
    assert.ok(seriesURLs.some(u => u.includes('from=')), `custom window queried from/to: ${seriesURLs.slice(-3)}`);
    await page.locator('#winClear').click();
    await page.locator('#range button[data-r="6h"]').click();

    // Anomalies: the recent loss stretch is listed, the 3-day-old one is
    // not, the range select shows the dashboard range, and the series
    // request asks for 360 minutes (6h), not 21600.
    await page.goto(leader + '/#/anomalies');
    await page.locator('#anomRows tr').first().waitFor();
    assert.equal(await page.locator('#anomRange').inputValue(), '6h');
    const rows = await page.locator('#anomRows tr').allTextContents();
    assert.ok(rows.length >= 1, 'anomaly rows rendered');
    const today = new Date();
    const mmdd = d => `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')}`;
    const oldDay = mmdd(new Date(Date.now() - 3 * 86400000));
    assert.ok(!rows.some(r => r.includes(oldDay)), `old event leaked into 6h list: ${rows.join(' | ')}`);
    assert.ok(seriesMinutes.includes(360), `series minutes asked: ${seriesMinutes}`);
    assert.ok(!seriesMinutes.includes(21600), 'seconds sent as minutes');
    const page2 = await browser.newPage({viewport: {width: 1024, height: 768}, locale: 'zh-CN'});
    await page2.goto(leader + '/#/');
    await page2.locator('.fp').first().waitFor();
    assert.equal(await page2.locator('#lang').inputValue(), 'en', 'default UI language is English');
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
    process.kill(-child.pid, 'SIGTERM');
  }
});
