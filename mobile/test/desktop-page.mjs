// The phone apps' remote desktop page (mobile/desktop) in headless Chromium,
// served the way the apps bundle it (page in desktop/, the web client's
// js/ and style.css beside it), with a stand-in for the app's setuBridge:
// it starts the web viewer, draws a screen update and acknowledges it,
// turns a tap into pointer input, takes binary messages, and loads nothing
// but its own files. Run: node mobile/test/desktop-page.mjs
// (needs playwright; set PLAYWRIGHT_MODULE to its path if it is elsewhere)
import { createRequire } from 'node:module';
import { createServer } from 'node:http';
import { readFile } from 'node:fs/promises';
import { join, dirname, extname } from 'node:path';
import { fileURLToPath } from 'node:url';
import { deflateSync } from 'node:zlib';
import assert from 'node:assert/strict';

const require = createRequire(import.meta.url);
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright');
const root = join(dirname(fileURLToPath(import.meta.url)), '..', '..');
const types = { '.html': 'text/html', '.mjs': 'text/javascript', '.css': 'text/css' };

// The apps' layout: /desktop/* from mobile/desktop, /js/* from web/js, /style.css.
const requests = [];
const server = createServer(async (req, res) => {
  requests.push(req.url);
  const path = req.url.split('?')[0];
  let file;
  if (path.startsWith('/desktop/')) file = join(root, 'mobile/desktop', path.slice(9));
  else if (path.startsWith('/js/')) file = join(root, 'web/js', path.slice(4));
  else if (path === '/style.css') file = join(root, 'web/style.css');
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
const base = `http://127.0.0.1:${server.address().port}`;

// A solid 16x16 PNG, as the host sends tiles (internal/desktop).
function png(w, h, rgb) {
  const crc = (b) => { let c = ~0; for (const x of b) { c ^= x; for (let k = 0; k < 8; k++) c = (c >>> 1) ^ (0xedb88320 & -(c & 1)); } return ~c >>> 0; };
  const chunk = (type, data) => {
    const t = Buffer.from(type);
    const len = Buffer.alloc(4); len.writeUInt32BE(data.length);
    const c = Buffer.alloc(4); c.writeUInt32BE(crc(Buffer.concat([t, data])));
    return Buffer.concat([len, t, data, c]);
  };
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(w, 0); ihdr.writeUInt32BE(h, 4); ihdr[8] = 8; ihdr[9] = 2;
  const raw = Buffer.alloc((w * 3 + 1) * h);
  for (let y = 0; y < h; y++) for (let x = 0; x < w; x++) raw.set(rgb, y * (w * 3 + 1) + 1 + x * 3);
  return Buffer.concat([Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]), chunk('IHDR', ihdr), chunk('IDAT', deflateSync(raw)), chunk('IEND', Buffer.alloc(0))]);
}
const tile = (x, y, w, h, img) => {
  const head = Buffer.alloc(10);
  head[0] = 1; head[1] = 2; head.writeUInt16LE(x, 2); head.writeUInt16LE(y, 4); head.writeUInt16LE(w, 6); head.writeUInt16LE(h, 8);
  return Buffer.concat([head, img]);
};
const frameEnd = (id) => {
  const b = Buffer.alloc(14);
  b[0] = 2; b.writeUInt32LE(id, 1); b.writeInt32LE(5, 5); b.writeInt32LE(5, 9); b[13] = 1;
  return b;
};

const browser = await chromium.launch();
try {
  const page = await (await browser.newContext({ viewport: { width: 390, height: 700 }, hasTouch: true })).newPage();
  const errors = [];
  page.on('pageerror', (e) => errors.push(String(e)));
  await page.addInitScript(() => {
    window.sent = [];
    window.setuBridge = { postMessage: (s) => window.sent.push(JSON.parse(s)), onmessage: null };
    window.deliver = (m) => window.setuBridge.onmessage({ data: typeof m === 'string' ? m : JSON.stringify(m) });
    window.deliverBinary = (b64, tag) => {
      const s = atob(b64);
      const b = new Uint8Array(s.length + 1);
      b[0] = tag;
      for (let i = 0; i < s.length; i++) b[i + 1] = s.charCodeAt(i);
      window.setuBridge.onmessage({ data: b.buffer });
    };
  });
  await page.goto(`${base}/desktop/index.html`);
  await page.waitForFunction(() => window.sent.some((m) => m.t === 'ready'));
  const take = () => page.evaluate(() => window.sent.splice(0));
  const ctls = (list) => list.filter((m) => m.t === 'ctl').map((m) => JSON.parse(m.m));

  // Start the viewer, then the host's screen description and a frame.
  await page.evaluate(() => window.deliver({ t: 'start', control: true, os: 'linux', audio: false }));
  await page.evaluate(() => window.deliver({ t: 'ctl', m: JSON.stringify({ t: 'screen', displays: [{ name: 'main', w: 64, h: 48, primary: true }], display: 0 }) }));
  const red = png(16, 16, [220, 0, 0]).toString('base64');
  await page.evaluate(([d]) => window.deliver({ t: 'scr', d }), [tile(0, 0, 16, 16, Buffer.from(red, 'base64')).toString('base64')]);
  await page.evaluate(([d]) => window.deliver({ t: 'scr', d }), [frameEnd(7).toString('base64')]);
  await page.waitForFunction(() => window.sent.some((m) => m.t === 'ctl' && JSON.parse(m.m).t === 'ack'));
  const acks = ctls(await take()).filter((c) => c.t === 'ack');
  assert.deepEqual(acks.map((c) => c.frame), [7], 'acknowledges the frame it drew');
  const pixel = await page.evaluate(() => Array.from(document.getElementById('desk-canvas').getContext('2d').getImageData(2, 2, 1, 1).data.slice(0, 3)));
  assert.ok(pixel[0] > 180 && pixel[1] < 40, `draws the tile (pixel ${pixel})`);

  // The same as binary messages (Android sends ArrayBuffers when it can).
  await page.evaluate(([d]) => window.deliverBinary(d, 1), [frameEnd(8).toString('base64')]);
  await page.waitForFunction(() => window.sent.some((m) => m.t === 'ctl' && JSON.parse(m.m).frame === 8));
  await take();

  // A tap on the screen is pointer input for the host.
  const box = await page.locator('#desk-canvas').boundingBox();
  await page.touchscreen.tap(box.x + box.width / 2, box.y + box.height / 2);
  await page.waitForFunction(() => window.sent.some((m) => m.t === 'ctl' && JSON.parse(m.m).t === 'pointer'));
  const pointers = ctls(await take()).filter((c) => c.t === 'pointer');
  assert.ok(pointers.length >= 2 && pointers.every((p) => p.x >= 0 && p.x <= 64 && p.y >= 0 && p.y <= 48), `tap -> pointer ${JSON.stringify(pointers)}`);

  assert.deepEqual(errors, [], 'no page errors');
  const own = (u) => u.startsWith('/desktop/') || u.startsWith('/js/') || u === '/style.css';
  assert.deepEqual(requests.filter((u) => !own(u)), [], 'loads only its own files');
  console.log('desktop page: ok');
} finally {
  await browser.close();
  server.close();
}
