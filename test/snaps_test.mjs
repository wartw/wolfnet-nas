// The snapshots of a folder and what each one changed, in a made-up browser.
// Needs jsdom: npm i jsdom && node test/snaps_test.mjs
import { JSDOM } from 'jsdom';
import path from 'path';
import { pathToFileURL } from 'url';

const dir = path.resolve(import.meta.dirname, '../cmd/nasd/web') + '/';
const dom = new JSDOM('<body><div id="toasts"></div></body>', { url: 'https://nas.test/', pretendToBeVisual: true }), w = dom.window, errs = [];
process.on('uncaughtException', e => errs.push(e.stack)); process.on('unhandledRejection', e => errs.push(String(e?.stack || e)));
Object.defineProperty(w.HTMLElement.prototype, 'offsetParent', { get() { return this.parentNode; } });
w.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
w.HTMLDialogElement.prototype.close = function () { if (this.open) { this.open = false; this.dispatchEvent(new w.Event('close')); } };
for (const k of ['document', 'localStorage', 'location', 'Event', 'HTMLElement', 'FormData', 'Element', 'Node', 'getComputedStyle', 'getSelection']) Object.defineProperty(globalThis, k, { value: typeof w[k] === 'function' && /^[a-z]/.test(k) ? w[k].bind(w) : w[k], configurable: true, writable: true });
Object.assign(globalThis, { window: w, innerWidth: 1200, innerHeight: 800, matchMedia: () => ({ matches: false, addEventListener() {} }), ResizeObserver: class { observe() {} disconnect() {} } });
for (const k of ['addEventListener', 'removeEventListener', 'dispatchEvent']) globalThis[k] = w[k].bind(w);

const N = ['GMT-2026.12.30-02.00.00', 'GMT-2026.12.29-02.00.00', 'GMT-2026.12.28-02.00.00'], sent = [];
let sizes = [-1, -1, 5e6], runs = 0, fail = false;
const all = [{ kind: 'new', path: '照片/a.jpg', size: 2e6, was: -1 }, { kind: 'mod', path: '報表.xlsx', size: 3e6, was: 1e6 }, { kind: 'del', path: 'old', dir: true, size: -1, was: -1 }, { kind: 'del', path: 'x.txt', to: '#recycle/x.txt', size: -1, was: 10 }, { kind: 'move', path: 'b\n<b>.txt', old: 'a.txt', mod: true, size: 7, was: 7 },
  ...Array.from({ length: 300 }, (_, i) => ({ kind: 'new', path: 'many/' + String(i).padStart(3, '0'), size: i, was: -1 }))].map(c => ({ dir: false, mod: false, ...c }));
const page = q => { const l = all.filter(c => (!q.get('kind') || c.kind === q.get('kind')) && c.path.includes(q.get('q') || '')), at = +q.get('skip') || 0; return { total: l.length, list: l.slice(at, at + 200) }; };
const done = to => ({ id: 'D', from: N[1], to, state: 'done', found: all.length, attr: 4, more: true, counts: { new: 301, mod: 1, del: 2, move: 1 } });
globalThis.fetch = async (url, o = {}) => {
  const u = new URL(url, 'https://nas.test'), p = decodeURIComponent(u.pathname).replace('/api/shares/資料/snapshots', ''), m = o.method || 'GET', b = o.body && JSON.parse(o.body); let r;
  if (m !== 'GET') sent.push([m, p, b]);
  if (p === '' && m === 'GET') { r = N.map((name, i) => ({ name, time: '2026-12-' + (30 - i) + 'T02:00:00Z', auto: i === 1, ver: i === 2, left: 0, size: sizes[i], wait: sizes[i] === -1 })); }
  else if (fail) return new Response(JSON.stringify({ error: '資料夾已上鎖或尚未掛載' }), { status: 400 });
  else if (m === 'POST' && p.startsWith('/' + N[2])) r = b.now ? { ...done(''), ...page(new URLSearchParams()) } : { id: '', from: '', to: N[2], state: 'first', list: [] };
  else if (m === 'POST' && p.endsWith('/changes')) r = { id: 'D', state: 'running', found: 0, list: [] };
  else if (p.endsWith('/changes')) r = runs++ < 1 ? { id: 'D', state: 'running', found: 1200, list: [] } : { ...done(N[0]), ...page(u.searchParams) };
  else r = { ok: true };
  return new Response(JSON.stringify(r), { status: 200 });
};
let bad = 0; const check = (n, ok, info = '') => { console.log((ok ? 'ok   ' : 'FAIL ') + n, ok ? '' : info); bad += !ok; };
const sleep = t => new Promise(r => setTimeout(r, t)), until = async (f, t = 6000) => { for (const e = Date.now() + t; Date.now() < e; await sleep(30)) if (f()) return true; return false; };
const { snapshots } = await import(pathToFileURL(dir + 'views.js')).then(() => import(pathToFileURL(dir + 'snaps.js')));
const top = () => [...document.querySelectorAll('dialog')].at(-1), press = (e, t) => [...e.querySelectorAll('button')].find(b => b.textContent.startsWith(t)).click(), text = () => top().textContent;

snapshots({ name: '資料', lock: { on: false } });
await until(() => top()?.querySelector('tbody'));
const rows = () => [...top().querySelectorAll('tbody tr')];
check('sizes: measured or being measured, never blank', rows().map(r => r.children[1].textContent).join() === '計算中…,計算中…,5.0 MB', text());
const first = rows()[0]; sizes = [0, -1, 5e6];
check('a size is filled in', await until(() => rows()[0].children[1].textContent === '0 B'));
sizes = [0, -2, 5e6];
check('a size that failed', await until(() => rows()[1].children[1].textContent === '無法計算'));
check('the rows stay', rows()[0] === first);

press(rows()[0], '查看修改'); await sleep(50);
check('says that it works', text().includes('正在比較'), text());
check('says how far it is', await until(() => text().includes('1,200 項')), text());
check('the list', await until(() => rows().length === 200), rows().length);
check('what is compared', /2026\/12\/29.* 到 2026\/12\/30.*之間的修改/.test(text()), text().slice(0, 200)); check('notes', text().includes('只列出') && text().includes('4 個檔案只改了權限'));
const line = i => rows()[i].textContent;
check('new', line(0) === '新增照片/a.jpg2.0 MB', line(0)); check('modified', line(1) === '修改報表.xlsx1.0 MB → 3.0 MB', line(1)); check('folder', line(2) === '刪除old/資料夾', line(2)); check('recycle bin', line(3) === '刪除x.txt在回收桶10 B', line(3)); check('renamed, odd names stay text', line(4) === '改名或移動a.txt → b�<b>.txt內容也改了7 B' && !rows()[4].querySelector('b'), line(4));
press(top(), '再顯示'); check('more', await until(() => rows().length === 305) && ![...top().querySelectorAll('button')].some(b => b.textContent.startsWith('再顯示')), rows().length);
press(top().querySelector('.chips'), '刪除'); check('one kind', await until(() => rows().length === 2), rows().length);
press(top().querySelector('.chips'), '全部'); await until(() => rows().length === 200); const q = top().querySelector('[type=search]'); q.value = 'many/29'; q.dispatchEvent(new w.Event('input')); check('search', await until(() => rows().length === 10), rows().length);
q.value = 'nothing'; q.dispatchEvent(new w.Event('input')); check('nothing found', await until(() => text().includes('沒有符合的檔案')));
top().close();

press(rows()[2], '查看修改'); check('the oldest one', await until(() => text().includes('最早的一份快照')), text());
const by = top().querySelector('select'); by.value = 'now'; by.dispatchEvent(new w.Event('change'));
check('with the present', await until(() => /到現在的修改/.test(text())) && sent.at(-1)[2].now === true, text().slice(0, 200));
const s0 = sent.length; runs = 0; press(top(), '關閉'); press(rows()[0], '查看修改'); await until(() => text().includes('已經找到') || text().includes('需要幾分鐘')); press(top(), '關閉'); check('closing stops it', await until(() => sent.slice(s0).some(x => x[0] === 'DELETE' && x[1].endsWith('/changes'))), sent.slice(s0));
press(rows()[2], '查看修改'); await until(() => text().includes('最早的一份快照')); Object.assign(top().querySelector('select'), { value: 'now' }).dispatchEvent(new w.Event('change')); await until(() => /到現在的修改/.test(text()));
fail = true; top().querySelector('select').dispatchEvent(new w.Event('change')); check('an error is shown', await until(() => text().includes('資料夾已上鎖')), text());
fail = false; press(top(), '再比較一次'); check('and tried again', await until(() => /到現在的修改/.test(text())));
check('no errors', !errs.length, errs.join('\n')); console.log('failures:', bad); process.exit(bad ? 1 : 0);
