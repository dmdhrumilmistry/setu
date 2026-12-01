// The phone apps' bridge to the web client's desktop viewer. The native core
// (mobile/setukit) holds the connection; this page only draws and takes input.
// Messages over setuBridge (Android: WebViewCompat.addWebMessageListener,
// iOS: a WKScriptMessageHandler), all JSON strings unless noted:
//   app -> page: start {control, os, audio}, ctl {m: control frame JSON},
//                scr {d: base64} / snd {d: base64} (or an ArrayBuffer whose
//                first byte is 1 for screen, 2 for sound), notice {msg},
//                ended {msg}, reconnected
//   page -> app: ready, ctl {m: control frame JSON for the host}
import { createDesktop, toast } from '../js/desktop.mjs';

const bridge = globalThis.setuBridge;
const send = (m) => bridge && bridge.postMessage(JSON.stringify(m));
let desk = null;
let early = []; // screen updates before "start"

const bytes = (b64) => {
  const s = atob(b64);
  const out = new Uint8Array(s.length);
  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i);
  return out.buffer;
};

function screen(buf) {
  if (desk) desk.frame(buf);
  else early.push(buf);
}

function receive(data) {
  if (data instanceof ArrayBuffer) {
    const tag = new Uint8Array(data, 0, 1)[0];
    const body = data.slice(1);
    if (tag === 1) screen(body);
    else if (tag === 2) desk?.audio(body);
    return;
  }
  let m;
  try { m = JSON.parse(data); } catch { return; }
  switch (m.t) {
    case 'start':
      if (!desk) {
        desk = createDesktop({
          send: (c) => send({ t: 'ctl', m: JSON.stringify(c) }),
          control: !!m.control,
          hostOS: m.os,
          upload: null,
          audio: !!m.audio,
        });
        for (const b of early) desk.frame(b);
        early = [];
      }
      break;
    case 'ctl': {
      let c;
      try { c = JSON.parse(m.m); } catch { return; }
      if (c.t === 'screen') desk?.onScreen(c);
      else if (c.t === 'clipboard') desk?.onClipboard(c);
      else if (c.t === 'audio') desk?.onAudio(c);
      break;
    }
    case 'scr': screen(bytes(m.d)); break;
    case 'snd': desk?.audio(bytes(m.d)); break;
    case 'notice': if (desk) desk.notice(m.msg); else toast(m.msg); break;
    case 'ended': desk?.ended(m.msg); break;
    case 'reconnected': desk?.reconnected(); break;
  }
}

if (bridge) {
  bridge.onmessage = (e) => receive(e.data);
  send({ t: 'ready' });
} else {
  document.body.textContent = 'This page runs inside the setu app.';
}
