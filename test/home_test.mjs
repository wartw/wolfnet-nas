// The home page, the page with all programs, the widgets, the store and the
// drives in the cloud, in a made-up browser with a made-up NAS behind it.
// Needs jsdom: npm i jsdom && node test/home_test.mjs [width]
import { JSDOM } from 'jsdom';
import fs from 'fs';
import path from 'path';
import { pathToFileURL } from 'url';

const dir = path.resolve(import.meta.dirname, '../cmd/nasd/web') + '/', W = +process.argv[2] || 1200, small = W <= 720;
const dom = new JSDOM(fs.readFileSync(dir + 'index.html', 'utf8').replace(/<script[\s\S]*?<\/script>/g, ''), { url: 'https://nas.test/', pretendToBeVisual: true });
const w = dom.window, errs = [];
w.addEventListener('error', e => errs.push(e.message)); process.on('uncaughtException', e => errs.push(e.stack)); process.on('unhandledRejection', e => errs.push(String(e?.stack || e)));
w.matchMedia = q => ({ matches: q.includes('max-width:720') ? small : false, addEventListener() {} });
Object.defineProperty(w.HTMLElement.prototype, 'clientWidth', { get() { return W; } });
Object.defineProperty(w.HTMLElement.prototype, 'clientHeight', { get() { return 700; } });
Object.defineProperty(w.HTMLElement.prototype, 'offsetParent', { get() { return this.parentNode; } });
w.HTMLElement.prototype.scrollIntoView = () => {};
w.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
w.HTMLDialogElement.prototype.close = function () { if (!this.open) return; this.open = false; this.dispatchEvent(new w.Event('close')); };
w.HTMLCanvasElement.prototype.getContext = () => new Proxy({}, { get: () => () => {}, set: () => true });
for (const k of ['document', 'localStorage', 'location', 'history', 'Event', 'CustomEvent', 'HTMLElement', 'FormData', 'Element', 'Node', 'getComputedStyle', 'requestAnimationFrame', 'matchMedia', 'getSelection'])
  Object.defineProperty(globalThis, k, { value: typeof w[k] === 'function' && /^[a-z]/.test(k) ? w[k].bind(w) : w[k], configurable: true, writable: true });
Object.assign(globalThis, { window: w, innerWidth: W, innerHeight: 800, devicePixelRatio: 1, ResizeObserver: class { observe() {} disconnect() {} } });
for (const k of ['addEventListener', 'removeEventListener', 'dispatchEvent']) globalThis[k] = w[k].bind(w);
const opened = []; w.open = u => { opened.push(u); }; globalThis.open = w.open;

// ---- the made-up NAS ----
const sent = [];
const nas = {
  me: { name: 'amy', admin: true, groups: [] }, manage: [], vms: false, mods: ['s3', 'docker'], apps: [{ id: 'jellyfin', name: 'Jellyfin', port: 8096, scheme: 'http' }],
  desk: { home: ['files', 'storage', 'shares', 'apps', 'settings'], widgets: null, told: false },
  remotes: [{ id: 'r1', type: 's3', name: 'R2', params: { provider: 'Cloudflare' } }, { id: 'r2', type: 'drive', name: '我的 Google', params: { client_id: '123456-abc.apps.googleusercontent.com' }, account: 'amy@example.com' }],
  clouds: [{ id: 'c1', remote: 'r2', path: '', share: 'data', name: 'Google', cache: 10, ro: false, up: false, login: true, waiting: 0, error: '' }], jobs: [], gone: ['r2'], room: { state: 'none' },
};
const names = { s3: 'S3 伺服器', san: '區塊儲存', vms: '虛擬機', docker: 'Docker 容器', fns: '無伺服器', tail: 'Tailscale' };
const storeList = () => [...Object.entries(names).map(([id, name]) => ({ id, name, desc: '', like: '', module: true, installed: nas.mods.includes(id), running: true, local: id !== 'vms', mb: id === 'vms' ? 500 : 0, kept: id === 'san' ? 'yes' : '' })),
  ...['jellyfin', 'immich'].map(id => ({ id, name: id === 'immich' ? 'Immich' : 'Jellyfin', desc: '說明', like: '', port: 2283, module: false, installed: nas.apps.some(a => a.id === id), running: false, need: ['photos'], mb: 900 }))];
const answers = {
  'GET hello': () => ({ host: 'nas', setup: false, user: nas.me, manage: nas.manage, files: true, vms: nas.vms, guide: false, mods: nas.mods, apps: nas.me.admin ? nas.apps : undefined, desk: nas.desk }),
  'POST me/desk': b => { for (const k of ['home', 'widgets']) if (b[k]) nas.desk[k] = b[k]; nas.desk.told ||= !!b.told; return { ok: true }; },
  'GET me/news': () => ({ version: 'dev', notes: [], next: null }), 'GET updates': () => ({ versions: {} }), 'GET updates/release': () => ({}), 'GET release': () => ({}),
  'GET store': storeList, 'GET jobs': () => nas.jobs, 'GET volumes': () => [{ name: 'volume1', size: 4e12, used: 1e12, avail: 3e12, level: 'raid1', levelName: 'RAID 1', fs: 'btrfs', members: [], actions: [], detail: '', progress: -1, health: 'healthy' }, ...(nas.more || [])],
  'GET shares': () => [{ name: 'data' }], 'GET disks': () => nas.disks || [], 'GET levels': () => [], 'GET sysdisk': () => ({ kind: '', disks: [], data: nas.room }), 'GET foreign': () => [],
  'GET tasks': () => [{ id: 't', type: 'backup', enabled: true, name: '照片', lastRun: '2026-12-29T03:00:00Z', lastOK: false, lastMsg: '', schedule: { every: 'daily', hour: 3, min: 0 } }],
  'GET events': () => [{ t: new Date().toISOString(), level: 'warn', msg: '測試事件' }],
  'GET clouds': () => nas.clouds, 'GET remotes': () => ({ remotes: nas.remotes, types: [{ id: 's3', name: 'S3', fields: [] }, { id: 'drive', name: 'Google 雲端硬碟', fields: [] }, { id: 'onedrive', name: 'OneDrive', fields: [] }], providers: [{ id: 'Other', name: '其他' }], presets: [{ id: 'r2', name: 'Cloudflare R2', key: 'account', label: '帳號 ID', areas: [{ id: '', name: '自動' }] }], s3: { r1: { preset: 'other' } }, gone: nas.gone }),
  'POST remotes/login': b => ({ id: 'L1', url: 'https://login.example/' + b.type }), 'POST remotes/login/finish': b => { if (!b.answer.includes('code=')) throw new Error('網址不完整'); const id = b.name ? 'r2' : 'r3'; if (id === 'r3') nas.remotes.push({ id, type: 'onedrive', name: 'OneDrive', params: {} }); nas.gone = []; for (const c of nas.clouds) c.login = false; return { id }; },
  'POST clouds': b => { nas.clouds.push({ id: 'c2', up: true, waiting: 0, error: '', ...b }); return { ok: true }; },
  'GET san': () => ({ conf: {}, net: [], fc: [], sessions: {} }), 'GET s3': () => ({ conf: { keys: [], port: 9000 }, buckets: [], used: [], running: true }), 'GET users': () => [{ name: 'amy' }],
};
const finish = (title, f) => { const j = { id: 'j' + nas.jobs.length, title, state: 'running', log: '下載中', pct: 40, start: new Date().toISOString() }; nas.jobs.push(j); setTimeout(() => { f(); j.state = 'done'; }, 300); return j; };
globalThis.fetch = w.fetch = async (url, o = {}) => {
  const [p] = String(url).replace(/^\/?api\//, '').split('?'), m = o.method || 'GET', b = o.body ? JSON.parse(o.body) : undefined;
  if (p === 'live') { let t = 1e6, stop; const e = new TextEncoder(); streams++; return new Response(new ReadableStream({ start(c) { stop = setInterval(() => { t += 250; c.enqueue(e.encode(JSON.stringify({ t, cpu: 12.5, mem: 4e9, of: 16e9, swap: 1e9, swapOf: 4e9, rx: 1e6, tx: 2e6, r: 3e6, w: 4e6, temp: 41, cores: [5, 50], units: [{ id: 'volume1', n: 'volume1', k: 'volume', r: 5e6, w: 6e6, u: 1e12, s: 4e12 }, { id: 'system', n: '系統碟', k: 'system', r: 0, w: 0, u: 1, s: 2 }] }) + '\n')); }, 50); o.signal?.addEventListener('abort', () => { clearInterval(stop); streams--; try { c.error(new Error('abort')); } catch {} }); } }), { status: 200 }); }
  if (p === 'changes') return new Response(new ReadableStream({}), { status: 200 });
  if (m !== 'GET') sent.push([m + ' ' + p, b]);
  const k = m + ' ' + p, x = /^store\/(\w+)\/(\w+)$/.exec(p);
  try {
    let r;
    if (x?.[2] === 'removal') r = { data: '設定', keeps: '', warn: '', block: x[1] === 'docker' ? 'Jellyfin 要用到 Docker 容器，請先解除安裝這些應用。' : '' };
    else if (x?.[2] === 'install') r = finish('安裝 ' + x[1], () => { if (names[x[1]]) nas.mods.push(x[1]); else nas.apps.push({ id: x[1], name: x[1], port: 2283, scheme: 'http' }); if (b.pin) nas.desk.home = [...nas.desk.home, x[1]]; });
    else if (x?.[2] === 'remove') r = finish('解除安裝 ' + x[1], () => { nas.mods = nas.mods.filter(v => v !== x[1]); nas.apps = nas.apps.filter(v => v.id !== x[1]); nas.desk.home = nas.desk.home.filter(v => v !== x[1]); });
    else if (/^remotes\/\w+\/ls$/.test(p)) r = [{ Name: '照片', IsDir: true }];
    else if (answers[k]) r = answers[k](b);
    else { missing.add(k); r = {}; }
    return new Response(JSON.stringify(r), { status: 200, headers: { 'Content-Type': 'application/json' } });
  } catch (e) { return new Response(JSON.stringify({ error: e.message }), { status: 400, headers: { 'Content-Type': 'application/json' } }); }
};
let streams = 0; const missing = new Set();

// ---- helpers ----
let n = 0, bad = 0;
const $ = (s, el = document) => el.querySelector(s), $$ = (s, el = document) => [...el.querySelectorAll(s)];
const ok = (v, what) => { n++; if (!v) { bad++; console.log('FAILED: ' + what); } };
const wait = ms => new Promise(r => setTimeout(r, ms));
const by = (t, el = document, sel = 'button,a') => $$(sel, el).find(b => b.textContent.trim() === t);
const press = async (b, what = '') => { if (!b) { ok(false, 'nothing to press: ' + what + new Error().stack.split('\n')[2]); return; } b.click(); await wait(60); };
const dlg = () => $$('dialog').at(-1);
// jsdom has no named fields on a form.
const submit = async (set = {}) => { const f = $('form', dlg()); for (const e of $$('[name]', f)) if (!(e.name in f)) Object.defineProperty(f, e.name, { value: e, configurable: true }); for (const [k, v] of Object.entries(set)) { const e = $('[name="' + k + '"]', f); if (typeof v === 'boolean') { e.checked = v; } else e.value = v; e.dispatchEvent(new w.Event('input', { bubbles: true })); } f.dispatchEvent(new w.Event('submit', { cancelable: true, bubbles: true })); await wait(80); };
const homeIcons = () => $$('.home>.launch:not(.fixed)').map(e => e.dataset.id);
const popup = t => by(t, $('.pop'));
setTimeout(() => { console.log('TOO LONG', errs.join('\n').slice(0, 2000)); process.exit(1); }, 40000);

localStorage.setItem('nas-live:amy', JSON.stringify({ x: 264, y: 148, w: 700, h: 230 }));
await import(pathToFileURL(dir + 'app.js'));
await wait(300);

// home
ok(homeIcons().join() === 'files,storage,shares,apps,settings', 'the home page is not clean: ' + homeIcons());
ok($('.home>.fixed')?.textContent === '全部程式', 'no way to all programs');
ok($$('.home>.wid').length === 1, 'the monitor of before is gone');
ok(JSON.stringify(nas.desk.widgets) === '[{"id":"live","x":2,"y":1,"w":6,"h":2,"p":0}]', 'its place is lost: ' + JSON.stringify(nas.desk.widgets));
ok($('.home>.wid').textContent.includes("12.5%"), 'no live numbers: ' + $('.home>.wid').textContent);
ok(!!$('.hint'), 'no hint'); await press(by('知道了', $('.hint'))); ok(nas.desk.told && !$('.hint'), 'the hint stays');

// all programs
await press($('.home>.fixed'));
let ids = $$('.drawer .launch').map(e => e.dataset.id);
ok(['files', 'storage', 'backup', 'power', 's3', 'docker', 'jellyfin'].every(x => ids.includes(x)), 'missing: ' + ids);
ok(!ids.includes('san') && !ids.includes('vms') && !ids.includes('fns') && !ids.includes('tail'), 'shows what is not installed: ' + ids);
ok($('.drawer [data-id=jellyfin]').classList.contains('off'), 'a stopped program looks as if it ran');
await press(by('編輯首頁')); await press($('.drawer [data-id=backup]')); await press($('.drawer [data-id=shares]'));
ok(homeIcons().join() === 'files,storage,apps,settings,backup' && nas.desk.home.join() === homeIcons().join(), 'editing the home page: ' + homeIcons() + ' / ' + nas.desk.home);
await press(by('完成'));
const find = $('.drawer input[type=search]'); find.value = '虛擬'; find.dispatchEvent(new w.Event('input')); await wait(30);
ok($('.drawer').textContent.includes('商店裡還有：') && $('.drawer').textContent.includes('虛擬機'), 'the search does not point to the store');
find.value = ''; find.dispatchEvent(new w.Event('input'));

// widgets
await press(by('小工具', $('.drawer'))); await wait(120);
const kinds = $$('.gal-c').map(e => e.dataset.id);
ok(['live', 'cpu', 'ram', 'net', 'vol:volume1', 'space', 'backup', 'events'].every(k => kinds.includes(k)), 'widgets: ' + kinds);
for (const k of kinds.filter(k => k !== 'live')) { const s = $('.gal-c[data-id="' + k + '"] .sw'); s.checked = true; s.dispatchEvent(new w.Event('change')); await wait(20); }
ok($$('.home>.wid').length === kinds.length && nas.desk.widgets.length === kinds.length, 'not all switched on');
ok(streams === 1, 'more than one live connection: ' + streams);
await wait(700);
const t = $('.home').textContent;
for (const x of ['SWAP', '系統碟', '1.0 GB', 'volume1', '失敗', '測試事件', '剩 ']) ok(t.includes(x), 'a widget does not show ' + x);
if (!small) { const c = $$('.home>.wid,.home>.launch').map(e => e.style.gridArea); ok(new Set(c).size === c.length, 'two things in one cell: ' + c); }
const cpu = $('.gal-c[data-id=cpu] .sw'); cpu.checked = false; cpu.dispatchEvent(new w.Event('change')); await wait(40);
ok(!nas.desk.widgets.some(x => x.id === 'cpu'), 'cannot be switched off');
await press($('.drawer .dbtn[aria-label=關閉]')); ok(!$('.drawer'), 'the page with all programs stays');
const net = $$('.home>.wid').find(e => e.getAttribute('aria-label').startsWith('網路'));
if (!small) { const x0 = nas.desk.widgets.find(v => v.id === 'net').x; net.dispatchEvent(new w.KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true })); net.dispatchEvent(new w.KeyboardEvent('keydown', { key: 'ArrowRight', shiftKey: true, bubbles: true })); await wait(50); const v = nas.desk.widgets.find(v => v.id === 'net'); ok(v.x === x0 + 1 && v.w === 3 && nas.desk.widgets[0].id === 'net', 'moving with the keyboard: ' + JSON.stringify(v)); }
await press($('.wid-more', net)); ok(!!popup('從首頁移除'), 'no menu'); await press(popup('從首頁移除')); ok(!nas.desk.widgets.some(x => x.id === 'net'), 'menu does not remove');

// an icon's menu
$('.home [data-id=backup]').dispatchEvent(new w.MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: 5, clientY: 5 }));
await press(popup('從首頁移除')); ok(!nas.desk.home.includes('backup'), 'the icon stays');

// the store
await press($('.home [data-id=apps]')); await wait(150);
const win = () => $$('.win').at(-1);
ok($$('.app', win()).length === 8, 'store: ' + $$('.app', win()).length);
await press(by('儲存服務', win())); ok($$('.app', win()).map(e => e.dataset.id).join() === 's3,san', 'category'); await press(by('全部', win()));
await press(by('安裝', $('.app[data-id=san]', win()))); ok(dlg().textContent.includes('保留了資料') && dlg().textContent.includes('不用下載'), 'install: ' + dlg().textContent);
await submit({ pin: true }); ok(sent.at(-1)[0] === 'POST store/san/install' && sent.at(-1)[1].pin === true, 'install not sent');
await wait(3000);
ok(homeIcons().includes('san'), 'the installed module has no icon: ' + homeIcons());
await press(by('安裝', $('.app[data-id=immich]', win()))); await wait(100); await submit({ port: '2283' });
ok(sent.at(-1)[0] === 'POST store/immich/install' && sent.at(-1)[1].shares.photos === 'data' && sent.at(-1)[1].volume === 'volume1', 'app: ' + JSON.stringify(sent.at(-1)));
await wait(2500);
await press($('.home [data-id=san]')); ok($$('.win h2').some(e => e.textContent === '區塊儲存'), 'the module does not open');
await press($$('.win .back').at(-1)); await wait(50);
if (small) { await press($('.home [data-id=apps]')); await wait(150); }
await press($$('.menu button', win()).find(b => b.textContent.startsWith('已安裝')));
await press(by('解除安裝', $('.app[data-id=docker]', win()))); ok(dlg().textContent.includes('還不能'), 'docker can go while Jellyfin needs it'); await press(by('關閉', dlg()));
await press(by('解除安裝', $('.app[data-id=san]', win())));
await submit({ wipe: true, w: '錯的' }); ok(!sent.at(-1)[0].includes('remove'), 'wiped without the name');
await submit({ wipe: false }); ok(sent.at(-1)[0] === 'POST store/san/remove' && sent.at(-1)[1].wipe === false, 'remove: ' + JSON.stringify(sent.at(-1)));
await wait(3000); ok(!homeIcons().includes('san') && !nas.mods.includes('san'), 'the icon stays after removal');
await press($$('.win .back').at(-1));

// a program in Docker opens its own page; a stopped one says so
await press($('.top .gridb')); await wait(80); $('.drawer [data-id=jellyfin]').click(); await wait(80);
ok(opened.length === 0 && $('#toasts').textContent.includes('已停止'), 'opened a stopped program');
while ($('.win')) { $$('.win .back').at(-1).click(); await wait(30); }

// drives in the cloud
await press($('.home [data-id=storage]')); await wait(250);
ok(win().textContent.includes('雲端硬碟和外部 S3') && win().textContent.includes('要重新登入') && win().textContent.includes('R2'), 'clouds: ' + win().textContent.slice(0, 300));
await press(by('重新登入', win())); await wait(80);
ok(sent.at(-1)[1].remote === 'r2' && by('登入 Google 雲端硬碟', dlg())?.href === 'https://login.example/drive', 'sign in again');
await submit({ back: 'http://127.0.0.1:53682/?state=x' }); ok(!!dlg() && $('#toasts').textContent.includes('網址不完整'), 'a wrong address closes the window');
await submit({ back: 'http://127.0.0.1:53682/?code=x&state=y' }); await wait(150); ok(!dlg() && !win().textContent.includes('要重新登入'), 'still signed out: ' + dlg()?.textContent + win().textContent);
await press(by('連接', win())); ok(['Google 雲端硬碟', 'OneDrive', 'Dropbox', 'Cloudflare R2', '其他（手動填寫）', 'R2'].every(x => by(x, dlg())), 'choices: ' + dlg().textContent);
await press(by('Google 雲端硬碟', dlg())); await wait(80); ok(dlg().textContent.includes('用戶端 ID'), 'Google without its own client'); await press(by('取消', dlg())); await wait(80);
await press(by('連接', win())); await press(by('OneDrive', dlg())); await wait(100); await submit({ back: 'http://localhost:53682/?code=x&state=y' }); await wait(200);
ok(dlg()?.textContent.includes('放進 NAS'), 'no second step'); await submit({ nm: 'OneDrive' }); await wait(150);
ok(nas.clouds.length === 2 && nas.clouds[1].remote === 'r3' && nas.clouds[1].cache === 10, 'not connected: ' + JSON.stringify(nas.clouds[1]));
await press(by('連接', win())); await press(by('Cloudflare R2', dlg())); await wait(80); ok($('[name=preset]', dlg())?.value === 'r2', 'the preset is not chosen'); await press(by('取消', dlg())); await wait(50);
await press($$('.win .back').at(-1));

// data on the system disk: nothing without every risk and the name
nas.room = { state: 'none', disks: ['sda'], risks: [] };
await press($('.home [data-id=storage]')); await wait(250);
ok(win().textContent.includes('不能安全地縮小') && !by('用來存資料', win()), 'an old system disk gets an offer');
await press(by('可以怎麼做', win())); ok(dlg().textContent.includes('加一顆硬碟') && dlg().textContent.includes('整台接回'), 'no way out: ' + dlg()?.textContent); await press(by('關閉', dlg()));
await press($$('.win .back').at(-1));
nas.room = { state: 'free', disks: ['sda'], size: 22e9, system: 85e9, mirror: false, risks: [{ id: 'lost', text: '資料會一起消失' }, { id: 'wear', text: '壽命會更快用完' }] };
await press($('.home [data-id=storage]')); await wait(250);
ok(win().textContent.includes('未使用') && win().textContent.includes('加快硬碟老化'), 'the room is not shown');
await press(by('用來存資料', win())); ok(dlg().textContent.includes('資料會一起消失') && dlg().textContent.includes('壽命會更快用完'), 'the risks are not shown');
const before = sent.length;
await submit({ cf: 'sda' }); ok(sent.length === before && !!dlg(), 'made without the risks');
for (const e of $$('[name=risk]', dlg())) e.checked = true;
await submit({ cf: 'sda', fs: 'zfs' }); await wait(100);
ok(sent.at(-1)[0] === 'POST sysdisk/volume' && sent.at(-1)[1].accept.join() === 'lost,wear' && sent.at(-1)[1].fs === 'zfs' && sent.at(-1)[1].confirm === 'sda' && !sent.at(-1)[1].wipe, 'sent: ' + JSON.stringify(sent.at(-1)));
await press(by('交給系統', win())); await submit({ w: 'sda' }); await wait(50); ok(sent.at(-1)[0] === 'POST sysdisk/grow' && sent.at(-1)[1].confirm === 'sda', 'grow: ' + JSON.stringify(sent.at(-1)));
await press($$('.win .back').at(-1));
nas.room = { state: 'used', volume: 'volume2', disks: ['sda'], risks: [] };
nas.disks = [{ name: 'sda', size: 120e9, id: 'x', serial: 'x', model: 'm', ssd: true, use: 'system', volume: 'volume2', smart: { temp: 30, wear: 72 }, health: { level: 'watch', why: ['SSD 壽命已用 72%'] } }];
nas.more = [{ name: 'volume2', size: 2e10, used: 1e9, avail: 1.9e10, level: 'basic', levelName: 'Basic（單碟）', fs: 'btrfs', members: [{ disk: 'sda', state: 'in_sync', role: 'md0' }], actions: ['scrub'], detail: '', progress: -1, health: 'healthy', onSystem: 'yes' }];
await press($('.home [data-id=storage]')); await wait(250);
ok(['和系統放在同一組硬碟', '壽命越快用完', '無法開機', 'SSD 壽命已用 72%', '系統碟，volume2'].every(x => win().textContent.includes(x)), 'the lasting note: ' + win().textContent.slice(0, 600));
ok(!win().textContent.includes('系統碟的剩餘空間') && !by('變更硬碟或模式', win()), 'offers what cannot be done');
await press($$('.win .back').at(-1));

// Back on a phone closes the page with all programs
if (small) { await press($('.home>.fixed')); ok(!!$('.drawer'), 'drawer'); history.back(); await wait(100); ok(!$('.drawer'), 'Back does not close it'); }

// every program opens
for (const id of $$('.home>.launch:not(.fixed)').map(e => e.dataset.id)) ok(!!id, 'icon');
await press($('.top .nasmenu')); ok(!!popup('小工具') && !!popup('首頁恢復預設'), 'main menu'); await press(popup('首頁恢復預設')); await submit(); await wait(50);
ok(nas.desk.home.join() === 'files,storage,shares,apps,settings' && nas.desk.widgets.length === 1, 'reset: ' + JSON.stringify(nas.desk));

// someone without rights sees only their own
nas.me = { name: 'bob', admin: false, groups: [] }; nas.desk = { home: ['files', 'vms'], widgets: null, told: true };
const { default: _ } = await import(pathToFileURL(dir + 'app.js') + '?bob'); await wait(200);
ok(homeIcons().join() === 'files' && !$('.home>.wid'), 'bob sees ' + homeIcons() + ' and ' + $$('.home>.wid').length + ' widgets');
await press($('.home>.fixed')); ok(!by('開啟應用商店', $('.drawer')), 'bob gets the store'); await press(by('小工具', $('.drawer'))); ok($('.drawer').textContent.includes('沒有可以使用的小工具'), 'bob gets widgets');

ok(!errs.length, errs.join('\n').slice(0, 3000));
if (missing.size) console.log('not answered:', [...missing].join(', '));
console.log((W <= 720 ? 'phone' : 'computer') + ': ' + (n - bad) + ' of ' + n + ' passed');
process.exit(bad ? 1 : 0);
