// The Android app's terminal page (android/app/src/main/assets/terminal) in
// headless Chromium, with a stand-in for the app's setuBridge: output is
// drawn and acknowledged, keys and the key bar send input, Ctrl arms, a
// view-only session sends nothing, and the page asks for nothing but its
// own files. Run: node android/test/terminal-page.mjs
// (needs playwright; set PLAYWRIGHT_MODULE to its path if it is elsewhere)
import { createRequire } from 'node:module';
import { createServer } from 'node:http';
import { readFile } from 'node:fs/promises';
import { join, dirname, extname } from 'node:path';
import { fileURLToPath } from 'node:url';
import assert from 'node:assert/strict';

const require = createRequire(import.meta.url);
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..');
const page = join(root, 'android/app/src/main/assets/terminal');
const vendor = join(root, 'web/vendor');
const types = { '.html': 'text/html', '.mjs': 'text/javascript', '.css': 'text/css' };

const requests = [];
const server = createServer(async (req, res) => {
  requests.push(req.url);
  const path = req.url.split('?')[0];
  const file = path.startsWith('/vendor/') ? join(vendor, path.slice(8)) : join(page, path === '/' ? 'index.html' : path.slice(1));
  try {
    const body = await readFile(file);
    res.writeHead(200, { 'content-type': types[extname(file)] || 'application/octet-stream' });
    res.end(body);
  } catch {
    res.writeHead(404);
    res.end();
  }
});
await new Promise((r) => server.listen(0, '127.0.0.1', r));
const base = `http://127.0.0.1:${server.address().port}/`;

const browser = await chromium.launch();
try {
  const ctx = await browser.newContext({ viewport: { width: 390, height: 700 }, hasTouch: true });
  const p = await ctx.newPage();
  const errors = [];
  p.on('pageerror', (e) => errors.push(String(e)));
  // The app's side of setuBridge: records what the page sends, delivers what the test sends.
  await p.addInitScript(() => {
    window.sent = [];
    window.setuBridge = {
      postMessage: (s) => window.sent.push(JSON.parse(s)),
      onmessage: null,
    };
    window.deliver = (m) => window.setuBridge.onmessage({ data: JSON.stringify(m) });
  });
  await p.goto(base);
  await p.waitForFunction(() => window.sent.some((m) => m.t === 'ready'));
  const sent = () => p.evaluate(() => window.sent.splice(0));
  const first = await sent();
  assert.ok(first.some((m) => m.t === 'size' && m.cols > 10 && m.rows > 5), 'reports its size');

  // Output is drawn, then acknowledged once per batch.
  const b64 = Buffer.from('hello \x1b[32mgreen\x1b[0m\r\nsecond line').toString('base64');
  await p.evaluate((d) => { window.deliver({ t: 'out', d }); window.deliver({ t: 'out', d }); }, b64);
  await p.waitForFunction(() => window.sent.filter((m) => m.t === 'ack').length === 2);
  await sent();
  await p.evaluate(() => window.deliver({ t: 'copyScreen' }));
  await p.waitForFunction(() => window.sent.some((m) => m.t === 'copy'));
  const copy = (await sent()).find((m) => m.t === 'copy');
  assert.match(copy.s, /hello green\nsecond linehello green\nsecond line/, 'draws output');

  // reset clears the screen (before a replay).
  await p.evaluate(() => window.deliver({ t: 'reset' }));
  await p.evaluate(() => window.deliver({ t: 'copyScreen' }));
  await p.waitForFunction(() => window.sent.some((m) => m.t === 'copy'));
  assert.equal((await sent()).find((m) => m.t === 'copy').s, '', 'reset clears');

  // Typing, the key bar, and Ctrl then a key.
  await p.locator('.xterm-helper-textarea').focus();
  await p.keyboard.type('ls');
  await p.keyboard.press('Enter');
  await p.locator('#keys button[data-key="esc"]').click();
  await p.locator('#keys button[data-key="up"]').click();
  await p.locator('#keys button[data-key="ctrl"]').click();
  assert.equal(await p.locator('#keys button[data-key="ctrl"]').getAttribute('aria-pressed'), 'true');
  await p.locator('.xterm-helper-textarea').focus();
  await p.keyboard.type('c');
  const input = (await sent()).filter((m) => m.t === 'in').map((m) => m.d).join('');
  assert.equal(input, 'ls\r\x1b\x1b[A\x03', 'sends typed keys, key bar keys and Ctrl+C');

  // Paste goes through xterm (bracketed when the program asked for it).
  await p.evaluate(() => window.deliver({ t: 'out', d: btoa('\x1b[?2004h') }));
  await p.evaluate(() => window.deliver({ t: 'paste', s: 'echo hi' }));
  await p.waitForFunction(() => window.sent.some((m) => m.t === 'in'));
  assert.equal((await sent()).filter((m) => m.t === 'in').map((m) => m.d).join(''), '\x1b[200~echo hi\x1b[201~', 'bracketed paste');

  // View only: no input at all, and no key bar.
  await p.evaluate(() => window.deliver({ t: 'viewOnly', v: true }));
  await p.locator('.xterm-helper-textarea').focus();
  await p.keyboard.type('x');
  await p.evaluate(() => window.deliver({ t: 'paste', s: 'nope' }));
  assert.equal((await sent()).filter((m) => m.t === 'in' || m.t === 'bin').length, 0, 'view-only sends nothing');
  assert.equal(await p.locator('#keys').isVisible(), false, 'view-only hides the key bar');

  // The bell is passed on.
  await p.evaluate(() => window.deliver({ t: 'out', d: btoa('\x07') }));
  await p.waitForFunction(() => window.sent.some((m) => m.t === 'bell'));

  assert.deepEqual(errors, [], 'no page errors');
  const unexpected = requests.filter((u) => !['/', '/terminal.css', '/terminal.mjs', '/vendor/xterm.css', '/vendor/xterm.mjs', '/vendor/addon-fit.mjs'].includes(u));
  assert.deepEqual(unexpected, [], 'loads only its own files');
  console.log('terminal page: ok');
} finally {
  await browser.close();
  server.close();
}
