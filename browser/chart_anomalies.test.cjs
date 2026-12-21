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
  try {
    const page = await browser.newPage({viewport: {width: 1280, height: 900}});
    await page.addInitScript(() => { localStorage.setItem('fp_lang', 'en'); localStorage.setItem('fp_range', '6h'); });
    page.on('console', m => { if (m.type() === 'error') errors.push(m.text()); });
    page.on('pageerror', e => errors.push(e.message));
    await page.route(/\/api\/series\?/, async r => {
      const u = new URL(r.request().url());
      seriesMinutes.push(Number(u.searchParams.get('minutes')));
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
    assert.ok(scope.scatter >= 1 && scope.dots > 100, `smoke scatter: ${JSON.stringify(scope)}`);
    assert.equal(scope.polygons, 0, 'fog polygons are gone');
    assert.match(scope.legend, /samples/);
    const tipText = await tip.textContent();
    assert.match(tipText, /min .*avg .*max/);
    assert.match(tipText, /mdev/);
    assert.match(tipText, /loss: .*%/);
    await page.waitForFunction(() => document.querySelector('.fp svg').getBoundingClientRect().height >= 419);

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
    assert.deepEqual(errors, []);
  } finally {
    await browser.close();
    process.kill(-child.pid, 'SIGTERM');
  }
});
