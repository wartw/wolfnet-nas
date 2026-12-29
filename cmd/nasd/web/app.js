import { menuAt, dialog, confirmBox, h, api, act, icon, input, field, check, toast } from './core.js';
import { apps } from './views.js';
import { files } from './files.js';
import { guide } from './guide.js';
import { liveCard } from './live.js';
import { dock } from './widget.js';
import { arrange, merge, sender, sortable } from './icons.js';
import { releaseChip } from './release.js';
import { allNews, newsWatch } from './news.js';
import { signedIn, cancelAll, left } from './uploads.js';
import { uploadBar } from './uploadview.js';

const root = document.getElementById('root');
let me = null, host = 'NAS';

async function boot() {
  let r;
  try { r = await api('hello'); } catch (e) { root.replaceChildren(h('div', { class: 'gate' }, h('form', {}, h('h1', {}, '連不上 NAS'), h('p', {}, e.message), h('button', { class: 'btn main' }, '再試一次')))); return; }
  host = r.host; document.title = host; me = r.user; if (me) { me.manage = r.manage; me.files = r.files; me.guide = r.guide; me.icons = r.icons || []; }
  if (r.setup) setup(); else if (!me) login(); else { desk(); ear?.abort(); if (!hearing) { hearing = true; hear().finally(() => { hearing = false; }); } if (me.guide) guide(me); }
}
document.addEventListener('signed-out', () => { if (me) { me = null; wins.clear(); login('登入已過期，請重新登入' + (left() ? '。上傳會在登入後自動接著傳' : '')); } });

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
let z = 1, area, tabs, sorted, bar, ear = null, hearing = false;

// Tells every open window at once when something on the NAS changed.
async function hear() {
  for (let wait = 1000; me;) {
    ear = new AbortController();
    try {
      const r = await fetch('/api/changes', { headers: { 'X-NAS': '1' }, signal: ear.signal });
      if (r.status === 401) { document.dispatchEvent(new Event('signed-out')); return; }
      if (!r.ok) throw new Error();
      for (const rd = r.body.getReader(), dec = new TextDecoder(); ;) {
        const { done, value } = await rd.read();
        if (done) break;
        wait = 1000;
        if (dec.decode(value).includes('changed')) document.dispatchEvent(new Event('nas-changed'));
      }
    } catch { /* again below */ }
    await new Promise(x => setTimeout(x, wait));
    wait = Math.min(wait * 2, 15000);
  }
}

const icons = () => [...(me.files ? [files] : []), ...apps].filter(a => me.admin || !a.admin || me.manage.includes(a.area) || a.id === 'vms' && me.vms);
const keepOrder = sender(ids => api('me/icons', { icons: ids }), e => toast('圖示的順序沒有存起來：' + e.message, true));

function desk() {
  tabs = h('div', { class: 'tabs' });
  const home = h('div', { class: 'home' }, arrange(icons(), me.icons).map(a =>
    h('button', { class: 'launch', 'data-id': a.id, title: '拖動可以換位置（觸控要先按住），或按 Shift 加方向鍵', onclick: () => open(a) }, h('span', { class: 'tile', style: 'background:' + a.color }, icon(a.icon)), a.name)));
  if (me.admin || me.manage.includes('monitor')) home.prepend(dock(liveCard(() => open(app('monitor'))), home, me.name));
  sorted = sortable(home, ids => { me.icons = merge(me.icons, ids); keepOrder(me.icons); });
  area = h('div', { class: 'area' }, home);
  bar = uploadBar({ go: dir => { close('files'); open(files, dir); }, resized: () => makeRoom() });
  root.replaceChildren(h('div', { class: 'desk' },
    h('div', { class: 'top' }, h('button', { class: 'nasmenu', 'aria-haspopup': 'menu', title: '主選單', onclick: e => { const b = e.currentTarget.getBoundingClientRect(); menuAt(b.left, b.bottom + 4, mainMenu()); } }, h('img', { src: 'icon.svg', alt: '' }), h('b', {}, host)), tabs, bar.chip, me.admin && releaseChip(() => { close('settings'); open(app('settings'), '更新'); }), h('span', { class: 'small' }, me.name)), area, bar.strip));
  newsWatch(home, () => { close('settings'); open(app('settings'), '更新'); });
  signedIn(me.name);
}

const app = id => apps.find(a => a.id === id);
const logout = async () => {
  if (left() && !await confirmBox('登出會停止上傳', '還有 ' + left().toLocaleString() + ' 個檔案沒有傳完。大檔案已經傳好的部分會保留 7 天，再選一次同一個檔案就會接著傳。', '停止並登出', () => true)) return;
  cancelAll(true); await api('logout', {}); location.reload();
};
// Everything about the NAS as a whole, behind its name at the top left.
function mainMenu() {
  const to = page => () => { close('settings'); open(app('settings'), page); };
  const cut = left() ? '還有 ' + left().toLocaleString() + ' 個檔案正在上傳，會停止。' : '';
  return [
    bar.entry(), null,
    me.admin && ['關於這台 NAS', about], me.admin && ['設定引導', () => guide(me)], null,
    ['我的帳號', to('我的帳號')], me.admin && ['設定', () => open(app('settings'))], me.admin && ['檢查更新', to('更新')], ['版本更新說明', allNews], me.admin && ['定時開關機', () => open(app('power'))], null,
    me.icons.length > 0 && ['桌面圖示恢復預設順序', () => { me.icons = []; sorted(icons().map(a => a.id)); keepOrder([]); }], null,
    wins.size > 0 && ['縮小所有視窗', () => { for (const w of wins.values()) { w.el.hidden = true; w.el.style.display = 'none'; } mark(); }], wins.size > 0 && ['關閉所有視窗', () => [...wins.keys()].forEach(id => close(id, true))], null,
    me.admin && ['重新開機', () => confirmBox('重新開機？', cut + '所有連線會中斷幾分鐘，執行中的虛擬機和應用程式也會重新啟動。', '重新開機', async () => { await api('power', { action: 'reboot' }); away('NAS 正在重新開機', true); })],
    me.admin && ['關機', () => confirmBox('關機？', cut + '關機後要到 NAS 旁按電源鍵才能再開啟。', '關機', async () => { await api('power', { action: 'poweroff' }); away('NAS 正在關機'); }), 'bad'],
    ['登出', logout],
  ];
}
async function about() {
  const o = await api('overview'), row = (a, b) => h('tr', {}, h('td', { class: 'dim' }, a), h('td', { class: 'break' }, b));
  return dialog('關於這台 NAS', h('table', {}, h('tbody', {}, row('名稱', o.host), row('版本', 'NAS ' + o.version), row('作業系統', o.os), row('核心', o.kernel), row('處理器', o.cpu + '，' + o.cores + ' 核心'), row('記憶體', (o.memTotal / 2 ** 30).toFixed(1) + ' GB'), o.net.filter(n => n.up).map(n => row('網路 ' + n.name, n.ips.join('，'))))));
}
// Covers the page while the NAS is away, and comes back with it.
async function away(text, back) {
  cancelAll(true);
  me = null; ear?.abort();
  root.replaceChildren(h('div', { class: 'gate' }, h('form', {}, h('h1', {}, text), h('p', { class: 'dim' }, back ? '好了會自動回到登入畫面，通常要 2 到 5 分鐘。' : '電源燈熄滅後就完成了，可以關閉這個網頁。'))));
  if (!back) return;
  await new Promise(r => setTimeout(r, 20000));
  for (;;) { try { const r = await fetch('/api/hello', { cache: 'no-store', signal: AbortSignal.timeout(5000) }); if (r.ok) return location.reload(); } catch { /* still away */ } await new Promise(r => setTimeout(r, 4000)); }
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
    a.render(body, { me, arg, guide: () => guide(me), open: (id, page) => { if (page) close(id); open(app(id), page); }, every: (ms, fn) => w.timers.push(setInterval(() => { if (!el.hidden && !document.hidden) fn('quiet'); }, ms)), alive: () => w.alive });
  }
  front(w);
}
function front(w) { w.el.hidden = false; w.el.style.display = ''; w.el.style.zIndex = ++z; mark(w); }
// The strip with the uploads takes some room at the bottom. The windows that
// reach into it make way, and go back when it is gone.
function makeRoom() {
  const H = area.clientHeight, room = bar.strip.offsetHeight;
  if (!H || matchMedia('(max-width:720px)').matches) return;
  for (const w of wins.values()) {
    const s = w.el.style, top = parseFloat(s.top), height = parseFloat(s.height);
    if (!room) { if (w.was && s.top === w.now[0] && s.height === w.now[1]) [s.top, s.height] = w.was; w.was = null; continue; }
    if (w.was || top + height <= H || top + height > H + room) continue; // fits, or was moved out on purpose
    w.was = [s.top, s.height];
    const t = Math.max(0, H - height - 6);
    s.top = t + 'px'; s.height = Math.min(height, H - t) + 'px';
    w.now = [s.top, s.height];
  }
}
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
