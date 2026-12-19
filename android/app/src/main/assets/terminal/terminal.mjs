// setu Android app: the terminal page. The app's native side holds the
// connection; this page draws output with xterm.js and sends keystrokes back.
// Messages are JSON strings over setuBridge (WebViewCompat.addWebMessageListener,
// limited to this page's origin):
//   app -> page: reset, out {d: base64}, font {size}, viewOnly {v}, paste {s}, copyScreen, focus
//   page -> app: ready, ack (one per out, once drawn), in {d}, bin {d}, size {cols, rows}, bell, copy {s}
// The key row and the input bar are native (TerminalActivity); Ctrl is applied there.
import { Terminal } from './vendor/xterm.mjs';
import { FitAddon } from './vendor/addon-fit.mjs';

const bridge = globalThis.setuBridge;
const send = (m) => bridge && bridge.postMessage(JSON.stringify(m));

const term = new Terminal({
  cursorBlink: true,
  fontSize: 13,
  // The symbols font draws what prompts use from the private use area.
  fontFamily: 'ui-monospace, "Roboto Mono", "Droid Sans Mono", "Symbols Nerd Font Mono", monospace',
  scrollback: 5000,
  theme: { background: '#0b0e14', foreground: '#d8dee9', cursor: '#7dd3fc' },
});
const fit = new FitAddon();
term.loadAddon(fit);
const el = document.getElementById('term');
term.open(el);
// The symbols font loads only when a prompt first draws one of its glyphs,
// after xterm.js has measured (and cached) that glyph's width without it, so
// icons would push the rest of the line out of its cells. Once it is in,
// a changed font family string makes xterm.js measure again.
document.fonts.addEventListener('loadingdone', (e) => {
  if (!e.fontfaces.some((f) => f.family.includes('Symbols Nerd Font'))) return;
  const family = term.options.fontFamily;
  term.options.fontFamily = family.endsWith(' ') ? family.trimEnd() : `${family} `;
});

let viewOnly = false;
const refit = () => { try { fit.fit(); } catch { /* not laid out yet */ } };
new ResizeObserver(refit).observe(el);
if (window.visualViewport) window.visualViewport.addEventListener('resize', refit);
term.onResize(({ cols, rows }) => send({ t: 'size', cols, rows }));
term.onBell(() => send({ t: 'bell' }));
term.onData((d) => { if (!viewOnly) send({ t: 'in', d }); });
term.onBinary((d) => { if (!viewOnly) send({ t: 'bin', d }); });

const decode = (b64) => {
  const s = atob(b64);
  const out = new Uint8Array(s.length);
  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i);
  return out;
};

const screenText = () => {
  const b = term.buffer.active;
  const lines = [];
  for (let i = 0; i < term.rows; i++) lines.push(b.getLine(b.viewportY + i)?.translateToString(true) ?? '');
  return lines.join('\n').replace(/\s+$/, '');
};

if (bridge) {
  bridge.onmessage = (e) => {
    let m;
    try { m = JSON.parse(e.data); } catch { return; }
    switch (m.t) {
      case 'out':
        // The app waits for these acks, so a burst never piles up here.
        term.write(decode(m.d), () => send({ t: 'ack' }));
        break;
      case 'reset':
        term.reset();
        break;
      case 'font':
        if (m.size >= 9 && m.size <= 24) { term.options.fontSize = m.size; refit(); }
        break;
      case 'viewOnly':
        viewOnly = !!m.v;
        term.options.disableStdin = viewOnly;
        break;
      case 'focus':
        if (!viewOnly) term.focus();
        break;
      case 'paste':
        if (!viewOnly && typeof m.s === 'string') term.paste(m.s);
        break;
      case 'copyScreen':
        send({ t: 'copy', s: term.hasSelection() ? term.getSelection() : screenText() });
        break;
    }
  };
}

// ---- touch scrolling (as in the web client: web/js/app.mjs touchScroll) ----
// A vertical swipe scrolls the scrollback, with momentum; in full-screen
// programs it sends wheel events, which xterm turns into mouse reports or
// arrow keys. Taps and sideways drags are left alone.
(function touchScroll() {
  let x0 = 0, y0 = 0, lastY = null, lastX = 0, lastT = 0, vel = 0, acc = 0, raf = 0, scrolling = false;
  const scrollback = () => term.buffer.active.type === 'normal' && term.modes.mouseTrackingMode === 'none';
  const scroll = (px) => {
    const h = (term.element?.clientHeight || el.clientHeight) / term.rows || 16;
    acc += px;
    const lines = Math.trunc(acc / h);
    if (!lines) return;
    acc -= lines * h;
    if (scrollback()) return term.scrollLines(lines);
    const target = term.element?.querySelector('.xterm-screen') || el;
    for (let i = 0; i < Math.abs(lines); i++) {
      target.dispatchEvent(new WheelEvent('wheel', {
        deltaY: Math.sign(lines), deltaMode: WheelEvent.DOM_DELTA_LINE,
        clientX: lastX, clientY: lastY ?? y0, bubbles: true, cancelable: true,
      }));
    }
  };
  el.addEventListener('touchstart', (e) => {
    cancelAnimationFrame(raf);
    if (e.touches.length !== 1) { lastY = null; return; }
    const t = e.touches[0];
    x0 = lastX = t.clientX;
    y0 = lastY = t.clientY;
    lastT = e.timeStamp;
    vel = acc = 0;
    scrolling = false;
  }, { passive: true });
  el.addEventListener('touchmove', (e) => {
    if (lastY === null || e.touches.length !== 1) return;
    const t = e.touches[0];
    if (!scrolling) {
      const dy = Math.abs(t.clientY - y0);
      if (dy < 8 || dy < Math.abs(t.clientX - x0)) return;
      scrolling = true;
    }
    e.preventDefault();
    const dy = t.clientY - lastY;
    vel = 0.8 * (dy / Math.max(1, e.timeStamp - lastT)) + 0.2 * vel;
    lastX = t.clientX;
    lastY = t.clientY;
    lastT = e.timeStamp;
    scroll(-dy);
  }, { passive: false });
  const end = (e) => {
    const flung = scrolling && e.type === 'touchend' && e.timeStamp - lastT < 100;
    lastY = null;
    scrolling = false;
    if (!flung || !scrollback()) return;
    let v = vel, prev = performance.now();
    const glide = (now) => {
      const dt = now - prev;
      prev = now;
      v *= 0.995 ** dt;
      if (Math.abs(v) < 0.05) return;
      scroll(-v * dt);
      raf = requestAnimationFrame(glide);
    };
    raf = requestAnimationFrame(glide);
  };
  el.addEventListener('touchend', end);
  el.addEventListener('touchcancel', end);
})();

refit();
if (bridge) {
  send({ t: 'ready' });
  send({ t: 'size', cols: term.cols, rows: term.rows });
} else {
  term.write('This page runs inside the setu app.\r\n');
}
