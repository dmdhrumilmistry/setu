// The Android app's terminal page (android/app/src/main/assets/terminal) in
// headless Chromium, with a stand-in for the app's setuBridge: the terminal
// fills the screen, output is drawn and acknowledged, Nerd Font symbols in
// prompts are drawn from the bundled font, typing sends input, a view-only
// session sends nothing, and the page asks for nothing but its own files. (The key row and input bar are native, in TerminalActivity.) Run: node android/test/terminal-page.mjs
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
    // Unknown types as text/plain, as WebViewAssetLoader serves what it cannot guess (fonts).
    res.writeHead(200, { 'content-type': types[extname(file)] || 'text/plain' });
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
  // 700 px of 13 px text: the terminal must fill it, not collapse to a row.
  const size = first.filter((m) => m.t === 'size').pop();
  assert.ok(size && size.cols > 30 && size.rows > 25, `fills the screen (got ${JSON.stringify(size)})`);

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

  // Typing into the terminal, after the app asks it to take the keyboard.
  await p.evaluate(() => window.deliver({ t: 'focus' }));
  assert.ok(await p.evaluate(() => document.activeElement?.classList.contains('xterm-helper-textarea')), 'focus takes the keyboard');
  await p.keyboard.type('ls');
  await p.keyboard.press('Enter');
  await p.keyboard.press('ArrowUp');
  const input = (await sent()).filter((m) => m.t === 'in').map((m) => m.d).join('');
  assert.equal(input, 'ls\r\x1b[A', 'sends typed keys');

  // Paste goes through xterm (bracketed when the program asked for it).
  await p.evaluate(() => window.deliver({ t: 'out', d: btoa('\x1b[?2004h') }));
  await p.evaluate(() => window.deliver({ t: 'paste', s: 'echo hi' }));
  await p.waitForFunction(() => window.sent.some((m) => m.t === 'in'));
  assert.equal((await sent()).filter((m) => m.t === 'in').map((m) => m.d).join(''), '\x1b[200~echo hi\x1b[201~', 'bracketed paste');

  // A starship/powerline prompt: private use area symbols no system font has
  // must come from the bundled Nerd Font, not draw as boxes.
  await p.evaluate(() => window.deliver({ t: 'reset' }));
  const prompt = '\ue0b6\uf07b ~/repos\ue0b0 \ue0a0 main \uf00c\r\nx  ~/repos\r\n';
  await p.evaluate((d) => window.deliver({ t: 'out', d }), Buffer.from(prompt).toString('base64'));
  await p.waitForFunction(() => [...document.fonts].some((f) => f.family.replace(/"/g, '') === 'Symbols Nerd Font Mono' && f.status === 'loaded'));
  const cdp = await ctx.newCDPSession(p);
  await cdp.send('DOM.enable');
  await cdp.send('CSS.enable');
  const { root: doc } = await cdp.send('DOM.getDocument');
  const { nodeId } = await cdp.send('DOM.querySelector', { nodeId: doc.nodeId, selector: '.xterm-rows > div' });
  const { fonts } = await cdp.send('CSS.getPlatformFontsForNode', { nodeId });
  const nerd = fonts.find((f) => f.familyName === 'Symbols Nerd Font Mono');
  assert.ok(nerd && nerd.glyphCount >= 5, `prompt symbols drawn with the Nerd Font (got ${JSON.stringify(fonts)})`);
  // Each symbol keeps to one cell: text after two of them lines up with the
  // same text after two plain characters on the next row.
  const xOf = (row, needle) => p.evaluate(([row, needle]) => {
    const el = document.querySelectorAll('.xterm-rows > div')[row];
    const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    for (let n; (n = walk.nextNode());) {
      const i = n.data.indexOf(needle);
      if (i < 0) continue;
      const r = document.createRange();
      r.setStart(n, i);
      r.setEnd(n, i + 1);
      return r.getBoundingClientRect().left;
    }
    return NaN;
  }, [row, needle]);
  await p.waitForFunction(() => document.querySelectorAll('.xterm-rows > div')[1].textContent.includes('~/repos'));
  let icon = 0;
  let plain = 0;
  for (let i = 0; i < 20; i++) {
    [icon, plain] = [await xOf(0, '~'), await xOf(1, '~')];
    if (Math.abs(icon - plain) < 0.5) break;
    await p.waitForTimeout(100);
  }
  assert.ok(Math.abs(icon - plain) < 0.5, `symbols keep to their cells (text at ${icon}px after symbols, ${plain}px after plain text)`);

  // View only: no input at all, and no key bar.
  await p.evaluate(() => window.deliver({ t: 'viewOnly', v: true }));
  await p.locator('.xterm-helper-textarea').focus();
  await p.keyboard.type('x');
  await p.evaluate(() => window.deliver({ t: 'paste', s: 'nope' }));
  assert.equal((await sent()).filter((m) => m.t === 'in' || m.t === 'bin').length, 0, 'view-only sends nothing');

  // The bell is passed on.
  await p.evaluate(() => window.deliver({ t: 'out', d: btoa('\x07') }));
  await p.waitForFunction(() => window.sent.some((m) => m.t === 'bell'));

  assert.deepEqual(errors, [], 'no page errors');
  const unexpected = requests.filter((u) => !['/', '/terminal.css', '/terminal.mjs', '/vendor/xterm.css', '/vendor/xterm.mjs', '/vendor/addon-fit.mjs', '/vendor/SymbolsNerdFontMono-Regular.ttf'].includes(u));
  assert.deepEqual(unexpected, [], 'loads only its own files');
  console.log('terminal page: ok');
} finally {
  await browser.close();
  server.close();
}
