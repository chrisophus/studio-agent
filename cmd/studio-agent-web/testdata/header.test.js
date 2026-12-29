'use strict';
// Header controls at phone size, in a real browser, against the running demo preview.
// Skipped unless the preview's port ($SANDBOX_PORT_WEB, or STUDIO_WEB_URL) and the host's
// playwright-core + Chromium (/opt/ms-playwright, or STUDIO_SCREENSHOT_BROWSER_DIR) are there.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const url = process.env.STUDIO_WEB_URL || (process.env.SANDBOX_PORT_WEB && `http://127.0.0.1:${process.env.SANDBOX_PORT_WEB}/`);
const root = process.env.STUDIO_SCREENSHOT_BROWSER_DIR || '/opt/ms-playwright';
const lib = path.join(root, 'lib', 'node_modules', 'playwright-core');
const skip = !url ? 'no preview port' : !fs.existsSync(lib) ? 'no playwright-core' : false;

async function open(t) {
  process.env.PLAYWRIGHT_BROWSERS_PATH ||= root;
  const { chromium } = require(lib);
  const browser = await chromium.launch({ args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  t.after(() => browser.close());
  const ctx = await browser.newContext({ viewport: { width: 390, height: 844 }, hasTouch: true });
  const page = await ctx.newPage();
  await page.goto(url, { waitUntil: 'load' });
  await page.waitForSelector('#sessions button', { timeout: 20000 });
  await page.locator('#sessions details').evaluateAll((ds) => ds.forEach((d) => { d.open = true; }));
  await page.locator('#sessions button', { hasText: 'Add a test for the cart total' }).first().click();
  await page.waitForSelector('#status .modelbtn', { timeout: 20000 });
  return page;
}

const statusHeight = (page) => page.$eval('#status', (e) => e.getBoundingClientRect().height);

test('the model button is on main only, and its tap area is the button', { skip }, async (t) => {
  const page = await open(t);
  const mainHeight = await statusHeight(page);

  // The tap lands on the button, over at least 32 px of height.
  const hit = await page.$eval('#status .modelbtn', (b) => {
    const r = b.getBoundingClientRect();
    const x = r.left + r.width / 2;
    const isBtn = (x, y) => { const el = document.elementFromPoint(x, y); return !!el && (el === b || b.contains(el)); };
    // Count the hit height: step down one pixel at a time from 10 px above the box to 10 px below it.
    let count = 0;
    for (let y = Math.floor(r.top) - 10; y <= Math.ceil(r.bottom) + 10; y++) if (isBtn(x, y)) count++;
    return { count, hit: isBtn(x, r.top + r.height / 2) };
  });
  assert.ok(hit.hit, 'elementFromPoint at the middle of .modelbtn is not the button');
  assert.ok(hit.count >= 32, `the button takes a tap over ${hit.count}px of height`);
  console.log(`hit height: ${hit.count}px`);

  // In a side thread the model is text, and the header is as high as before.
  await page.fill('#input', '/fork look at the totals');
  await page.click('#send');
  // The fork opens on screen at once, with its chip.
  await page.waitForSelector('#chips .chip.on:not(:first-child)', { timeout: 20000 });
  await page.waitForFunction(() => !document.querySelector('#status .modelbtn'));
  const text = await page.$eval('#status', (e) => e.textContent);
  assert.match(text, /opus|sonnet|haiku|fake|claude/i, `the model is not shown as text: ${text}`);
  assert.equal(await statusHeight(page), mainHeight, 'the header height changed');

  // Back on main the button is back and opens the model choice.
  await page.locator('#chips .chip', { hasText: 'main' }).click();
  await page.waitForSelector('#status .modelbtn');
  assert.equal(await statusHeight(page), mainHeight, 'the header height changed on main');
  await page.click('#status .modelbtn');
  await page.waitForSelector('#settings:not([hidden])');
  assert.ok(await page.$eval('#model', (s) => !s.hidden), 'the model choice is not shown');
  await page.click('#sheetclose');
  // Close the fork, so that the saved session is left as found.
  await page.locator('#chips .chip:not(.on)').last().click();
  await page.fill('#input', '/quit');
  await page.click('#send');
  await page.waitForSelector('#status .modelbtn');
});
