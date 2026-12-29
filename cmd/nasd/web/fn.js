// Functions: small programs that run on an address, at set times or when a
// file arrives.
import { h, api, del, act, btn, bytes, when, field, input, check, select, dialog, confirmBox, typeToConfirm, toast, job, copy } from './core.js';
import { live, head, table, tr, tag, empty, menu } from './views.js';

const samples = [
  ['網頁或 API', {}, `export default {
  async fetch(request, env) {
    const url = new URL(request.url);
    return Response.json({ message: '你好', path: url.pathname });
  },
};
`],
  ['用 KV 記次數', { kv: ['KV'] }, `export default {
  async fetch(request, env) {
    const n = Number(await env.KV.get('count') ?? 0) + 1;
    await env.KV.put('count', String(n));
    return new Response('你是第 ' + n + ' 位訪客');
  },
};
`],
  ['用 D1 做留言 API', { d1: ['DB'] }, `// GET 列出留言，POST 新增一則
export default {
  async fetch(request, env) {
    await env.DB.prepare('CREATE TABLE IF NOT EXISTS notes (id INTEGER PRIMARY KEY, text TEXT NOT NULL, at TEXT DEFAULT CURRENT_TIMESTAMP)').run();
    if (request.method === 'POST') {
      const text = (await request.text()).trim();
      if (!text) return new Response('請輸入內容', { status: 400 });
      await env.DB.prepare('INSERT INTO notes (text) VALUES (?)').bind(text).run();
      return new Response('已新增', { status: 201 });
    }
    const { results } = await env.DB.prepare('SELECT * FROM notes ORDER BY id DESC LIMIT 50').all();
    return Response.json(results);
  },
};
`],
  ['定時執行', { kv: ['KV'], crons: ['*/10 * * * *'] }, `export default {
  // 時間到「設定」的「定時執行」更改
  async scheduled(event, env, ctx) {
    const r = await fetch('https://example.com/');
    await env.KV.put('last', new Date().toISOString() + ' ' + r.status);
    console.log('檢查完成，狀態 ' + r.status);
  },
  async fetch(request, env) {
    return new Response(await env.KV.get('last') ?? '還沒有執行過');
  },
};
`],
  ['有新檔案時執行', {}, `// 到「設定」新增一個資料夾，名稱填 FILES，並勾選「有新檔案時執行」
export default {
  async queue(batch, env) {
    for (const m of batch.messages) {
      const { key, size } = m.body.object;
      console.log('新檔案 ' + key + '，' + size + ' 位元組');
      // const file = await env.FILES.get(key); await file.text();
    }
  },
};
`],
];

const link = f => 'https://' + location.hostname + ':' + f.port + '/', full = f => link(f) + (f.open ? '' : '?key=' + f.key);
const state = f => ({ off: tag('已停止'), up: tag('執行中', 'ok'), wait: tag('沒有執行', 'bad') }[f.state]);
const nothing = { name: '', ts: false, open: false, vars: [], kv: [], d1: [], buckets: [], dirs: [], crons: [], mem: 128, cpu: 100, secs: 60, disk: 1, noNet: false };
// What the server keeps, without the figures it adds for the page.
const kept = f => Object.fromEntries(['id', 'share', 'port', 'on', 'date', ...Object.keys(nothing)].map(k => [k, f[k] ?? nothing[k]]));

export function functions(body, ctx) {
  const pages = h('div', { class: 'stack', style: 'gap:18px' });
  body.append(pages);
  const list = () => { pages.replaceChildren(); all(pages, one); };
  // Text that is not saved is not thrown away without asking.
  let dirty = () => false;
  const one = (id, page) => { pages.replaceChildren(); detail(pages, id, page, async () => { if (!dirty() || await confirmBox('不儲存就離開？', '程式有還沒儲存的修改。', '離開', () => true)) { dirty = () => false; list(); } }, x => { dirty = x; }, one, ctx); };
  addEventListener('beforeunload', e => { if (ctx.alive() && dirty()) e.preventDefault(); });
  list();
}

function all(box, open) {
  live(box, async () => { const [d, s] = await Promise.all([api('fns'), api('shares')]); return { d, s }; }, ({ d, s }, again) => {
    const places = s.filter(x => !x.locked && !x.lock?.on && !(d.s3 && x.name === d.s3share));
    const add = () => dialog('新增函式', [field('名稱', input('name', '', { required: true, maxlength: 40, placeholder: '例如：訂單通知' })),
      field('從範例開始', select('sample', samples.map((x, i) => [String(i), x[0]]))),
      field('語言', select('ts', [['', 'JavaScript'], ['1', 'TypeScript']])),
      field('資料存放在', select('share', places.map(x => [x.name, x.name])), '程式、KV 和 D1 都放在這個共享資料夾，會跟著它的快照和備份。之後不能更換')],
    { ok: '新增', onok: async f => (await api('fns', { ...nothing, ...samples[f.sample.value][1], name: f.name.value, ts: !!f.ts.value, share: f.share.value, port: d.port, date: d.date, code: samples[f.sample.value][2] })).id }).then(id => typeof id === 'string' && open(id));
    return [head('函式', d.ready && places.length > 0 && btn('新增函式', add, 'main')),
      h('p', { class: 'note' }, tag('實驗性', 'warn'), ' 寫一小段 JavaScript 或 TypeScript，就能在網址、排定的時間或有新檔案時執行，寫法和 Cloudflare Workers 相同，也有 KV、D1 和 R2。每個函式都和 NAS 隔開，但隔離不是萬無一失，請只執行你信任的程式。'),
      !d.ready ? h('p', { class: 'note bad' }, '這台 NAS 缺少執行程式，請到「設定」的「更新」重新安裝。') : !places.length ? empty('請先新增一個共享資料夾，用來存放程式和資料。') : !d.list.length ? empty('還沒有函式。') :
      h('div', { class: 'cards' }, d.list.map(f => h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', { class: 'break' }, f.name), state(f)),
        h('div', { class: 'small break' }, link(f)),
        h('div', { class: 'small dim' }, [f.state === 'up' && '記憶體 ' + bytes(f.memNow), '資料 ' + bytes(f.size), f.crons?.length && f.crons.length + ' 個定時', f.dirs?.some(x => x.watch) && '新檔案觸發', f.open && '不需要金鑰'].filter(Boolean).join('，')),
        f.why && h('div', { class: 'small break', style: 'color:var(--bad)' }, f.why),
        h('div', { class: 'row' }, btn('開啟', () => open(f.id), 'sm main'), btn('複製網址', () => copy(full(f)), 'sm'), btn(f.on ? '停止' : '啟動', async () => { await api('fns/' + f.id + '/power', { on: !f.on }); again(); }, 'sm')))))];
  });
}

async function detail(box, id, page, back, watch, open, ctx) {
  let f, d, s;
  try { [f, d, s] = await Promise.all([api('fns/' + id), api('fns'), api('shares')]); }
  catch (e) { box.replaceChildren(h('p', { class: 'note bad' }, e.message), btn('回到清單', back)); return; }
  const tags = h('span', { class: 'row' }, state(f)), why = h('p', { class: 'note bad break', hidden: !f.why }, f.why);
  const look = async () => { const x = await api('fns/' + id); Object.assign(f, { state: x.state, why: x.why, on: x.on, next: x.next, memNow: x.memNow }); tags.replaceChildren(state(f)); why.textContent = f.why; why.hidden = !f.why; power.textContent = f.on ? '停止' : '啟動'; };
  const power = btn(f.on ? '停止' : '啟動', async () => { try { await api('fns/' + id + '/power', { on: !f.on }); } finally { await look(); } });
  const save = async (more, code = f.code) => { try { await api('fns', { ...kept(f), ...more, code }); } finally { await look().catch(() => {}); } Object.assign(f, await api('fns/' + id)); toast(f.on ? '已儲存並執行' : '已儲存，函式目前停止'); };
  const top = h('div', { class: 'row between' }, h('div', { class: 'row' }, btn('‹ 函式', back, 'sm'), h('h2', { class: 'break' }, f.name), tags), h('div', { class: 'row' }, power, h('a', { class: 'btn', style: 'text-decoration:none', target: '_blank', rel: 'noopener noreferrer', href: full(f) }, '開啟網址')));
  const tabs = h('div', { class: 'stack', style: 'gap:18px' });
  box.replaceChildren(top, why, tabs);
  const t = setInterval(() => { if (!top.isConnected || !ctx.alive()) clearInterval(t); else if (top.offsetParent && !document.hidden) look().catch(() => {}); }, 5000);
  let text = f.code; // stays while other pages are open
  watch(() => box.isConnected && text !== f.code);
  const again = p => open(id, p);
  menu(tabs, page, [['程式', b => program(b, f, () => text, t => { text = t; }, save)], ['測試', b => test(b, f)], ['資料', b => data(b, f)], ['記錄', b => log(b, f, ctx)],
    ['設定', b => settings(b, f, d, s, m => save(m).then(() => { if (text === f.code) again('設定'); }))], ['其他', b => other(b, f, back, again)]]);
  tabs.querySelector('.menu').style.margin = '0';
}

// ---- the program ----
function program(b, f, get, set, save) {
  const area = h('textarea', { 'aria-label': '程式', spellcheck: 'false', autocapitalize: 'off', autocomplete: 'off', wrap: 'off', style: 'min-height:min(48vh,480px);tab-size:2;resize:vertical' });
  area.value = get();
  const note = h('span', { class: 'small dim', role: 'status' }), show = () => { note.textContent = area.value === f.code ? '' : '有還沒儲存的修改'; };
  const go = async () => { const t = area.value; await save({}, t); show(); }, ok = btn('儲存並執行', go, 'main');
  area.addEventListener('input', () => { set(area.value); show(); });
  area.addEventListener('keydown', e => {
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 's') { e.preventDefault(); if (!ok.disabled) ok.click(); }
    else if (e.key === 'Escape') ok.focus(); // the Tab key works in the text, so there has to be another way out
    else if (e.key === 'Tab' && !e.ctrlKey && !e.altKey) {
      e.preventDefault();
      const { selectionStart: a, selectionEnd: z, value: v } = area, from = v.lastIndexOf('\n', a - 1) + 1;
      if (a === z && !e.shiftKey) document.execCommand('insertText', false, '  ');
      else { const t = v.slice(from, z).split('\n').map(l => e.shiftKey ? l.replace(/^ {1,2}|^\t/, '') : '  ' + l).join('\n'); area.setSelectionRange(from, z); document.execCommand('insertText', false, t); area.setSelectionRange(from, from + t.length); }
    } else if (e.key === 'Enter' && !e.isComposing) {
      const l = area.value.slice(area.value.lastIndexOf('\n', area.selectionStart - 1) + 1, area.selectionStart), pad = l.match(/^\s*/)[0] + (/[{[(]$/.test(l.trimEnd()) ? '  ' : '');
      if (pad) { e.preventDefault(); document.execCommand('insertText', false, '\n' + pad); }
    }
  });
  const file = h('input', { type: 'file', accept: '.js,.mjs,.ts,.txt', hidden: true, onchange: act(async () => { const x = file.files[0]; if (!x) return; if (x.size > 10e6) throw new Error('程式最大 10 MB'); area.value = await x.text(); file.value = ''; set(area.value); show(); }) });
  b.append(h('div', { class: 'row' }, ok, btn('從檔案載入', () => file.click()), file, note), area,
    h('p', { class: 'small dim' }, '一個函式是一個檔案，要用 npm 套件的程式請先打包成一個檔案再載入。按 Ctrl+S 可以儲存，按 Esc 離開編輯區。'));
  show();
}

// ---- trying it ----
function test(b, f) {
  const out = h('div', { class: 'stack' });
  const body = h('textarea', { name: 'body', style: 'min-height:80px', spellcheck: 'false' });
  const form = h('form', { class: 'stack' }, h('div', { class: 'grid2' }, field('方法', select('method', ['GET', 'POST', 'PUT', 'PATCH', 'DELETE'].map(x => [x, x]))), field('路徑', input('path', '/', { autocapitalize: 'off' })), field('內容類型', input('type', 'application/json', { autocapitalize: 'off' }))), field('送出的內容（可不填）', body), h('div', {}, h('button', { class: 'btn main' }, '送出')));
  // form.method is the field here, since names of fields come first.
  form.addEventListener('submit', e => { e.preventDefault(); act(async () => {
    out.replaceChildren(h('p', { class: 'dim' }, '執行中…'));
    try {
      const r = await api('fns/' + f.id + '/test', { method: form.method.value, path: form.path.value, type: form.type.value, body: form.method.value === 'GET' ? '' : body.value });
      out.replaceChildren(h('div', { class: 'row' }, tag(String(r.status), r.status < 400 ? 'ok' : 'bad'), h('span', { class: 'small dim' }, r.ms + ' 毫秒')), h('pre', {}, r.body || '沒有內容'), h('details', {}, h('summary', {}, '標頭'), h('pre', {}, r.headers.join('\n'))));
    } catch (x) { out.replaceChildren(); throw x; }
  })({ currentTarget: form.querySelector('.main') }); });
  b.append(h('p', { class: 'small dim' }, '直接在 NAS 上執行，不需要金鑰。'), form, out, (f.crons || []).length > 0 && h('div', { class: 'card' }, h('h3', {}, '定時執行'), f.next > 0 && h('div', { class: 'small dim' }, '下次執行：' + when(f.next)), f.crons.map(c => h('div', { class: 'row between' }, h('code', {}, c), btn('立即執行', async () => { await api('fns/' + f.id + '/run', { cron: c }); toast('執行完成'); }, 'sm')))) || '');
}

// ---- KV and D1 ----
function data(b, f) {
  const items = [...(f.d1 || []).map(n => ['D1：' + n, x => d1(x, f, n)]), ...(f.kv || []).map(n => ['KV：' + n, x => kv(x, f, n)])];
  if (!items.length) { b.append(empty('這個函式沒有 KV 或 D1。可以到「設定」新增。')); return; }
  if (f.state !== 'up') { b.append(empty('函式要在執行中，才能看資料。')); return; }
  if (items.length === 1) { b.append(h('h3', {}, items[0][0])); items[0][1](b); return; }
  const box = h('div', { class: 'stack' }), pick = select('db', items.map((x, i) => [String(i), x[0]]), '0', { 'aria-label': '選擇資料庫', onchange: () => { box.replaceChildren(); items[pick.value][1](box); } });
  b.append(pick, box); items[0][1](box);
}
const cell = v => v === null ? h('span', { class: 'dim' }, 'NULL') : typeof v === 'object' ? h('span', { class: 'dim' }, '二進位，' + bytes(v.blob)) : String(v);
const quoted = n => '"' + n.replaceAll('"', '""') + '"';
function d1(b, f, db) {
  const ask = q => api('fns/' + f.id + '/d1', { db, ...q });
  const sql = h('textarea', { 'aria-label': 'SQL 指令', spellcheck: 'false', autocapitalize: 'off', style: 'min-height:90px', placeholder: 'SELECT * FROM …' }), names = h('div', { class: 'row' }), out = h('div', { class: 'stack' });
  const run = async () => {
    if (!sql.value.trim()) throw new Error('請輸入 SQL 指令');
    const t = performance.now(), r = await ask({ sql: sql.value });
    out.replaceChildren(h('p', { class: 'small dim', role: 'status' }, r.columns.length ? (r.more ? '顯示前 ' + r.rows.length + ' 列，還有 ' + r.more + ' 列' : r.rows.length + ' 列') + '，' + Math.round(performance.now() - t) + ' 毫秒' : '執行完成'), r.columns.length ? table(r.columns, r.rows.map(x => h('tr', {}, x.map(v => h('td', { class: 'break', style: 'max-width:380px;min-width:60px' }, cell(v)))))) : '');
    await tables();
  };
  const tables = async () => {
    const r = await ask({ sql: "SELECT name FROM sqlite_schema WHERE type IN ('table','view') AND name NOT LIKE 'sqlite\\_%' ESCAPE '\\' AND name NOT LIKE '\\_cf\\_%' ESCAPE '\\' ORDER BY name" });
    names.replaceChildren(h('span', { class: 'small dim' }, r.rows.length ? '資料表：' : '還沒有資料表。'), ...r.rows.map(([n]) => btn(n, async () => { sql.value = 'SELECT * FROM ' + quoted(n) + ' LIMIT 100'; await run(); }, 'sm')));
  };
  sql.addEventListener('keydown', e => { if ((e.ctrlKey || e.metaKey) && e.key === 'Enter') { e.preventDefault(); go.click(); } });
  const go = btn('執行', run, 'main');
  const file = h('input', { type: 'file', accept: '.sql,.txt', hidden: true, onchange: () => { const x = file.files[0]; if (!x) return; confirmBox('匯入「' + x.name + '」？', '會執行檔案裡的全部 SQL 指令，可能改變現有的資料。中途有錯誤就全部不套用。', '匯入', async () => { if (x.size > 30e6) throw new Error('檔案最大 30 MB'); await ask({ sql: await x.text() }); toast('匯入完成'); }).then(() => { file.value = ''; tables().catch(() => {}); }); } });
  b.append(names, sql, h('div', { class: 'row' }, go, btn('匯出 .sql', async () => { const r = await ask({ export: true }), a = h('a', { href: URL.createObjectURL(new Blob([r.text], { type: 'application/sql' })), download: f.name + '-' + db + '.sql' }); a.click(); setTimeout(() => URL.revokeObjectURL(a.href), 60000); }), btn('匯入 .sql', () => file.click()), file, h('span', { class: 'small dim' }, 'Ctrl+Enter 執行')), out);
  act(tables)();
}
function kv(b, f, ns) {
  const ask = q => api('fns/' + f.id + '/kv', { ns, ...q });
  const pre = input('prefix', '', { placeholder: '用開頭的文字篩選', 'aria-label': '篩選', autocapitalize: 'off', oninput: () => { clearTimeout(pre.t); pre.t = setTimeout(act(load), 300); } }), out = h('div', { class: 'stack' });
  const edit = async key => {
    const v = key === undefined ? {} : await ask({ op: 'get', key });
    if (v.missing) { toast('這個項目已經過期或刪除', true); return load(); }
    if (v.big || v.binary) return dialog(key, h('p', {}, (v.binary ? '這是二進位資料' : '內容太大，不能在這裡編輯') + '，' + bytes(v.size) + '。'));
    const t = h('textarea', { name: 'v', spellcheck: 'false' }); t.value = v.value ?? '';
    await dialog(key === undefined ? '新增項目' : '編輯「' + key + '」', [key === undefined && field('名稱', input('k', '', { required: true, autocapitalize: 'off' })), field('內容', t), field('幾秒後過期（可不填）', input('ttl', '', { type: 'number', min: 60 }), '至少 60 秒。不填就一直保留' + (key === undefined ? '' : '，原本的到期時間也會取消'))],
      { ok: '儲存', wide: true, onok: x => ask({ op: 'put', key: key ?? x.k.value, value: t.value, ttl: +x.ttl.value || 0 }) }) && await load();
  };
  let turn = 0;
  const load = async (cursor = '', before = []) => {
    if (typeof cursor !== 'string') cursor = '';
    const mine = ++turn, r = await ask({ op: 'list', prefix: pre.value, cursor });
    if (mine !== turn) return;
    const keys = [...before, ...r.keys];
    out.replaceChildren(keys.length ? table(['名稱', '到期', ''], keys.map(k => tr(h('span', { class: 'break' }, k.name), k.expiration ? when(k.expiration) : '', { act: [btn('查看', () => edit(k.name), 'sm'), ' ', btn('刪除', () => confirmBox('刪除「' + k.name + '」？', '刪除後無法復原。', '刪除', () => ask({ op: 'delete', key: k.name })).then(x => x && load()), 'sm bad')] }))) : empty(pre.value ? '沒有符合的項目。' : '還沒有資料。'), r.cursor ? h('div', {}, btn('顯示更多', () => load(r.cursor, keys))) : '');
  };
  b.append(h('div', { class: 'row' }, h('div', { style: 'flex:1;min-width:160px' }, pre), btn('新增項目', () => edit()), btn('重新整理', () => load())), out);
  act(load)();
}

// ---- what it printed ----
function log(b, f, ctx) {
  const out = h('pre', { style: 'min-height:200px;max-height:none' }, '');
  let last;
  const load = async () => {
    if (!out.isConnected) return;
    const t = (await api('fns/' + f.id + '/log')).text;
    if (t === last || last !== undefined && String(getSelection()) && out.contains(getSelection().anchorNode)) return;
    const box = out.closest('.body'), end = last === undefined || box.scrollTop + box.clientHeight > box.scrollHeight - 40;
    last = t; out.textContent = t || '還沒有記錄。用 console.log 印出的內容和錯誤會顯示在這裡。';
    if (end) box.scrollTop = 1e9;
  };
  b.append(h('p', { class: 'small dim' }, '每 3 秒更新，顯示最近 400 行。'), out);
  act(load)();
  const t = setInterval(() => { if (!out.isConnected || !ctx.alive()) clearInterval(t); else if (out.offsetParent && !document.hidden) load().catch(() => {}); }, 3000);
}

// ---- settings ----
// A list of lines that can be added and taken out; read gives their values.
function lines(items, make, label, start) {
  const box = h('div', { class: 'stack', style: 'gap:8px' }), all = new Map();
  const add = x => { const l = make(x), row = h('div', { class: 'row', style: 'flex-wrap:nowrap;align-items:flex-start' }, h('div', { class: 'grid2', style: 'flex:1;gap:8px' }, l.show), btn('移除', () => { all.delete(row); row.remove(); }, 'sm bad')); all.set(row, l); box.append(row); return row; };
  for (const x of items || []) add(x);
  return { el: h('div', { class: 'stack', style: 'gap:8px' }, box, h('div', {}, btn(label, async () => { const x = await start(); if (x !== undefined && x !== null) add(x).querySelector('input,select')?.focus(); }, 'sm'))), read: () => [...all.values()].map(l => l.read()).filter(x => x !== null) };
}
const word = (v, label, a = {}) => h('input', { value: v ?? '', autocomplete: 'off', autocapitalize: 'off', spellcheck: 'false', 'aria-label': label, placeholder: label, ...a });
const pickOne = (opts, v, label) => { const e = select('', opts.some(o => o[0] === v) ? opts : [[v, v ? v + '（找不到）' : '請選擇'], ...opts], v); e.setAttribute('aria-label', label); return e; };
const tick = (label, on) => { const e = check('', label, on); return [e, e.querySelector('input')]; };

// Times are in UTC, as with Cloudflare; this turns local ones into them.
const days = ['日', '一', '二', '三', '四', '五', '六'], short = ['SUN', 'MON', 'TUE', 'WED', 'THU', 'FRI', 'SAT'];
const cronDialog = () => {
  const kind = select('kind', [['d', '每天'], ['w', '每週'], ['h', '每小時'], ['m', '每幾分鐘'], ['x', '自己輸入']]), rest = h('div', { class: 'grid2' });
  const draw = () => rest.replaceChildren(...({ d: [field('時間', input('at', '03:00', { type: 'time', required: true }))], w: [field('星期', select('day', days.map((x, i) => [String(i), '星期' + x]), '1')), field('時間', input('at', '03:00', { type: 'time', required: true }))], h: [field('第幾分鐘', input('min', '0', { type: 'number', min: 0, max: 59, required: true }))], m: [field('每幾分鐘', select('n', ['1', '2', '5', '10', '15', '20', '30'].map(x => [x, x]), '5'))], x: [field('Cron 格式', input('cron', '', { required: true, placeholder: '0 19 * * *', autocapitalize: 'off' }), '分 時 日 月 星期，用 UTC 時間')] }[kind.value]));
  kind.onchange = draw; draw();
  return dialog('新增定時', [field('多久執行一次', kind), rest], { ok: '加入', onok: f => {
    const k = kind.value;
    if (k === 'x') return f.cron.value.trim();
    if (k === 'm') return (f.n.value === '1' ? '*' : '*/' + f.n.value) + ' * * * *';
    const t = new Date(); t.setSeconds(0, 0);
    if (k === 'h') { t.setMinutes(+f.min.value); return t.getUTCMinutes() + ' * * * *'; }
    const [hh, mm] = f.at.value.split(':'); t.setHours(+hh, +mm);
    if (k === 'w') t.setDate(t.getDate() + (+f.day.value - t.getDay()));
    return t.getUTCMinutes() + ' ' + t.getUTCHours() + ' * * ' + (k === 'w' ? short[t.getUTCDay()] : '*');
  } });
};
// Says simple times in words; others stay as they are.
function cronWords(c) {
  const [m, H, d, M, w] = c.split(' '), n = /^\d+$/, p = x => String(x).padStart(2, '0');
  if (d !== '*' || M !== '*') return '';
  if (H === '*' && w === '*') { if (m === '*') return '每分鐘'; if (/^\*\/\d+$/.test(m)) return '每 ' + m.slice(2) + ' 分鐘'; if (!n.test(m)) return ''; const t = new Date(); t.setUTCMinutes(+m); return '每小時的第 ' + t.getMinutes() + ' 分'; }
  if (!n.test(m) || !n.test(H)) return '';
  const t = new Date(); t.setUTCHours(+H, +m, 0, 0);
  if (w === '*') return '每天 ' + p(t.getHours()) + ':' + p(t.getMinutes());
  const i = short.indexOf(w.toUpperCase()); if (i < 0) return '';
  t.setUTCDate(t.getUTCDate() + i - t.getUTCDay());
  return '每週' + days[t.getDay()] + ' ' + p(t.getHours()) + ':' + p(t.getMinutes());
}

function settings(b, f, d, shares, save) {
  const dirs = shares.filter(x => !x.locked && !x.lock?.on).map(x => [x.name, x.name]), buckets = d.buckets.map(x => [x.name, x.name]);
  const vars = lines(f.vars, x => { const n = word(x.name, '名稱'), v = word(x.value, x.secret && x.name ? '已儲存，要換再輸入' : '內容', { type: x.secret ? 'password' : 'text', autocomplete: x.secret ? 'new-password' : 'off' }), [s, on] = tick('隱藏內容', x.secret); on.onchange = () => { v.type = on.checked ? 'password' : 'text'; }; return { show: [n, v, s], read: () => ({ name: n.value.trim(), value: v.value, secret: on.checked }) }; }, '新增變數', () => ({}));
  const names = (l, what, name) => lines(l, x => { const n = word(x, '在程式裡的名稱'); return { show: [n], read: () => n.value.trim() || null }; }, '新增 ' + what, () => name);
  const kvs = names(f.kv, 'KV', f.kv?.length ? '' : 'KV'), d1s = names(f.d1, 'D1', f.d1?.length ? '' : 'DB');
  const bs = lines(f.buckets, x => { const n = word(x.bind, '在程式裡的名稱'), p = pickOne(buckets, x.bucket || '', '儲存桶'), [w, rw] = tick('可以寫入和刪除', x.rw); return { show: [n, p, w], read: () => ({ bind: n.value.trim(), bucket: p.value, rw: rw.checked }) }; }, '新增儲存桶', () => { if (!buckets.length) throw new Error(d.s3 ? '還沒有儲存桶，請先到「S3 儲存」建立' : '請先到「S3 儲存」啟用 S3 伺服器並建立儲存桶'); return { bind: 'BUCKET', bucket: buckets[0][0], rw: false }; });
  const ds = lines(f.dirs, x => { const n = word(x.bind, '在程式裡的名稱'), p = pickOne(dirs, x.share || '', '共享資料夾'), sub = word(x.path, '子資料夾（可不填）'), [w, rw] = tick('可以寫入和刪除', x.rw), [q, on] = tick('有新檔案時執行', x.watch); return { show: [n, p, sub, h('div', {}, q, w)], read: () => ({ bind: n.value.trim(), share: p.value, path: sub.value.trim(), rw: rw.checked, watch: on.checked }) }; }, '新增資料夾', () => ({ bind: 'FILES', share: dirs[0]?.[0], path: '', rw: false, watch: false }));
  const cs = lines(f.crons, c => { const w = word(c, 'Cron'), s = h('span', { class: 'small dim', style: 'align-self:center' }), say = () => { s.textContent = cronWords(w.value.trim()); }; w.oninput = say; say(); return { show: [w, s], read: () => w.value.trim() || null }; }, '新增定時', cronDialog);
  const card = (t, hint, ...x) => h('div', { class: 'card' }, h('h3', {}, t), hint && h('p', { class: 'small dim' }, hint), x);
  const form = h('form', { class: 'stack' },
    card('基本', '', h('div', { class: 'grid2' }, field('名稱', input('fname', f.name, { required: true, maxlength: 40 })), field('語言', select('ts', [['', 'JavaScript'], ['1', 'TypeScript']], f.ts ? '1' : '')), field('連接埠', input('port', f.port, { type: 'number', min: 1024, max: 65535, required: true }))),
      check('key', '網址需要金鑰才能使用（建議）', !f.open), h('p', { class: 'small dim' }, '呼叫時在網址後面加 ?key=金鑰，或用標頭 X-Function-Key。關閉後，任何連得到 NAS 的人都能執行。')),
    card('變數', '程式裡用 env.名稱 取得。密碼和金鑰請勾選隱藏，存好後就不再顯示。', vars.el),
    card('KV 和 D1', '用法和 Cloudflare 相同，例如 env.KV.get()、env.DB.prepare()。從這裡移除後資料仍會保留，加回相同的名稱就能再用。', h('span', { class: 'lab' }, 'KV'), kvs.el, h('span', { class: 'lab' }, 'D1'), d1s.el),
    card('檔案', 'NAS 的 S3 儲存桶和資料夾，都用 R2 的寫法存取，例如 env.FILES.get()。權限跟你的帳號相同，沒有加進來的都看不到。勾選「有新檔案時執行」後，新增或修改檔案都會執行 queue()。', h('span', { class: 'lab' }, '儲存桶'), bs.el, h('span', { class: 'lab' }, '資料夾'), ds.el),
    card('定時執行', '時間到就執行 scheduled()。格式和 Cloudflare 相同，用 UTC 時間，旁邊會換算成你的時間。', f.next > 0 && h('p', { class: 'small' }, '下次執行：' + when(f.next)), cs.el),
    card('限制', '', h('div', { class: 'grid2' }, field('記憶體（MB）', input('mem', f.mem, { type: 'number', min: 64, max: 3584, required: true })), field('處理器（%）', input('cpu', f.cpu, { type: 'number', min: 5, max: 800, required: true }), '100 是一個核心'), field('幾秒沒回應就重新啟動', input('secs', f.secs, { type: 'number', min: 5, max: 3600, required: true })), field('資料上限（GB）', input('disk', f.disk, { type: 'number', min: 1, max: 10000, required: true }), '超過就停止'), field('相容日期', input('date', f.date, { type: 'date', max: d.date, required: true }), '和 Cloudflare 的 compatibility_date 相同')),
      check('net', '可以連到網際網路', !f.noNet), h('p', { class: 'small dim' }, '不管有沒有勾選，都連不到 NAS 本身和家裡的網路。')),
    h('div', {}, h('button', { class: 'btn main' }, '儲存設定')));
  form.addEventListener('submit', e => { e.preventDefault(); const v = n => form.elements.namedItem(n); act(() => save({ name: v('fname').value, ts: !!v('ts').value, port: +v('port').value, open: !v('key').checked, vars: vars.read(), kv: kvs.read(), d1: d1s.read(), buckets: bs.read(), dirs: ds.read(), crons: cs.read(), mem: +v('mem').value, cpu: +v('cpu').value, secs: +v('secs').value, disk: +v('disk').value, date: v('date').value, noNet: !v('net').checked }))({ currentTarget: form.querySelector('.btn.main') }); });
  b.append(form);
}

// ---- the key, older versions, deleting ----
function other(b, f, back, again) {
  const key = h('code', { style: 'flex:1' }, '••••••••');
  b.append(!f.open && h('div', { class: 'card' }, h('h3', {}, '金鑰'), h('div', { class: 'row' }, key, btn('顯示', () => { key.textContent = f.key; }, 'sm'), btn('複製', () => copy(f.key), 'sm')), h('div', {}, btn('更換金鑰', () => confirmBox('更換金鑰？', '原本的金鑰和網址會立刻失效，用到的地方都要改。', '更換', () => api('fns/' + f.id + '/key', {})).then(x => x && again('其他')), 'sm'))) || '');
  const list = h('div', {}, h('p', { class: 'dim' }, '讀取中…'));
  b.append(h('div', { class: 'card' }, h('h3', {}, '還原'), h('p', { class: 'small dim' }, '把程式、KV 和 D1 一起改回以前的樣子，設定不會變。來源是「' + f.share + '」的快照，或從備份還原出來的資料夾。'), list),
    h('div', { class: 'card' }, h('h3', {}, '刪除'), h('p', { class: 'small dim' }, '程式、KV 和 D1 會一起刪除。儲存桶和資料夾裡的檔案不受影響。'), h('div', {}, btn('刪除函式', () => typeToConfirm('刪除「' + f.name + '」？', '程式、KV 和 D1 會永久刪除，無法從這個網頁復原。', f.name, '刪除', () => del('fns/' + f.id)).then(x => x && back()), 'bad'))));
  act(async () => {
    const l = await api('fns/' + f.id + '/copies');
    list.replaceChildren(l.length ? table(['時間', '來源', ''], l.map(c => tr(when(c.time), h('span', { class: 'break' }, c.snap ? '快照 ' + c.from : c.from), { act: btn('還原', () => dialog('還原到 ' + when(c.time) + '？', h('p', {}, '現在的程式和資料會被取代。要留著的話，請先建立一份快照。'), { ok: '還原', danger: true, onok: () => job(api('fns/' + f.id + '/restore', c)) }).then(x => x && again('程式')), 'sm') }))) : empty('還沒有可以還原的版本。'));
  })();
}
