// Drive the real page at phone size with a stand-in hub's log and job calls.
import test from 'node:test';
import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import { readFile } from 'node:fs/promises';
import { createRequire } from 'node:module';
import { join } from 'node:path';

const root = process.env.STUDIO_SCREENSHOT_BROWSER_DIR || '/opt/ms-playwright';
const lib = join(root, 'lib', 'node_modules', 'playwright-core');
const skip = !existsSync(lib) && 'no playwright-core';
const jobs = [
  { id: 1, state: 'running', command: 'make' },
  { id: 2, state: 'exited', draining: true, command: 'serve' },
  { id: 3, state: 'exited', done: false, command: 'test', output: 'tests passed' },
];

test('web jobs are active by default, with a touch path to history', { skip }, async (t) => {
  process.env.PLAYWRIGHT_BROWSERS_PATH ||= root;
  const { chromium } = createRequire(import.meta.url)(lib);
  const browser = await chromium.launch({ args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  t.after(() => browser.close());
  const page = await browser.newPage({ hasTouch: true, viewport: { width: 390, height: 844 }, serviceWorkers: 'block' });
  page.setDefaultTimeout(5000);
  await page.addInitScript(({ jobs }) => {
    window.EventSource = class extends EventTarget {
      constructor() {
        super();
        const event = (type, data, id) => this.dispatchEvent(new MessageEvent(type, { data: JSON.stringify(data), lastEventId: String(id ?? '') }));
        window.setJobs = (jobs) => event('state', { jobs });
        setTimeout(() => {
          event('hello', { conn: 'local', upto: 3, does: true });
          event('sent', { id: 'i', method: 'initialize' }, 0);
          event('message', { id: 'i', result: {} }, 1);
          event('sent', { id: 'l', method: 'session/load', params: { sessionId: 's1' } }, 2);
          event('message', { id: 'l', result: {} }, 3);
          window.setJobs(jobs);
        }, 0);
      }
      close() {}
    };
  }, { jobs });
  const calls = [];
  await page.route('http://localhost/**', async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path === '/api/info') return route.fulfill({ json: {} });
    if (path === '/api/call') {
      const { method, params } = route.request().postDataJSON();
      calls.push([method, params]);
      if (method === '_studio-agent/jobs') return route.fulfill({ json: { result: { details: jobs } } });
      if (method === '_studio-agent/job_stop') return route.fulfill({ json: { result: {} } });
      if (method === 'session/list') return route.fulfill({ json: { result: { sessions: [] } } });
    }
    if (path.startsWith('/api/')) return route.abort();
    if (path === '/') return route.fulfill({ contentType: 'text/html', body: await readFile(new URL('../web/index.html', import.meta.url)) });
    if (/^\/(?:core\/)?[a-z.]+\.(?:js|css)$/.test(path)) {
      return route.fulfill({ contentType: path.endsWith('.js') ? 'text/javascript' : 'text/css', body: await readFile(new URL('../web' + path, import.meta.url)) });
    }
    return route.fulfill({ status: 404 });
  });
  await page.goto('http://localhost/#s1');
  const chips = page.locator('#chips button');
  await page.locator('#chips').getByRole('button', { name: 'job 2', exact: true }).waitFor();
  assert.deepEqual(await chips.allTextContents(), ['job 1', 'job 2']);
  await page.locator('#menu').tap();
  await page.getByRole('button', { name: 'Jobs', exact: true }).tap();
  const panel = page.locator('#p-dyn');
  assert.doesNotMatch(await panel.innerText(), /finished job|job 3/);
  await panel.getByRole('button', { name: /job 2.*process it started still runs/ }).tap();
  await Promise.all([
    page.waitForResponse((r) => r.url().includes('/api/call') && r.request().postDataJSON().method === '_studio-agent/job_stop'),
    panel.getByRole('button', { name: 'Stop this job' }).tap(),
  ]);
  assert.ok(calls.some(([method, params]) => method === '_studio-agent/job_stop' && params.id === 2));
  await page.locator('#sheetclose').tap();
  await page.locator('#menu').tap();
  await page.getByRole('button', { name: 'Jobs', exact: true }).tap();
  await panel.getByRole('button', { name: 'Show all jobs' }).tap();
  await panel.getByRole('button', { name: /job 3/ }).tap();
  await panel.getByText('tests passed').waitFor();
  assert.equal(await panel.getByRole('button', { name: 'Stop this job' }).count(), 0);
  await page.locator('#sheetclose').tap();
  await page.evaluate((finished) => window.setJobs(finished), [jobs[2]]);
  await page.locator('#chips').waitFor({ state: 'hidden' });
  await page.locator('#input').fill('/jobs');
  await page.locator('#send').tap();
  await panel.getByText('No active jobs.').waitFor();
  assert.doesNotMatch(await panel.innerText(), /job 3/);
  await page.locator('#sheetclose').tap();
  await page.locator('#input').fill('/jobs all');
  await page.locator('#send').tap();
  await panel.getByRole('button', { name: /job 3/ }).waitFor();
});
