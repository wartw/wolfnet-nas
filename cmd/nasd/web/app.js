import { menuAt, dialog, confirmBox, h, api, act, icon, input, field, check, toast } from './core.js';
import { apps } from './views.js';
import { files } from './files.js';
import { guide } from './guide.js';
import { merge, sender, sortable } from './icons.js';
import { launch, programs } from './programs.js';
import { before, board, kindsFor } from './widgets.js';
import { latest, volsOf } from './feed.js';
import { appURL, remove } from './store.js';
import { look } from './catalog.js';
import { releaseChip } from './release.js';
import { allNews, newsWatch } from './news.js';
import { signedIn, cancelAll, left } from './uploads.js';
import { uploadBar } from './uploadview.js';

const root = document.getElementById('root');
let me = null, host = 'NAS';

async function boot() {
  let r;
  try { r = await api('hello'); } catch (e) { root.replaceChildren(h('div', { class: 'gate' }, h('form', {}, h('h1', {}, '連不上 NAS'), h('p', {}, e.message), h('button', { class: 'btn main' }, '再試一次')))); return; }
  host = r.host; document.title = host; me = r.user; if (me) { me.manage = r.manage; me.files = r.files; me.guide = r.guide; me.desk = r.desk; me.mods = r.mods || []; me.apps = r.apps || []; }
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
let z = 1, passing = 0, area, tabs, bar, ear = null, hearing = false;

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

// ---- the home page ----
const phone = () => matchMedia('(max-width:720px)').matches;
const failed = what => e => toast(what + '沒有存起來：' + e.message, true);
const keepHome = sender(home => api('me/desk', { home }), failed('首頁的圖示')), keepWidgets = sender(widgets => api('me/desk', { widgets }), failed('小工具'));
const HOME = ['files', 'storage', 'shares', 'apps', 'settings'];
let home, wid, drawer = null, shop = [];

// Every program that this person may use and that is there.
const icons = () => [...(me.files ? [files] : []), ...apps.filter(a => !a.mod || me.mods.includes(a.id)).filter(a => me.admin || !a.admin || me.manage.includes(a.area) || a.id === 'vms' && me.vms),
  ...me.apps.map(a => ({ ...look(a.id), ...a, docker: true }))];
const stopped = id => shop.some(x => x.id === id && !x.module && x.installed && !x.running);
const pinned = id => me.desk.home.includes(id);
function pin(id, on) { me.desk.home = on ? [...me.desk.home.filter(x => x !== id), id] : me.desk.home.filter(x => x !== id); keepHome(me.desk.home); place(); }
// Puts the icons that were chosen on the home page.
function place() {
  const l = icons(), said = home.querySelector('.said');
  home.querySelectorAll('.launch:not(.fixed)').forEach(e => e.remove());
  for (const id of me.desk.home) { const a = l.find(x => x.id === id); if (a) said.before(launch(a, () => start(a.id), '拖動換位置（觸控要先按住），按右鍵或長按看選項')); }
  wid.layout();
}
// A program in Docker has its own page; the others open a window here.
function start(id) {
  const a = icons().find(x => x.id === id);
  if (!a) return;
  if (!a.docker) return open(a);
  if (stopped(id)) { toast(a.name + ' 已停止，請先啟動', true); return show('apps', 'mine'); }
  if (!a.port) return show('docker', '自訂 Compose');
  window.open(appURL(a), '_blank', 'noopener');
}
function show(id, page) {
  const a = icons().find(x => x.id === id);
  if (!a) { if (me.admin) show('apps'); return; }
  if (a.docker) return start(id);
  if (page) close(id);
  open(a, page);
}
function iconMenu(id, x, y) {
  const a = icons().find(v => v.id === id), it = shop.find(v => v.id === id && v.installed);
  if (!a) return;
  menuAt(x, y, [['開啟', () => { drawer?.close('open'); start(id); }], pinned(id) ? ['從首頁移除', () => { pin(id, false); drawer?.draw(); toast('已從首頁移除，在「全部程式」裡還找得到'); }] : ['加到首頁', () => { pin(id, true); drawer?.draw(); }],
    me.admin && it && null, me.admin && it && ['解除安裝', () => remove(it), 'bad']].filter(v => v !== false && v !== undefined), a.name);
}
const kinds = () => kindsFor(me, volsOf(latest() || {}).map(v => v.name));
function all(tab, edit) {
  drawer?.close('open');
  if (phone() && !history.state?.drawer) history.pushState({ drawer: true }, '');
  drawer = programs(area, { all: icons, pinned, pin, stopped, menu: iconMenu, open: a => start(a.id), store: me.admin && (() => show('apps')), more: () => shop.filter(x => !x.installed).map(x => ({ ...look(x.id), ...x })), wid, kinds,
    closed: why => { drawer = null; if (!why && history.state?.drawer) { passing++; history.back(); } } }, tab, edit);
  if (me.admin) stock();
}
// What the store knows about each program: whether it runs, and what else there is.
async function stock() { try { shop = await api('store'); drawer?.draw(); } catch { /* the store says why */ } }
// Something was installed or removed, here or by somebody else.
async function refresh() {
  if (!me) return;
  try {
    const r = await api('hello'), was = JSON.stringify([me.mods, me.apps, me.vms, me.files, me.manage, me.desk.home]);
    if (!r.user || !me) return;
    Object.assign(me, r.user, { manage: r.manage, files: r.files, vms: r.vms, mods: r.mods || [], apps: r.apps || [] });
    if (!document.querySelector('.home.sorting')) me.desk.home = r.desk.home;
    if (was === JSON.stringify([me.mods, me.apps, me.vms, me.files, me.manage, me.desk.home])) return;
    const l = icons();
    for (const id of [...wins.keys()]) if (!l.some(a => a.id === id)) close(id);
    place(); drawer?.draw();
  } catch { /* next time */ }
}
document.addEventListener('nas-changed', refresh);
document.addEventListener('job-done', () => { refresh(); if (me?.admin) stock(); });

function desk() {
  tabs = h('div', { class: 'tabs' });
  home = h('div', { class: 'home' });
  drawer = null;
  if (!me.desk.widgets) {
    const w = before(me.name), monitor = me.admin || me.manage.includes('monitor');
    me.desk.widgets = monitor ? [w] : [];
    if (monitor && localStorage.getItem('nas-live:' + me.name)) keepWidgets([w]); // its place in this browser now holds everywhere
  }
  sortable(home, ids => { me.desk.home = merge(me.desk.home, ids); keepHome(me.desk.home); });
  home.append(h('button', { class: 'launch fixed', type: 'button', onclick: () => all() }, h('span', { class: 'tile ghosty' }, icon('grid')), h('span', { class: 'lname' }, '全部程式'))); // after everything that can be sorted
  wid = board(home, { me, kinds, save: keepWidgets, open: id => show(id), gallery: () => all('widgets') });
  home.addEventListener('held', e => iconMenu(e.detail.el.dataset.id, e.detail.x, e.detail.y));
  home.addEventListener('contextmenu', e => {
    if (e.defaultPrevented) return;
    e.preventDefault();
    const el = e.target.closest('.launch'), r = el?.getBoundingClientRect(), x = e.clientX || r?.left || 0, y = e.clientY || r?.bottom || 0;
    if (!el) menuAt(x, y, [['加入小工具', () => all('widgets')], ['加入程式', () => all('apps', true)]]); else if (!el.matches('.fixed')) iconMenu(el.dataset.id, x, y);
  });
  area = h('div', { class: 'area' }, home);
  bar = uploadBar({ go: dir => { close('files'); open(files, dir); }, resized: () => makeRoom() });
  root.replaceChildren(h('div', { class: 'desk' },
    h('div', { class: 'top' }, h('button', { class: 'nasmenu', 'aria-haspopup': 'menu', title: '主選單', onclick: e => { const b = e.currentTarget.getBoundingClientRect(); menuAt(b.left, b.bottom + 4, mainMenu()); } }, h('img', { src: 'icon.svg', alt: '' }), h('b', {}, host)), h('button', { class: 'gridb', title: '全部程式', 'aria-label': '全部程式', onclick: () => drawer ? drawer.close() : all() }, icon('grid')), tabs, bar.chip, me.admin && releaseChip(() => { close('settings'); open(app('settings'), '更新'); }), h('span', { class: 'small' }, me.name)), area, bar.strip));
  place();
  if (me.admin) stock();
  if (!me.desk.told) { const x = h('div', { class: 'hint' }, h('span', {}, '首頁只放常用的。其他都在「全部程式」，可以自己加到首頁。'), h('button', { type: 'button', onclick: () => { me.desk.told = true; x.remove(); api('me/desk', { told: true }).catch(() => {}); } }, '知道了')); area.append(x); }
  newsWatch(home, () => { close('settings'); open(app('settings'), '更新'); });
  signedIn(me.name);
}
const reset = () => confirmBox('首頁恢復預設？', '首頁只留下最常用的圖示和系統總覽。程式和資料都不會改變。', '恢復', () => {
  me.desk.home = me.admin ? [...HOME] : icons().map(a => a.id); keepHome(me.desk.home); place();
  for (const w of [...me.desk.widgets]) wid.drop(w.id);
  if (kinds().some(k => k.id === 'live')) wid.add('live');
  drawer?.draw();
});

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
    ['全部程式', () => all()], ['小工具', () => all('widgets')], ['首頁恢復預設', reset], null,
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
  drawer?.close('open');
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
    if (phone()) history[history.state?.drawer ? 'replaceState' : 'pushState']({ app: a.id }, '');
    a.render(body, { me, arg, guide: () => guide(me), open: show, every: (ms, fn) => w.timers.push(setInterval(() => { if (!el.hidden && !document.hidden) fn('quiet'); }, ms)), alive: () => w.alive });
  }
  front(w);
}
function front(w) { drawer?.close('open'); w.el.hidden = false; w.el.style.display = ''; w.el.style.zIndex = ++z; mark(w); }
// The strip with the uploads takes some room at the bottom. The windows that
// reach into it make way, and go back when it is gone.
function makeRoom() {
  const H = area.clientHeight, room = bar.strip.offsetHeight;
  if (!H || phone()) return;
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
  if (!viaBack && history.state?.app === id) { passing++; history.back(); }
}
addEventListener('popstate', () => {
  if (passing) { passing--; return; } // our own step back, after something was closed
  if (drawer) return drawer.close('back');
  const top = [...wins.values()].sort((a, b) => b.el.style.zIndex - a.el.style.zIndex)[0];
  if (top && phone()) close(top.app.id, true);
});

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
