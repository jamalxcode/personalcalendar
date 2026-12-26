// UI checks for Smart Cal's panel, Settings and week window, run in Chromium against the real
// frontend with a mocked Go backend (mock-runtime.js). Fails on page errors, sideways overflow
// or missing pieces; saves screenshots to tools/ui-check/out/ for a look.
//   cd tools/ui-check && node check.js            (Playwright must be installed)
//   node check.js panel settings                  (only some checks)
const { chromium } = require('playwright');
const fs = require('fs');
const path = require('path');
const FE = path.join(__dirname, '..', '..', 'frontend');
const OUT = path.join(__dirname, 'out');
fs.mkdirSync(OUT, { recursive: true });
const TYPES = { js: 'text/javascript', css: 'text/css', png: 'image/png', html: 'text/html', svg: 'image/svg+xml' };
let failures = 0;
const fail = (name, msg) => { failures++; console.log(`✗ ${name}: ${msg}`); };

async function run(browser, name, { url = 'index.html', w = 380, h = 700, dark = false, init, act } = {}) {
  const ctx = await browser.newContext({ viewport: { width: w, height: h }, colorScheme: dark ? 'dark' : 'light' });
  const p = await ctx.newPage();
  const errs = [];
  if (init) await p.addInitScript(init);
  p.on('pageerror', (e) => errs.push(e.message));
  p.on('console', (m) => m.type() === 'error' && errs.push(m.text()));
  await p.route('http://app.local/**', (r) => {
    const f = new URL(r.request().url()).pathname.slice(1);
    if (f === 'wails/runtime.js') return r.fulfill({ path: path.join(__dirname, 'mock-runtime.js'), contentType: TYPES.js });
    const fp = path.join(FE, f);
    if (!fs.existsSync(fp)) return r.fulfill({ status: 404, body: '' });
    r.fulfill({ path: fp, contentType: TYPES[f.split('.').pop()] || 'text/plain' });
  });
  await p.goto('http://app.local/' + url);
  await p.waitForTimeout(800);
  try {
    if (act) await act(p, (msg) => fail(name, msg));
  } catch (e) {
    fail(name, e.message.split('\n')[0]);
  }
  const over = await p.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
  if (over > 1) fail(name, `scrolls sideways by ${over}px`);
  await p.screenshot({ path: path.join(OUT, name + '.png') });
  if (errs.length) fail(name, 'page errors: ' + errs.slice(0, 3).join(' | '));
  else if (!failures) console.log(`✓ ${name}`);
  await ctx.close();
}

const panelChecks = async (p, bad) => {
  if ((await p.locator('#grid .day').count()) < 28) bad('month grid has fewer than 28 days');
  if (!(await p.locator('#quick').isVisible())) bad('AI box missing');
  if (!(await p.locator('#todayLine').textContent()).trim()) bad("today's date is empty");
};
const jobs = {
  panel: (b) => run(b, 'panel', { act: panelChecks }),
  panelDark: (b) => run(b, 'panel-dark', { dark: true, act: panelChecks }),
  panelCalm: (b) => run(b, 'panel-calm', { init: () => { window.__PLAYFUL = false; }, act: panelChecks }),
  wide: (b) => run(b, 'wide', { w: 760, init: () => { window.__LAYOUT = 'wide'; }, act: panelChecks }),
  bigText: (b) => run(b, 'big-text', { init: () => { window.__ZOOM = 130; }, act: panelChecks }),
  add: (b) => run(b, 'add', { act: async (p, bad) => {
    await p.fill('#quick', 'meet miteb saturday 10am at starbucks');
    await p.press('#quick', 'Enter');
    await p.waitForTimeout(600);
    const calls = await p.evaluate(() => window.__calls || []);
    if (!calls.some((c) => c === 'Ask' || c === 'AskWith')) bad('typing in the AI box did not ask');
  } }),
  draftCalm: (b) => run(b, 'draft-calm', { init: () => { window.__PLAYFUL = false; window.__CONFIRM = true; }, act: async (p, bad) => {
    await p.fill('#quick', 'meet miteb saturday 10am at starbucks');
    await p.press('#quick', 'Enter');
    await p.waitForTimeout(600);
    if (!(await p.locator('.draft-meta .sym').count())) bad('draft details still use emoji with Playful off');
  } }),
  ghost: (b) => run(b, 'ghost', { act: async (p, bad) => {
    await p.type('#quick', 'meet miteb saturday 10am', { delay: 15 });
    await p.waitForTimeout(700);
    if (!(await p.locator('#ghost:not(.hidden)').count())) bad('no live preview while typing');
    if (!(await p.locator('.day.ghosted').count())) bad('the preview day is not marked in the month');
  } }),
  change: (b) => run(b, 'change', { init: () => { window.__CHANGE = true; }, act: async (p, bad) => {
    await p.fill('#quick', 'move the DEWA follow up to 1 month from now');
    await p.press('#quick', 'Enter');
    await p.waitForTimeout(600);
    if (!(await p.locator('.chg s').count())) bad('change card does not strike the old time');
  } }),
  year: (b) => run(b, 'year', { w: 380, h: 760, act: async (p, bad) => {
    await p.click('#views button[data-view=year]', { force: true });
    await p.waitForTimeout(700);
    if ((await p.locator('.ym').count()) !== 12) bad('year view does not show 12 months');
    const cells = p.locator('.ym:nth-child(12) .ym-grid i[data-t]');
    const a = await cells.nth(20).boundingBox(), z = await cells.nth(27).boundingBox();
    await p.mouse.move(a.x + 4, a.y + 4); await p.mouse.down();
    await p.mouse.move(z.x + 4, z.y + 4, { steps: 6 }); await p.mouse.up();
    await p.waitForTimeout(500);
    if (!(await p.locator('#yrRange:not(.hidden)').count())) bad('dragging across days did not show the range');
    await p.evaluate(() => document.getElementById('yrRange').scrollIntoView());
  } }),
  yearWide: (b) => run(b, 'year-wide', { w: 760, h: 760, init: () => { window.__LAYOUT = 'wide'; }, act: async (p) => {
    await p.click('#views button[data-view=year]', { force: true });
    await p.waitForTimeout(700);
  } }),
  motion: (b) => run(b, 'motion', { act: async (p, bad) => {
    await p.click('#nextMonth', { force: true }); await p.waitForTimeout(300);
    await p.click('#prevMonth', { force: true }); await p.waitForTimeout(300);
    await p.keyboard.press('Escape');
    const row = p.locator('#list .ev').nth(1);
    await row.hover();
    const del = row.locator('.tools button').last();
    if (await del.count()) { await del.click({ force: true }); await p.waitForTimeout(600); }
    await p.locator('#list .ev').first().click({ force: true });
    await p.waitForTimeout(400);
    if (!(await p.locator('.sheet:not(.hidden)').count())) bad('event card did not open after the grow animation');
  } }),
  weekCalm: (b) => run(b, 'week-calm', { url: 'week.html', w: 1120, h: 780, init: () => { window.__PLAYFUL = false; } }),
  event: (b) => run(b, 'event', { act: async (p, bad) => {
    await p.locator('#list .ev').first().click({ force: true });
    await p.waitForTimeout(500);
    if (!(await p.locator('#sheet:not(.hidden), .sheet:not(.hidden)').count())) bad('event card did not open');
  } }),
  settings: (b) => run(b, 'settings', { url: 'index.html?settings=1', w: 620, h: 720, act: async (p, bad) => {
    const tabs = p.locator('#tabs button');
    const n = await tabs.count();
    if (n < 4) bad(`only ${n} Settings tabs`);
    for (let i = 0; i < n; i++) {
      await tabs.nth(i).click();
      await p.waitForTimeout(150);
      await p.screenshot({ path: path.join(OUT, `settings-${i}.png`) });
    }
  } }),
  settingsDark: (b) => run(b, 'settings-dark', { url: 'index.html?settings=1', w: 620, h: 720, dark: true }),
  week: (b) => run(b, 'week', { url: 'week.html', w: 1120, h: 780, act: async (p, bad) => {
    if (!(await p.locator('.wk-ev').count())) bad('week window shows no events');
  } }),
};

(async () => {
  const browser = await chromium.launch();
  const pick = process.argv.slice(2);
  for (const [k, f] of Object.entries(jobs)) if (!pick.length || pick.includes(k)) await f(browser);
  await browser.close();
  console.log(failures ? `\n${failures} problem(s) — screenshots in ${OUT}` : `\nAll UI checks passed — screenshots in ${OUT}`);
  process.exit(failures ? 1 : 0);
})();
