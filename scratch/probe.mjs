import { createRequire } from "node:module";
const { chromium } = createRequire(import.meta.url)("/opt/ms-playwright/lib/node_modules/playwright-core");
const b = await chromium.launch({ args: ["--no-sandbox"] });
const ctx = await b.newContext({ viewport: { width: 390, height: 844 }, deviceScaleFactor: 1 });
const p = await ctx.newPage();
const [title, out] = process.argv.slice(2, 4);
const msg = process.argv[4];
await p.goto("http://127.0.0.1:18401/");
await p.waitForSelector("#sessions button");
await p.evaluate(() => document.querySelectorAll("#sessions details").forEach((d) => { d.open = true; }));
await p.locator("#sessions button", { hasText: title }).first().click();
await p.waitForTimeout(2500);
if (msg) { await p.fill("#input", msg); await p.click("#send"); await p.waitForTimeout(4000); }
await p.screenshot({ path: out });
console.log((await p.locator("#log").innerText()).slice(-1500));
await b.close();
