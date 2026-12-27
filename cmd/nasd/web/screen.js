// The screen of a virtual machine, drawn by noVNC (see novnc/LICENSE.txt).
import RFB from './novnc/core/rfb.js';
import { api, btn, toast } from './core.js';

const id = new URLSearchParams(location.search).get('id') || '', $ = x => document.getElementById(x);
let rfb = null, stop = false, tries = 0;
const say = t => { $('state').textContent = t; };

function connect() {
  say('連線中…');
  rfb = new RFB($('view'), 'wss://' + location.host + '/api/vms/' + encodeURIComponent(id) + '/screen', { wsProtocols: ['binary'] });
  rfb.scaleViewport = true; rfb.background = '#14181c';
  rfb.addEventListener('connect', () => { tries = 0; say(''); rfb.focus(); });
  rfb.addEventListener('disconnect', async () => {
    rfb = null; if (stop) return;
    try { const v = await find(); say(v.state === 'off' ? '虛擬機已關機' : '連線中斷，重新連線中…'); } catch (e) { say(e.message); if (e.status === 401) return; }
    setTimeout(connect, Math.min(1000 * 2 ** tries++, 10000));
  });
}
async function find() {
  const v = (await api('vms')).list.find(v => v.id === id);
  if (!v) throw new Error('找不到這台虛擬機');
  $('name').textContent = document.title = v.name;
  return v;
}

const kb = $('kb'), special = { Enter: 0xff0d, Backspace: 0xff08, Tab: 0xff09, Escape: 0xff1b };
kb.value = ' ';
kb.addEventListener('input', e => {
  if (e.inputType === 'deleteContentBackward') rfb?.sendKey(special.Backspace, 'Backspace');
  else if (!e.isComposing) for (const c of kb.value.slice(1)) { const p = c.codePointAt(0); rfb?.sendKey(c === '\n' ? special.Enter : p < 0x100 ? p : 0x1000000 | p, null); }
  if (!e.isComposing) kb.value = ' ';
});
kb.addEventListener('compositionend', () => { for (const c of kb.value.slice(1)) rfb?.sendKey(0x1000000 | c.codePointAt(0), null); kb.value = ' '; });
kb.addEventListener('keydown', e => { if (special[e.key] && e.key !== 'Backspace' && !e.isComposing) { e.preventDefault(); rfb?.sendKey(special[e.key], e.code); } });

const power = a => async () => { await api('vms/' + id + '/power', { action: a }); toast('已送出'); };
$('tools').append(
  btn('Ctrl+Alt+Del', () => rfb?.sendCtrlAltDel()),
  btn('Esc', () => rfb?.sendKey(special.Escape, 'Escape')),
  btn('鍵盤', () => kb.focus()),
  btn('全螢幕', () => document.fullscreenElement ? document.exitFullscreen() : document.documentElement.requestFullscreen()),
  btn('關機', power('shutdown')));
addEventListener('pagehide', () => { stop = true; rfb?.disconnect(); });
find().then(connect).catch(e => say(e.message));
