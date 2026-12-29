// The logs: what happened, what people did, running jobs and the journal of
// the system. The NAS searches everything it keeps; the page only shows a part.
import { h, api, act, btn, when, input, select } from './core.js';
import { live, tag, empty, menu } from './views.js';

const lv = { info: ['資訊', ''], warn: ['注意', 'warn'], error: ['錯誤', 'bad'] };
const cats = { security: '登入與安全', storage: '儲存空間與硬碟', share: '共享與檔案服務', backup: '備份與快照', update: '更新', app: '應用程式與虛擬機', net: '網路', system: '系統' };
const units = [['', '全部服務'], ['nasd', 'NAS 系統'], ['smbd', 'SMB'], ['nfs-server', 'NFS'], ['nas-s3', 'S3'], ['nas-tailscale', 'Tailscale'], ['docker', 'Docker'], ['ssh', 'SSH 與 SFTP'], ['vsftpd', 'FTP'], ['kernel', '核心']];
const levels = [['', '所有等級'], ['bad', '錯誤和注意'], ['error', '只看錯誤'], ['warn', '只看注意'], ['info', '只看資訊']];
const spans = [['', '所有日期'], ['1', '今天'], ['7', '最近 7 天'], ['30', '最近 30 天'], ['own', '選日期…']];
const second = t => new Date(t).toLocaleString('zh-TW', { dateStyle: 'short', timeStyle: 'medium', hour12: false });
const num = n => n.toLocaleString('zh-TW');

// Days begin at midnight where the person is, like the times on the page.
function days(f) {
  const day = (s, add) => { const [y, m, d] = s.split('-').map(Number); return new Date(y, m - 1, d + add).getTime() / 1000; };
  if (f.span === 'own') return { from: f.from && day(f.from, 0), to: f.to && day(f.to, 1) };
  if (!f.span) return {};
  const t = new Date();
  return { from: new Date(t.getFullYear(), t.getMonth(), t.getDate() - f.span + 1).getTime() / 1000 };
}
const query = (f, more) => new URLSearchParams(Object.entries({ q: f.q.trim(), level: f.level, cat: f.cat, user: f.user, ...days(f), ...more }).filter(x => x[1] || x[1] === 0));

// The row with the conditions. It stays while the list below changes, so
// nobody loses what they are typing. f keeps the conditions, set fills them in.
function bar(f, find, extra) {
  const start = { ...f };
  delete start.unit; // where to look is not a condition
  let wait;
  const now = () => { clearTimeout(wait); reset.hidden = Object.keys(start).every(k => f[k] === start[k]); find(); };
  const q = input('q', f.q, { type: 'search', placeholder: extra.hint, 'aria-label': '搜尋', maxlength: 500, enterkeyhint: 'search', autocapitalize: 'off', spellcheck: 'false' });
  q.addEventListener('input', () => { f.q = q.value; clearTimeout(wait); wait = setTimeout(now, extra.pause); });
  q.addEventListener('keydown', e => { if (e.key === 'Enter' && !e.isComposing) { e.preventDefault(); f.q = q.value; now(); } });
  const pick = (k, l, label) => { const s = select(k, l, f[k], { 'aria-label': label, onchange: () => { f[k] = s.value; if (k === 'span') own.hidden = s.value !== 'own'; now(); } }); return s; };
  const date = (k, label) => { const i = input(k, f[k], { type: 'date', 'aria-label': label }); i.addEventListener('change', () => { if (i.value && i.value < '2000') return; f[k] = i.value; now(); }); return i; }; // the year is still being typed
  const d1 = date('from', '開始日期'), d2 = date('to', '結束日期'), own = h('div', { class: 'log-days', hidden: f.span !== 'own' }, d1, '到', d2);
  const picks = [...extra.picks.map(p => pick(...p)), pick('span', spans, '日期'), pick('level', levels, '等級')];
  const reset = btn('清除條件', () => { Object.assign(f, start); q.value = f.q; d1.value = f.from; d2.value = f.to; own.hidden = true; for (const s of picks) s.value = f[s.name]; now(); });
  reset.hidden = true;
  const row = h('form', { class: 'log-bar', role: 'search', onsubmit: e => { e.preventDefault(); now(); } }, q, picks[0], picks.slice(1), own, reset);
  return { row, now, select: k => picks.find(s => s.name === k) };
}
const fresh = () => ({ q: '', span: '', from: '', to: '', level: '', cat: '', user: '' });

// The newest answer wins, and an older question is called off.
function asker() {
  let c;
  return async (path, keep) => {
    if (keep && c) return null; // somebody waits for an answer already
    c?.abort();
    const me = c = new AbortController();
    try { const r = await api(path, undefined, undefined, me.signal); return me === c ? r : null; }
    catch (e) { if (me.signal.aborted) return null; throw e; }
    finally { if (me === c) c = null; }
  };
}

// ops: only what people did, with their names in front.
function events(body, ops) {
  const f = fresh(), ask = asker(), note = h('p', { class: 'small dim', role: 'status' }), list = h('ul', { class: 'log-list' }), box = h('div', { class: 'log-box' }, list), chips = h('div', { class: 'log-cats', role: 'group', 'aria-label': '分類' });
  let last = '', first, seen = new Set(), names = '';
  const row = e => {
    const own = ops && e.user && e.msg.startsWith(e.user) ? e.msg.slice(e.user.length).replace(e.ip ? '（' + e.ip + '）' : '', '').trim() : e.msg;
    return h('li', {}, h('span', { class: 'small num' }, when(e.t)), h('span', {}, tag(...(lv[e.level] || lv.info))), h('span', { class: 'small dim' }, cats[e.cat] || cats.system),
      h('span', { class: 'msg' }, ops && [h('b', {}, e.user), e.ip && h('span', { class: 'small dim' }, '（' + e.ip + '）'), ' '], own));
  };
  const more = btn('載入更早的', async () => { const r = await ask('logs?' + query(f, { ops: ops && 1, before: last })); if (r) put(r, false); });
  const counts = r => {
    const all = Object.values(r.cats).reduce((a, b) => a + b, 0), had = chips.contains(document.activeElement) && document.activeElement.dataset.cat, x = chips.scrollLeft;
    chips.replaceChildren(...[['', '全部'], ...Object.entries(cats)].map(([k, n]) => { const n1 = k ? r.cats[k] || 0 : all; return h('button', { type: 'button', 'data-cat': k, 'aria-pressed': String(f.cat === k), class: n1 ? '' : 'none', onclick: () => { f.cat = f.cat === k ? '' : k; b.now(); } }, n, h('span', { class: 'num' }, num(n1))); }));
    chips.scrollLeft = x;
    if (had !== false && had !== undefined) [...chips.children].find(c => c.dataset.cat === had)?.focus({ preventScroll: true });
    const t = r.total === r.all ? '共 ' + num(r.all) + ' 筆' : '符合 ' + num(r.total) + ' 筆，全部有 ' + num(r.all) + ' 筆';
    if (note.textContent !== t) note.textContent = t; // it is read out loud when it changes
    // The list of accounts grows; it is left alone while it is open.
    if (ops && names !== String(r.users) && document.activeElement !== b.select('user')) {
      const s = b.select('user'); names = String(r.users);
      s.replaceChildren(...[['', '所有帳號'], ...(r.users || []).map(u => [u, u])].map(([v, l]) => h('option', { value: v, selected: v === f.user }, l)));
    }
  };
  const put = (r, anew) => {
    if (anew) { seen = new Set(); list.replaceChildren(); first = undefined; }
    list.append(...r.items.filter(e => !seen.has(e.id)).map(e => { seen.add(e.id); return row(e); }));
    last = r.items.at(-1)?.id || last; if (anew) first = r.items[0]?.id;
    more.hidden = !r.more; box.hidden = !list.children.length; none.hidden = !box.hidden;
    none.textContent = r.all ? '沒有符合的記錄。' : '還沒有記錄。';
    counts(r);
  };
  const none = empty('');
  none.hidden = true;
  const find = act(async () => { const r = await ask('logs?' + query(f, { ops: ops && 1 })); if (r) put(r, true); });
  // What is new goes on top. What is there stays, so a place in the list or a
  // marked text is not lost.
  const look = async () => {
    const r = await ask('logs?' + query(f, { ops: ops && 1 }), true).catch(() => null);
    if (!r) return;
    const n = r.items.findIndex(e => e.id === first);
    if (n < 0) return put(r, true);
    list.prepend(...r.items.slice(0, n).map(e => { seen.add(e.id); return row(e); }));
    first = r.items[0].id; counts(r);
  };
  const b = bar(f, find, { hint: ops ? '搜尋帳號、IP 或做了什麼' : '搜尋內容、帳號或 IP', pause: 250, picks: ops ? [['user', [['', '所有帳號']], '帳號']] : [] });
  body.append(b.row, chips, note, box, none, h('div', {}, more)); more.hidden = box.hidden = true;
  find();
  let at = performance.now();
  const soon = () => { if (box.isConnected && note.offsetParent !== null && !document.hidden) { at = performance.now(); look(); } };
  document.addEventListener('nas-changed', soon);
  const timer = setInterval(() => { if (!box.isConnected) { clearInterval(timer); document.removeEventListener('nas-changed', soon); } else if (performance.now() - at > 15000) soon(); }, 1000);
}

function journal(body) {
  const f = { ...fresh(), unit: 'nasd' }, ask = asker(), note = h('p', { class: 'small dim', role: 'status' }), list = h('ul', { class: 'log-list sys' }), box = h('div', { class: 'log-box' }, list), none = empty('沒有符合的記錄。');
  let next = '';
  const row = e => h('li', {}, h('span', { class: 'small num' }, second(e.t / 1000)), h('span', {}, tag(...lv[e.level])), h('span', { class: 'small dim who' }, e.who), h('span', { class: 'msg' }, e.msg));
  const get = async anew => {
    if (anew) { next = ''; note.textContent = '搜尋中…'; more.hidden = true; }
    let r;
    try { r = await ask('journal?' + query(f, { unit: f.unit, next })); } catch (e) { note.textContent = ''; throw e; }
    if (!r) return;
    if (anew) list.replaceChildren();
    list.append(...r.items.map(row)); next = r.next || ''; more.hidden = !next;
    const n = list.children.length;
    box.hidden = !n; none.hidden = !!n || r.slow;
    note.textContent = r.slow ? '記錄太多，10 秒內沒有找完' + (n ? '，先顯示找到的 ' + num(n) + ' 筆' : '') + '。請選較短的日期或一種服務。' : !n ? '' : next ? '顯示最近的 ' + num(n) + ' 筆，還有更早的' : '共 ' + num(n) + ' 筆';
  };
  const more = btn('載入更早的', () => get(false));
  const b = bar(f, act(() => get(true)), { hint: '搜尋內容', pause: 600, picks: [['unit', units, '服務']] });
  body.append(b.row, note, box, none, h('div', {}, more)); box.hidden = none.hidden = more.hidden = true;
  b.now();
}

const jobs = b => live(b, () => api('jobs'), l => l.length ? l.map(j => h('details', { class: 'card', open: j.state === 'running' }, h('summary', {}, j.title + ' ', tag({ running: '執行中', done: '完成', failed: '失敗' }[j.state], { running: 'warn', done: 'ok', failed: 'bad' }[j.state]), h('span', { class: 'small dim' }, ' ' + when(j.start))), j.error && h('p', { class: 'note bad break' }, j.error), h('pre', {}, j.log || '沒有輸出'))) : empty('開機後還沒有執行過工作。'));

export function logs(body, ctx) {
  const tabs = [['事件', b => events(b)], ['操作記錄', b => events(b, true)]];
  if (ctx.me.admin) tabs.push(['工作進度', jobs], ['系統記錄', journal]);
  menu(body, tabs);
}
