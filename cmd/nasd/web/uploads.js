// Uploads belong to the page and not to a window, so they go on when the file
// manager is closed. This file does the work; uploadview.js shows it. A batch
// is what was chosen or dropped at once. A big file goes in pieces: after a
// break the NAS says how much it has, also days later.
import { h, api, del, bytes, toast } from './core.js';

const PIECE = 16 << 20, BIG = 8 << 20, LANES = 3, EACH = 64 << 10, STOP = Symbol('stop'), SKIP = Symbol('skip');
const qs = o => new URLSearchParams(o), url = (op, o) => '/api/files/' + op + '?' + qs(o);
const live = s => s === 'wait' || s === 'run' || s === 'ok';
export const batches = [];
export const now = { held: false, off: false }; // signed out, no line
let user = null, told = 0;
const rate = { v: 0, n: 0, at: 0 }, grew = { n: 0 }; // of all together
const heard = new Set(), sleepers = new Set(), running = new Set();
const line = () => ({ l: [], at: 0 }), big = line(), small = line(), alone = line();

// ---- what others use ----
export const onUploads = f => { heard.add(f); return () => heard.delete(f); };
export const busy = () => batches.some(b => b.phase !== 'end');
export const left = () => batches.reduce((n, b) => n + (b.phase === 'end' ? 0 : b.n.wait + b.n.run), 0);
// Ends when nothing is left to do, or at once.
export const idle = () => new Promise(ok => { const off = onUploads(look); function look() { if (!busy()) { off(); ok(); } } look(); });
// For a new version of the page. The files would be lost with the old one.
export function reload() { if (busy()) toast('NAS 已更新，上傳完成後會重新載入網頁'); idle().then(() => location.reload()); }
export const clear = () => { for (let i = batches.length; i--;) if (batches[i].phase === 'end') batches.splice(i, 1); touch(); };
export function totals() {
  const act = batches.filter(b => b.phase !== 'end'), t = { files: 0, ok: 0, bad: 0, size: 0, sent: 0, speed: 0, all: 0 };
  for (const b of act.length ? act : batches) { t.files += b.n.wait + b.n.run + b.n.ok; t.ok += b.n.ok; t.all += b.items.length; t.size += b.size; t.sent += b.sent; }
  for (const b of batches) t.bad += b.n.bad + (b.error ? 1 : 0);
  t.speed = running.size && !now.off && !now.held ? pace(rate, grew.n) : 0;
  t.pct = act.length || !t.files ? percent(t.sent, t.size, t.ok, t.files) : 100;
  return t;
}
// Every file counts a little, so that the bar also moves with many tiny ones.
export const percent = (sent, size, ok, files) => files ? Math.min(100, Math.floor((sent + ok * EACH) / (size + files * EACH) * 100)) : 0;

export function addFiles(list, dir) {
  if (!list.length) return;
  const b = open(dir);
  for (const f of list) put(b, f, f.webkitRelativePath || f.name);
  prepare(b);
}
// Files and folders together, as they were dropped. Empty folders come along.
export function addDropped(data, dir) {
  const top = [...data.items].filter(i => i.kind === 'file').map(i => i.webkitGetAsEntry?.() || i.getAsFile()).filter(Boolean);
  if (!top.length) return;
  const b = open(dir);
  let lost = 0;
  const walk = async (l, pre) => {
    if (b.halt) return;
    const files = l.filter(e => !e.isDirectory);
    // Not all at once: a folder can hold very many.
    for (let i = 0; i < files.length; i += 100) for (const [e, f] of await Promise.all(files.slice(i, i + 100).map(async e => [e, e.isFile ? await new Promise(ok => e.file(ok, () => ok(null))) : e]))) if (f) put(b, f, pre + e.name); else lost++;
    for (const e of l) if (e.isDirectory) {
      const r = e.createReader(), kids = [];
      for (;;) { const got = await new Promise(ok => r.readEntries(ok, () => { lost++; ok([]); })); if (!got.length || b.halt) break; kids.push(...got); }
      if (kids.length) await walk(kids, pre + e.name + '/'); else b.dirs.push(pre + e.name);
    }
    touch();
  };
  walk(top, '').then(() => { if (lost) toast('有 ' + lost + ' 個項目在電腦上讀不到，沒有上傳', true); prepare(b); });
}
// One file for something other than the file manager, like an update of the
// NAS. It waits for the others, because the NAS may restart after it.
export function addAlone(file, path, title, about, then) {
  const b = open('');
  Object.assign(b, { title, about, to: '/api/' + path, then });
  put(b, file, file.name);
  b.phase = 'go'; queue(b.items[0]); pump(); touch();
}

export function cancel(it) {
  if (it.s === 'wait') { set(it, 'stop'); if (it.began) drop(it); }
  else if (it.s === 'run' && !it.fixed) { it.halt = true; it.x?.abort(); wake(); }
}
export function cancelBatch(b, keep) {
  if (b.phase === 'end') return;
  b.halt = true; b.keep = !!keep;
  for (const it of b.items) if (it.s === 'wait' || it.s === 'run') cancel(it);
  wake(); settle(b);
}
export const cancelAll = keep => { for (const b of batches) cancelBatch(b, keep); };
export function retry(b, one) {
  b.halt = b.keep = false; b.row = 0;
  if (b.error) { b.error = ''; return prepare(b); }
  const want = b.n.bad ? 'bad' : 'stop';
  for (const it of one ? [one] : b.items) if (one ? it.s === 'bad' || it.s === 'stop' : it.s === want) { it.halt = false; set(it, 'wait'); queue(it); }
  if (b.n.wait) b.phase = 'go';
  touch(); pump();
}
// Another person must not go on with the files of the one before.
export function signedIn(name) {
  if (user !== null && user !== name) { cancelAll(true); batches.length = 0; }
  user = name; now.held = false; wake(); pump(); touch();
}
document.addEventListener('signed-out', () => { now.held = true; touch(); });
addEventListener('online', wake);
document.addEventListener('visibilitychange', () => { if (!document.hidden) wake(); });
addEventListener('beforeunload', e => { if (busy()) { e.preventDefault(); e.returnValue = ''; } });
// A file that misses the window would open in this tab and end everything.
for (const t of ['dragover', 'drop']) addEventListener(t, e => { if (!e.defaultPrevented && e.dataTransfer?.types?.includes('Files')) { e.preventDefault(); e.dataTransfer.dropEffect = 'none'; } });

// ---- the list ----
function open(dir) {
  const b = { dir, title: '', phase: 'scan', items: [], dirs: [], n: { wait: 0, run: 0, ok: 0, skip: 0, bad: 0, stop: 0 }, size: 0, sent: 0, row: 0, rule: '', error: '', halt: false };
  batches.push(b); touch();
  return b;
}
function put(b, file, name) {
  b.items.push({ b, file, name, size: file.size, s: 'wait', why: '', sent: 0, speed: { v: 0, n: 0, at: 0 } });
  b.n.wait++; b.size += file.size;
}
function set(it, s, why = '') {
  const b = it.b, was = it.s;
  b.n[was]--; b.n[s]++;
  if (live(was) && !live(s)) { b.size -= it.size; b.sent -= it.sent; it.sent = 0; } else if (!live(was) && live(s)) b.size += it.size;
  it.s = s; it.why = why; it.speed = { v: 0, n: 0, at: 0 };
  if (s === 'ok') sent(it, it.size);
  settle(b); touch();
}
// Bytes in a second, smoothed.
function pace(v, n) {
  const t = performance.now();
  if (!v.at || n < v.n || t - v.at > 5000) { v.n = n; v.at = t; } else if (t - v.at > 700) { const x = (n - v.n) / (t - v.at) * 1000; v.v = v.v ? v.v * .7 + x * .3 : x; v.n = n; v.at = t; }
  return v.v;
}
function sent(it, n, known) {
  pace(it.speed, n);
  if (!known) grew.n += Math.max(0, n - it.sent);
  it.b.sent += n - it.sent; it.sent = n; touch();
}
function settle(b) {
  if (b.phase !== 'go' && !(b.halt && b.phase !== 'end') || b.n.run || b.n.wait) return;
  b.phase = 'end';
  if (b.n.bad) toast((b.items.length === 1 ? b.items[0].name + '：' + b.items[0].why : b.title + '：有 ' + b.n.bad + ' 個檔案沒有傳成功') , true);
  if (b.dir) document.dispatchEvent(new CustomEvent('nas-uploaded', { detail: b.dir }));
  touch(); pump();
}
// Tells the page at most five times a second, however many files there are.
function touch() { told ||= setTimeout(() => { told = 0; for (const f of heard) f(); }, 200); }

// ---- waiting ----
function wake() { for (const f of [...sleepers]) f(); }
const sleep = ms => new Promise(ok => { const t = setTimeout(end, ms); function end() { clearTimeout(t); sleepers.delete(end); ok(); } sleepers.add(end); });
const halted = o => o.halt || o.b?.halt;
async function signed(o) { while (now.held && !halted(o)) await sleep(60000); }
const readable = async f => { try { if (f.size) await f.slice(0, 1).arrayBuffer(); return true; } catch { return false; } };
// Runs fn until the NAS answers. Only a clear no ends it.
async function until(o, fn) {
  for (let wait = 1000; ; wait = Math.min(wait * 2, 15000)) {
    await signed(o);
    if (halted(o)) throw STOP;
    try { const r = await fn(); now.off = false; o.note = ''; return r; }
    catch (e) {
      if (halted(o)) throw STOP;
      if (e.status === 401) { if (!now.held) document.dispatchEvent(new Event('signed-out')); continue; }
      if (e.status === undefined || e.status && ![502, 503, 504].includes(e.status)) throw e;
      if (o.file && !await readable(o.file)) throw new Error('電腦上的檔案讀不到，可能已經移動、刪除或改過。請重新選一次');
      now.off = true; o.note = '連線中斷，恢復後會自動接著傳'; touch();
      await sleep(wait);
    }
  }
}

// ---- questions, one at a time ----
let asking = Promise.resolve();
function ask(o, title, content, choices, known) {
  const r = asking.then(async () => {
    for (;;) {
      await signed(o);
      if (halted(o)) return null;
      if (known?.()) return known();
      const v = await box(title, content, choices);
      if (v !== undefined) return v;
    }
  });
  asking = r.catch(() => {});
  return r;
}
// Closes without an answer when the login ends, and is asked again after it.
const box = (title, content, choices) => new Promise(done => {
  let v = null;
  const end = x => { v = x; d.close(); }, out = () => end(undefined);
  const d = h('dialog', { class: 'ask' }, h('form', { method: 'dialog', onsubmit: e => e.preventDefault() }, h('header', {}, h('h2', { class: 'break' }, title)), h('div', { class: 'in' }, content()),
    h('footer', {}, choices.map(([x, label, cls]) => h('button', { type: 'button', class: 'btn ' + (cls || ''), onclick: () => end(x) }, label)))));
  d.addEventListener('close', () => { document.removeEventListener('signed-out', out); d.remove(); done(v); });
  document.addEventListener('signed-out', out);
  document.body.append(d); d.showModal();
});

// ---- before a batch starts ----
const same = (it, i) => i.size === it.size && it.file.lastModified > 0 && i.mtime === it.file.lastModified;
async function prepare(b) {
  const roots = [...new Set([...b.items.map(i => i.name), ...b.dirs].map(n => n.split('/')[0]))];
  b.title = roots.length === 1 ? roots[0] : roots.length ? roots[0] + ' 等 ' + roots.length + ' 個項目' : '上傳';
  b.phase = 'check'; touch();
  try {
    if (b.halt) throw STOP;
    const by = new Map(b.items.map(i => [i.name, i])), names = [...by.keys()], have = [];
    let free = -1;
    for (let i = 0; !i || i < names.length; i += 2000) {
      const r = await until(b, () => api('files/have', { dest: b.dir, names: names.slice(i, i + 2000) }));
      if (r.locked) throw new Error('這個資料夾已上鎖，不能加入新檔案');
      free = r.free; have.push(...r.have);
    }
    const hit = [];
    for (const x of have) {
      const it = by.get(x.name);
      if (it.s !== 'wait') continue;
      if (x.dir) set(it, 'bad', '已有同名的資料夾，不能取代'); else if (x.lock) set(it, 'bad', 'NAS 上的同名檔案已上鎖，不能取代');
      else { it.info = { exists: true, ...x }; hit.push(it); }
    }
    if (hit.length && !b.rule) await conflicts(b, hit);
    if (free >= 0 && b.size > free) {
      b.phase = 'ask';
      if (!await ask(b, '空間可能不夠', () => h('p', {}, '要上傳 ' + bytes(b.size) + '，這個資料夾只剩 ' + bytes(free) + '。上次傳到一半的檔案會接著傳，需要的空間比較少。'), [[null, '取消上傳'], ['go', '仍要上傳', 'main']])) throw STOP;
    }
    for (let i = 0; i < b.dirs.length; i += 500) await until(b, () => api('files/op', { op: 'mkdirs', paths: b.dirs.slice(i, i + 500).map(d => b.dir + '/' + d) }));
    b.phase = 'go';
    for (const it of b.items) if (it.s === 'wait') queue(it);
    settle(b); pump();
  } catch (e) {
    if (e === STOP) return cancelBatch(b);
    b.error = e.message; b.phase = 'end'; toast(b.title + '：' + e.message, true);
  }
  touch();
}
async function conflicts(b, hit) {
  const twin = hit.filter(it => same(it, it.info)).length, n = hit.length;
  b.phase = 'ask'; touch();
  const r = b.items.length === 1
    ? await ask(b, '已有同名檔案', () => [h('p', { class: 'break' }, '「' + hit[0].name + '」已存在，要取代嗎？'), twin > 0 && h('p', { class: 'small dim' }, '大小和修改時間都一樣，很可能是同一個檔案。')], [['skip', '不要上傳'], ['over', '取代', 'main']])
    : await ask(b, '有 ' + n.toLocaleString() + ' 個同名檔案', () => [h('p', {}, '目的資料夾已經有這些檔案，要怎麼處理？'), twin > 0 && h('p', {}, '其中 ' + twin.toLocaleString() + ' 個的大小和修改時間都一樣，很可能已經傳過了。'),
      h('ul', { class: 'small break' }, hit.slice(0, 5).map(i => h('li', {}, i.name)), n > 5 && h('li', {}, '還有 ' + (n - 5).toLocaleString() + ' 個'))],
    [[null, '取消上傳'], n <= 50 && ['each', '逐一決定'], ['over', '全部取代'], twin > 0 && twin < n && ['diff', '只取代不同的'], ['skip', '全部略過', 'main']].filter(Boolean));
  if (!r) { if (b.items.length > 1 || halted(b)) throw STOP; }
  if (r === 'each') return;
  if (b.items.length > 1) b.rule = r;
  for (const it of hit) obey(it, r || 'skip', it.info) || set(it, 'skip');
}
// False when the file on the NAS stays.
function obey(it, rule, info) { if (rule === 'over' || rule === 'diff' && !same(it, info)) { it.over = true; return true; } return false; }
async function clash(it, info) {
  if (!info.exists || it.over) return true;
  if (info.dir) throw new Error('已有同名的資料夾，不能取代');
  if (it.b.rule) return obey(it, it.b.rule, info);
  let all;
  const r = await ask(it, '已有同名檔案', () => [h('p', { class: 'break' }, '「' + it.name + '」已存在，要取代嗎？'), h('p', { class: 'small dim' }, 'NAS 上的是 ' + bytes(info.size) + '，你的是 ' + bytes(it.size) + '。'),
    it.b.items.length > 1 && h('label', { class: 'c' }, all = h('input', { type: 'checkbox' }), h('span', {}, '這批其他的同名檔案也這樣處理'))], [['skip', '略過'], ['over', '取代', 'main']],
    () => it.b.rule); // answered for all of them while this one waited
  if (halted(it)) throw STOP;
  if (r && all?.checked) it.b.rule = r;
  return obey(it, r || 'skip', info);
}

// ---- sending ----
function queue(it) { (it.b.to ? alone : it.size > BIG ? big : small).l.push(it); }
function next(q) {
  while (q.at < q.l.length) { const it = q.l[q.at]; q.l[q.at++] = null; if (it.s === 'wait') return it; }
  q.l = []; q.at = 0;
  return null;
}
function pump() {
  while (!now.held && running.size < LANES) {
    const r = [...running];
    if (r.some(i => i.b.to)) return;
    const it = !r.some(i => i.size > BIG) && next(big) || next(small) || !running.size && !batches.some(b => !b.to && b.phase !== 'end') && next(alone);
    if (!it) return;
    run(it);
  }
}
async function run(it) {
  const b = it.b;
  running.add(it); it.began = true; set(it, 'run');
  try {
    const r = await (b.to ? whole(it) : it.info && !it.over && !await clash(it, it.info) ? SKIP : it.size > BIG ? pieces(it) : once(it));
    b.row = 0; running.delete(it); it.x = it.info = null;
    set(it, r === SKIP ? 'skip' : 'ok');
    if (r !== SKIP) b.then?.();
  } catch (e) {
    running.delete(it); it.x = null; it.note = '';
    if (e === STOP) { set(it, 'stop'); drop(it); }
    else {
      set(it, 'bad', e.message);
      // Nothing gets better by trying the other thousands.
      if (e.status === 507 || e.status && ++b.row >= 20) for (const x of b.items) if (x.s === 'wait') set(x, 'bad', e.message);
    }
  }
  pump();
}
// Forgets the pieces of a big file that nobody wants any more.
function drop(it) { if (it.size > BIG && !it.b.to && !it.b.keep) del('files/part?' + qs(ids(it))).catch(() => {}); }
const ids = it => ({ path: it.b.dir + '/' + it.name, mtime: it.file.lastModified || '', ...(it.name.includes('/') ? { mkdir: 1 } : {}), size: it.size || 1 });
const info = it => api('files/part?' + qs(ids(it)));

const send = (it, method, to, blob, from, end) => new Promise((ok, no) => {
  const x = it.x = new XMLHttpRequest();
  // A line that is dead without saying so ends here. When all is sent, the NAS may take longer to write or check it.
  let last = Date.now(), most = 45000;
  const dead = setInterval(() => { if (Date.now() - last > most) x.abort(); }, 5000), fin = fn => () => { clearInterval(dead); fn(); };
  x.open(method, to);
  x.setRequestHeader('X-NAS', '1'); x.setRequestHeader('Content-Type', 'application/octet-stream');
  x.upload.onprogress = e => { last = Date.now(); if (it.x === x) sent(it, Math.min(it.size, from + e.loaded)); };
  x.upload.onload = () => { last = Date.now(); most = end ? 600000 : 120000; if (end) end(); };
  x.onload = fin(() => { let r = {}; try { r = JSON.parse(x.responseText); } catch { /* not ours */ } if (x.status < 300) return ok(r); no(Object.assign(new Error(r.error || '上傳失敗（' + x.status + '）'), { status: x.status })); });
  x.onerror = x.onabort = fin(() => no(Object.assign(new Error('連線中斷'), { status: 0 })));
  x.send(blob);
});

// A small file goes at once. Whether its name is taken shows in the answer.
async function once(it) {
  for (let lost = false; ;) {
    try {
      await until(it, () => send(it, 'PUT', url('put', { ...ids(it), ...(it.over ? { overwrite: 1 } : {}) }), it.file, 0).catch(e => { if (!e.status) { lost = true; sent(it, 0); } throw e; }));
      return;
    } catch (e) {
      if (e.status !== 409 || it.over) throw e;
      const i = await until(it, () => info(it));
      if (!i.exists) throw e;
      if (lost && i.exists && same(it, i)) return; // it had arrived, only the answer was lost
      if (!await clash(it, i)) return SKIP;
    }
  }
}
async function pieces(it) {
  const first = await until(it, () => info(it));
  if (!await clash(it, first)) return SKIP;
  let have = first.have, lost = false;
  if (have) it.from = have;
  for (; ;) {
    sent(it, have, true);
    const r = await until(it, async () => {
      if (lost) { const i = await info(it); if (i.exists && !i.have && same(it, i)) return { done: true }; have = i.have; lost = false; sent(it, have, true); }
      try { return await send(it, 'PUT', url('part', { ...ids(it), ...(it.over ? { overwrite: 1 } : {}), at: have }), it.file.slice(have, have + PIECE), have); }
      catch (e) { if (!e.status) lost = true; throw e; }
    });
    if (r.done) return;
    have = r.have;
  }
}
async function whole(it) {
  await until(it, () => {
    it.fixed = false;
    return send(it, 'POST', it.b.to, it.file, 0, () => { it.fixed = true; it.note = it.b.about; touch(); })
      .catch(e => { if (!e.status && it.fixed) return {}; it.fixed = false; sent(it, 0); throw e; }); // all of it is there: what follows shows how it ended
  });
}
