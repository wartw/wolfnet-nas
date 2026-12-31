import { h, api, act, btn, bytes, when, del, dialog, confirmBox, job, select, input, span } from './core.js';
import { live, tag, table, tr, empty } from './views.js';

// The snapshots of a shared folder: what each one holds, and what it changed.
const sizeText = s => s.size >= 0 ? bytes(s.size) : s.size === -2 || !s.wait ? '無法計算' : '計算中…';

export function snapshots(x) {
  const box = h('div', { class: 'stack' }), p = 'shares/' + encodeURIComponent(x.name) + '/snapshots';
  // Sizes that are still being measured are filled in as they come. The rows
  // stay, so that none moves away under a click.
  let sizes = new Map(), cells = new Map();
  const load = async () => {
    const l = await api(p); sizes = new Map(l.map(s => [s.name, sizeText(s)]));
    for (const [n, c] of cells) if (sizes.has(n)) c.textContent = sizes.get(n);
    return l.map(({ size, wait, ...s }) => s);
  };
  live(box, load, (l, again) => {
    cells = new Map(l.map(s => [s.name, h('span', { class: 'num', style: 'white-space:nowrap' }, sizes.get(s.name))]));
    return [btn('立即建立快照', async () => { await api(p, {}); again(); }, 'main'),
      l.length ? table(['時間', '占用', ''], l.map(s => tr([when(s.time), ' ', s.auto && tag('自動'), s.ver && tag('檔案變動'), s.left > 0 && [' ', tag('受保護 ' + span(s.left), 'ok')]], cells.get(s.name), { act: h('div', { class: 'row', style: 'justify-content:flex-end' },
        btn('查看修改', () => changes(x, s), 'sm'),
        btn('還原', () => confirmBox('還原到 ' + when(s.time) + '？', '整個資料夾會回到當時的內容。還原前會先為現在的狀態建立快照。' + (x.lock.on ? '這個資料夾有檔案上鎖，所以會還原到新的「還原-日期」資料夾。' : ''), '還原', () => job(api(p + '/' + s.name + '/restore', {}))), 'sm'),
        !(s.left > 0) && btn('刪除', async () => { await del(p + '/' + s.name); again(); }, 'sm bad')) }))) : empty('還沒有快照。要定時建立，請到「備份與排程」。')];
  });
  return dialog('「' + x.name + '」的快照', [h('p', { class: 'small dim' }, '「占用」是只有這份快照還留著的資料，也就是單獨刪除它能空出多少空間。和其他快照或現在的檔案共用的部分不算在內。'),
    h('p', { class: 'small dim' }, 'Windows 使用者也能在資料夾按右鍵，從「以前的版本」打開快照。'), box], { wide: true });
}

const kinds = { new: ['新增', 'ok'], mod: ['修改', 'warn'], del: ['刪除', 'bad'], move: ['改名或移動', ''] };
// The names of snapshots are times: GMT-2026.12.30-02.32.41
const timeOf = n => { const m = /^GMT-(\d+)\.(\d+)\.(\d+)-(\d+)\.(\d+)\.(\d+)$/.exec(n); return m ? when(Date.UTC(+m[1], m[2] - 1, +m[3], +m[4], +m[5], +m[6]) / 1000) : ''; };

function changes(x, s) {
  const p = 'shares/' + encodeURIComponent(x.name) + '/snapshots/' + s.name + '/changes', box = h('div', { class: 'stack' }), about = h('p', { class: 'small', role: 'status' });
  const chips = h('div', { class: 'chips', role: 'group', 'aria-label': '修改的種類' }), list = h('div', { class: 'stack' }), notes = h('div', { class: 'stack' });
  const find = input('q', '', { type: 'search', placeholder: '搜尋檔名', 'aria-label': '搜尋檔名' });
  const by = select('by', [['', '和前一份快照比'], ['now', '和現在的內容比']], '', { 'aria-label': '比較的對象', onchange: () => start() });
  let r = null, kind = '', turn = 0, wait = 0;
  const say = (t, bad) => { about.textContent = t; about.className = 'small' + (bad ? ' note bad' : ''); };
  const fail = e => { chips.hidden = find.hidden = true; list.replaceChildren(h('div', {}, btn('再比較一次', start, 'sm'))); say(e.message, true); };
  const ask = skip => api(p + '?' + new URLSearchParams({ id: r.id, kind, q: find.value.trim(), skip }));

  const stop = () => { turn++; clearTimeout(wait); if (r?.state === 'running') del(p + '?id=' + r.id).catch(() => {}); };

  async function start() {
    stop();
    const me = turn;
    r = null; kind = ''; find.value = ''; chips.hidden = find.hidden = true; list.replaceChildren(); notes.replaceChildren(); say('正在比較…');
    try {
      let a = await api(p, { now: by.value === 'now' });
      if (me !== turn) { if (a.state === 'running') del(p + '?id=' + a.id).catch(() => {}); return; }
      while (me === turn && box.isConnected) {
        r = a;
        if (a.state !== 'running') return show();
        say('正在比較…' + (a.found ? '已經找到 ' + a.found.toLocaleString() + ' 項' : '修改很多時需要幾分鐘。關閉這個視窗就會停止'));
        await new Promise(z => setTimeout(z, 1000));
        if (me === turn && box.isConnected) a = await ask(0);
      }
    } catch (e) { if (me === turn) fail(e); }
  }
  function show() {
    if (r.state === 'failed') return fail(new Error(r.error));
    if (r.state === 'first') return say('這是最早的一份快照，沒有前一份可以比較。可以改選「和現在的內容比」。');
    say(r.to ? timeOf(r.from) + ' 到 ' + timeOf(r.to) + ' 之間的修改。' : timeOf(r.from) + ' 到現在的修改。還原這份快照會把這些修改都改回去。');
    notes.replaceChildren(...[r.more && '修改太多，只列出找到的前 ' + r.found.toLocaleString() + ' 項。',
      r.attr > 0 && '另外有 ' + r.attr.toLocaleString() + ' 個檔案只改了權限，內容沒變。'].filter(Boolean).map(t => h('p', { class: 'small dim' }, t)));
    chips.hidden = find.hidden = !r.found;
    draw(r);
  }
  function draw(a) {
    chips.replaceChildren(...[['', '全部', r.found], ...Object.entries(kinds).map(([k, [n]]) => [k, n, r.counts?.[k] || 0])].filter(([k, , n]) => !k || n).map(([k, n, c]) => h('button', { type: 'button', class: 'chip' + (k === kind ? ' on' : ''), 'aria-pressed': String(k === kind), onclick: act(() => { kind = k; return search(); }) }, n + ' ' + c.toLocaleString())));
    if (!a.list.length) return list.replaceChildren(empty(r.found ? '沒有符合的檔案。' : '沒有檔案被新增、修改或刪除。'));
    const t = table(['修改', '檔案', '大小'], a.list.map(row)), more = h('div', {});
    let n = a.list.length;
    const left = total => more.replaceChildren(...(n < total ? [btn('再顯示一些（還有 ' + (total - n).toLocaleString() + ' 項）', async () => { const me = turn, b = await ask(n); if (me !== turn) return; t.querySelector('tbody').append(...b.list.map(row)); n += b.list.length; left(b.list.length ? b.total : n); }, 'sm')] : []));
    left(a.total);
    list.replaceChildren(t, more);
  }
  async function search() { const me = ++turn, a = await ask(0); if (me === turn) draw(a); }
  find.addEventListener('input', () => { clearTimeout(wait); wait = setTimeout(act(search), 300); });
  find.addEventListener('keydown', e => { if (e.key === 'Enter') e.preventDefault(); });
  const name = (f, dir) => f.replace(/[\u0000-\u001f\u007f]/g, '�') + (dir ? '/' : '');
  const row = c => tr(h('span', { style: 'white-space:nowrap' }, tag(kinds[c.kind][0], kinds[c.kind][1])),
    h('span', { class: 'break' }, c.kind === 'move' ? [name(c.old, c.dir), ' → ', name(c.path, c.dir)] : name(c.path, c.dir), c.to && h('div', { class: 'small dim' }, '在回收桶'), c.kind === 'move' && c.mod && h('div', { class: 'small dim' }, '內容也改了')),
    h('span', { class: 'small num', style: 'white-space:nowrap' }, c.dir ? '資料夾' : c.kind === 'del' ? bytes(c.was) : c.kind !== 'new' && c.was >= 0 && c.size >= 0 && c.was !== c.size ? bytes(c.was) + ' → ' + bytes(c.size) : bytes(c.size)));
  box.append(by, about, chips, find, list, notes);
  const d = dialog(when(s.time) + ' 的快照改了什麼', box, { wide: true });
  start();
  return d.finally(stop);
}
