import { h, api, act, icon, input, field, check, toast } from './core.js';
import { apps } from './views.js';
import { files } from './files.js';

const root = document.getElementById('root');
let me = null, host = 'NAS';

async function boot() {
  let r;
  try { r = await api('hello'); } catch (e) { root.replaceChildren(h('div', { class: 'gate' }, h('form', {}, h('h1', {}, '連不上 NAS'), h('p', {}, e.message), h('button', { class: 'btn main' }, '再試一次')))); return; }
  host = r.host; document.title = host; me = r.user; if (me) { me.manage = r.manage; me.files = r.files; }
  if (r.setup) setup(); else if (!me) login(); else desk();
}
document.addEventListener('signed-out', () => { if (me) { me = null; wins.clear(); login('登入已過期，請重新登入'); } });

function gate(title, text, fields, label, submit) {
  const b = h('button', { class: 'btn main' }, label);
  const f = h('form', { onsubmit: async e => { e.preventDefault(); b.disabled = true; try { await submit(f); } catch (x) { toast(x.message, true); } b.disabled = false; } },
    h('img', { src: 'icon.svg', alt: '' }), h('h1', {}, title), text && h('p', { class: 'dim' }, text), fields, b);
  root.replaceChildren(h('div', { class: 'gate' }, f));
  f.querySelector('input')?.focus();
}

function setup() {
  gate('歡迎使用 ' + host, '先建立管理員帳號。', [
    field('帳號', input('name', '', { required: true, autocomplete: 'username', autocapitalize: 'off', pattern: '[a-z][a-z0-9_\\-]*' }), '小寫英文開頭，例如 amy。不能用 root 等系統名稱'),
    field('密碼', input('password', '', { type: 'password', required: true, minlength: 8, autocomplete: 'new-password' }), '至少 8 個字元'),
    field('再輸入一次密碼', input('again', '', { type: 'password', required: true, autocomplete: 'new-password' })),
    check('root', '鎖定 root（建議）。任何人都不能再登入這台主機的 Ubuntu，只有 NAS 系統能用 root。鎖定後要重新安裝系統才能解除', true),
  ], '建立', async f => {
    if (f.password.value !== f.again.value) throw new Error('兩次輸入的密碼不同');
    await api('setup', { name: f.name.value, password: f.password.value, rootLock: f.root.checked });
    boot();
  });
}

function login(text) {
  const code = field('兩步驟驗證碼', input('code', '', { inputmode: 'numeric', autocomplete: 'one-time-code', maxlength: 6 }));
  code.hidden = true;
  gate('登入 ' + host, text, [
    field('帳號', input('name', '', { required: true, autocomplete: 'username', autocapitalize: 'off' })),
    field('密碼', input('password', '', { type: 'password', required: true, autocomplete: 'current-password' })), code,
  ], '登入', async f => {
    const r = await api('login', { name: f.name.value, password: f.password.value, code: f.code.value.trim() });
    if (r.needCode) { code.hidden = false; f.code.required = true; f.code.focus(); return; }
    boot();
  });
}

// ---- windows ----
const wins = new Map();
let z = 1, area, tabs;

function desk() {
  tabs = h('div', { class: 'tabs' });
  const list = [...(me.files ? [files] : []), ...apps].filter(a => me.admin || !a.admin || me.manage.includes(a.area) || a.id === 'vms' && me.vms);
  area = h('div', { class: 'area' }, h('div', { class: 'home' }, list.map(a =>
    h('button', { class: 'launch', onclick: () => open(a) }, h('span', { class: 'tile', style: 'background:' + a.color }, icon(a.icon)), a.name))));
  root.replaceChildren(h('div', { class: 'desk' },
    h('div', { class: 'top' }, h('b', {}, host), tabs, h('span', { class: 'small' }, me.name),
      h('button', { onclick: act(async () => { await api('logout', {}); location.reload(); }) }, '登出')), area));
}

export function open(a, arg) {
  let w = wins.get(a.id);
  if (!w) {
    const body = h('div', { class: 'body' });
    const el = h('section', { class: 'win', 'aria-label': a.name });
    const n = wins.size % 6, W = area.clientWidth, H = area.clientHeight;
    const width = Math.min(a.width || 900, W - 40), height = Math.min(660, H - 30);
    Object.assign(el.style, { width: width + 'px', height: height + 'px', left: Math.max(8, (W - width) / 2 + (n - 1) * 26) + 'px', top: Math.max(6, (H - height) / 3 + n * 14) + 'px' });
    w = { el, body, app: a, timers: [], alive: true };
    const bar = h('div', { class: 'bar' }, h('button', { class: 'back', 'aria-label': '返回', onclick: () => close(a.id) }, '‹'), h('h2', {}, a.name),
      h('button', { class: 'm', 'aria-label': '縮小', onclick: () => { el.hidden = true; el.style.display = 'none'; mark(); } }, '–'),
      h('button', { class: 'x', 'aria-label': '關閉', onclick: () => close(a.id) }, '×'));
    drag(bar, el);
    el.append(bar, body);
    el.addEventListener('pointerdown', () => front(w), true);
    area.append(el);
    w.tab = h('button', { onclick: () => front(w) }, a.name);
    tabs.append(w.tab);
    wins.set(a.id, w);
    if (matchMedia('(max-width:720px)').matches) history.pushState({ app: a.id }, '');
    a.render(body, { me, arg, open: id => open(apps.find(x => x.id === id)), every: (ms, fn) => w.timers.push(setInterval(() => { if (!el.hidden && !document.hidden) fn(); }, ms)), alive: () => w.alive });
  }
  front(w);
}
function front(w) { w.el.hidden = false; w.el.style.display = ''; w.el.style.zIndex = ++z; mark(w); }
function mark(on) { for (const w of wins.values()) w.tab.classList.toggle('on', w === on); }
function close(id, viaBack) {
  const w = wins.get(id); if (!w) return;
  w.alive = false; w.timers.forEach(clearInterval); w.el.remove(); w.tab.remove(); wins.delete(id);
  if (!viaBack && history.state?.app === id) history.back();
}
addEventListener('popstate', () => { const top = [...wins.values()].sort((a, b) => b.el.style.zIndex - a.el.style.zIndex)[0]; if (top && matchMedia('(max-width:720px)').matches) close(top.app.id, true); });

function drag(bar, el) {
  bar.addEventListener('pointerdown', e => {
    if (e.target.closest('button') || matchMedia('(max-width:720px)').matches) return;
    const x = e.clientX - el.offsetLeft, y = e.clientY - el.offsetTop;
    bar.setPointerCapture(e.pointerId);
    const mv = m => { el.style.left = Math.min(area.clientWidth - 80, Math.max(80 - el.offsetWidth, m.clientX - x)) + 'px'; el.style.top = Math.min(area.clientHeight - 40, Math.max(0, m.clientY - y)) + 'px'; };
    bar.addEventListener('pointermove', mv);
    bar.addEventListener('pointerup', () => bar.removeEventListener('pointermove', mv), { once: true });
  });
}
boot();
