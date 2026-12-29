#!/usr/bin/env node
// Takes a picture of the preview's page at phone size, with the host's shared headless Chromium.
//
//   node .sandbox/screenshot.mjs <url> <out.png> [--width 390] [--height 844] [--full] [--clip x,y,w,h]
//   node .sandbox/screenshot.mjs --check     (starts the browser and closes it: what `doctor` runs)
//
// The page's views that have no address of their own are reached by a query the page itself ignores:
//   ?shot=menu   the sessions list, open, with the saved sessions unfolded
//   ?shot=long   the long example chat, opened from the list, with two runs of commands unfolded
// Any other URL is taken as it is. (.sandbox/ui.md says how to reach the rest.)
//
// - <url> must be on localhost (127.0.0.1, localhost or [::1]): the sandbox's own page, nothing else.
// - <out.png> must be under scratch/ (the worktree's, or the slot's: $SANDBOX_SLOT_DIR/scratch).
// - Chromium and playwright-core are the host's: /opt/ms-playwright (`studio_screenshot_browser`).
//   Without them the script says so and exits 0: a picture is best effort, never a reason to fail.
// Exit 1 only for a wrong call, exit 2 when the browser is there but the page could not be taken.
import { createRequire } from "node:module";
import { existsSync, mkdirSync } from "node:fs";
import path from "node:path";

const root = process.env.STUDIO_SCREENSHOT_BROWSER_DIR || "/opt/ms-playwright";
const usage = "usage: node .sandbox/screenshot.mjs <url> <out.png> [--width 390] [--height 844] [--full] [--clip x,y,w,h]";

const args = process.argv.slice(2);
const pos = [];
let width = 390, height = 844, full = false, clip = null, check = false;
for (let i = 0; i < args.length; i++) {
  const a = args[i];
  if (a === "--full") full = true;
  else if (a === "--check") check = true;
  else if (a === "--clip") {
    const n = String(args[++i]).split(",").map(Number);
    if (n.length !== 4 || !n.every((v) => Number.isInteger(v)) || n[0] < 0 || n[1] < 0 || n[2] < 1 || n[3] < 1) { console.error(`--clip needs x,y,width,height as whole numbers\n${usage}`); process.exit(1); }
    clip = { x: n[0], y: n[1], width: n[2], height: n[3] };
  } else if (a === "--width" || a === "--height") {
    const n = Number(args[++i]);
    if (!Number.isInteger(n) || n < 100 || n > 4000) { console.error(`${a} needs a number from 100 to 4000\n${usage}`); process.exit(1); }
    if (a === "--width") width = n; else height = n;
  } else if (a.startsWith("--")) { console.error(`unknown option ${a}\n${usage}`); process.exit(1); }
  else pos.push(a);
}
if (check && pos.length === 0) pos.push("http://127.0.0.1/", "scratch/check.png");
if (pos.length !== 2) { console.error(usage); process.exit(1); }
const [url, out] = pos;

let u;
try { u = new URL(url); } catch { console.error(`not a URL: ${url}`); process.exit(1); }
if (!["http:", "https:"].includes(u.protocol) || !["127.0.0.1", "localhost", "[::1]"].includes(u.hostname)) {
  console.error(`only a localhost URL is taken, not ${url}`);
  process.exit(1);
}

const outAbs = path.resolve(out);
const scratches = [path.resolve("scratch"), process.env.SANDBOX_SLOT_DIR && path.resolve(process.env.SANDBOX_SLOT_DIR, "scratch")].filter(Boolean);
if (!scratches.some((s) => outAbs.startsWith(s + path.sep))) {
  console.error(`write the picture under scratch/ (${scratches.join(" or ")}), not ${out}`);
  process.exit(1);
}

const lib = path.join(root, "lib", "node_modules", "playwright-core");
if (!existsSync(lib)) {
  console.error(`no screenshot browser on this host (${lib} is missing): no picture taken. The worker's playbook sets it up with studio_screenshot_browser: true.`);
  process.exit(0);
}
process.env.PLAYWRIGHT_BROWSERS_PATH ||= root;

let browser;
try {
  const { chromium } = createRequire(import.meta.url)(lib);
  // --no-sandbox: Chromium's own sandbox needs user namespaces, which the agent's bubblewrap does not give a child.
  browser = await chromium.launch({ args: ["--no-sandbox", "--disable-dev-shm-usage"] });
} catch (e) {
  // The library is here but its Chromium is not: a broken install, not a host without a browser.
  console.error(`Chromium did not start from ${root}: ${String(e.message).split("\n")[0]}`);
  process.exit(2);
}
if (check) { await browser.close(); console.log(`Chromium starts from ${root}`); process.exit(0); }
try {
  mkdirSync(path.dirname(outAbs), { recursive: true });
  const ctx = await browser.newContext({ viewport: { width, height }, deviceScaleFactor: 2, hasTouch: width < 700 });
  const page = await ctx.newPage();
  const shot = u.searchParams.get("shot");
  await page.goto(url, { waitUntil: "load", timeout: 20000 });
  if (shot === "menu" || shot === "long") {
    // The page opens its list when it has no session to show.
    await page.waitForSelector("#sessions button", { timeout: 20000 });
    if (shot === "menu") {
      await page.evaluate(() => document.querySelectorAll("#sessions details").forEach((d) => { d.open = true; }));
    } else {
      await page.evaluate(() => document.querySelectorAll("#sessions details").forEach((d) => { d.open = true; }));
      await page.locator("#sessions button", { hasText: "Add a test for the cart total" }).first().click();
      await page.waitForSelector("#log details.fold", { timeout: 20000 });
      // The finished commands are folded into lines; unfold the second and third, so that the picture
      // shows commands with their output, and scroll to them.
      await page.evaluate(() => {
        const folds = [...document.querySelectorAll("#log details.fold")];
        for (const d of folds.slice(1, 3)) d.open = true;
        if (folds[1]) folds[1].scrollIntoView({ block: "start" });
      });
    }
  }
  await page.waitForTimeout(800); // the page draws after its stream has caught up
  await page.screenshot(clip ? { path: outAbs, clip } : { path: outAbs, fullPage: full });
  console.log(`wrote ${out} (${width}x${height}${full ? ", full page" : ""}${clip ? ", clipped" : ""}${shot ? `, ${shot}` : ""})`);
} catch (e) {
  console.error(`could not take ${url}: ${e.message}`);
  process.exitCode = 2;
} finally {
  await browser.close();
}
