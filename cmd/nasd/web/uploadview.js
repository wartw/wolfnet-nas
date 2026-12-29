// What the person sees of the uploads: a strip at the bottom right of the
// desktop, and on a phone a button at the top that opens the same list.
import { h, btn, bytes } from './core.js';
import { batches, now, onUploads, busy, totals, percent, clear, cancel, cancelBatch, cancelAll, retry } from './uploads.js';

const num = n => n.toLocaleString(), FEW = 12, MANY = 50;
const phone = () => matchMedia('(max-width:720px)').matches;
const attr = (e, k, v) => { if (e.getAttribute(k) !== String(v)) e.setAttribute(k, v); };
const text = (e, t) => { if (e.textContent !== t) e.textContent = t; };
// Puts the children in this order and moves only what is out of place, so that
// a button does not vanish under the finger.
function lay(box, want) {
  want.forEach((e, i) => { if (box.children[i] !== e) box.insertBefore(e, box.children[i] || null); });
  while (box.children.length > want.length) box.lastChild.remove();
}
function meter(label) {
  const i = h('i', { style: 'width:0' }), el = h('div', { class: 'meter', role: 'progressbar', 'aria-label': label, 'aria-valuemin': 0, 'aria-valuemax': 100 }, i);
  return { el, to: (p, bad) => { i.style.width = p + '%'; attr(el, 'aria-valuenow', p); el.classList.toggle('bad', !!bad); } };
}
const remain = s => s < 60 ? '剩不到 1 分鐘' : s < 3600 ? '約剩 ' + Math.ceil(s / 60) + ' 分鐘' : '約剩 ' + (s / 3600).toFixed(1) + ' 小時';

// ---- what is said ----
export function tell(t = totals()) {
  if (busy()) {
    if (now.held) return '上傳暫停，登入後會自動接著傳';
    if (now.off) return '連線中斷，恢復後會自動接著傳';
    const act = batches.filter(b => b.phase !== 'end');
    if (act.every(b => b.phase === 'scan')) return '正在讀取資料夾，找到 ' + num(act.reduce((n, b) => n + b.items.length, 0)) + ' 個檔案';
    if (act.every(b => b.phase === 'scan' || b.phase === 'check')) return '正在準備上傳';
    if (act.every(b => b.phase === 'ask')) return '等你選擇怎麼處理';
    return '正在上傳　' + num(t.ok) + '／' + num(t.files) + ' 個';
  }
  const n = batches.reduce((n, b) => n + b.n.ok, 0);
  return t.bad ? '有 ' + num(t.bad) + ' 個沒有傳成功' : n ? '已上傳 ' + num(n) + ' 個檔案' : '上傳已結束';
}
const detail = t => !busy() ? '' : [t.pct + '%', bytes(t.sent) + '／' + bytes(t.size), t.speed > 0 && bytes(t.speed) + '/s', t.speed > 0 && t.size > t.sent && remain((t.size - t.sent) / t.speed)].filter(Boolean).join('　');
function tellBatch(b) {
  const n = b.n;
  switch (b.phase) {
    case 'scan': return '正在讀取資料夾，找到 ' + num(b.items.length) + ' 個檔案';
    case 'check': return b.note || '正在檢查同名檔案';
    case 'ask': return '等你選擇怎麼處理';
    case 'go': return num(n.ok) + '／' + num(n.ok + n.run + n.wait) + ' 個　' + bytes(b.sent) + '／' + bytes(b.size) + (n.bad ? '　' + num(n.bad) + ' 個失敗' : '');
  }
  if (b.error) return b.error;
  return [n.ok && '已上傳 ' + num(n.ok) + ' 個', n.skip && '略過 ' + num(n.skip) + ' 個', n.stop && '取消 ' + num(n.stop) + ' 個', n.bad && num(n.bad) + ' 個失敗', !b.items.length && b.dirs.length && '已建立空資料夾'].filter(Boolean).join('，') || '沒有檔案';
}
function tellItem(it) {
  switch (it.s) {
    case 'wait': return it.b.to ? '等其他上傳完成' : '等待中';
    case 'run': return it.note || (it.sent >= it.size && it.size ? 'NAS 正在寫入' : bytes(it.sent) + '／' + bytes(it.size) + (it.speed.v ? '　' + bytes(it.speed.v) + '/s' : '') + (it.from ? '　從 ' + bytes(it.from) + ' 接著傳' : ''));
    case 'ok': return '完成'; case 'skip': return '已略過'; case 'stop': return '已取消';
  }
  return it.why;
}

// ---- the list ----
function itemRow(it) {
  const note = h('div', { class: 'small dim num break' }), m = meter(it.name), no = btn('取消', () => cancel(it), 'sm'), again = btn('重試', () => retry(it.b, it), 'sm');
  const el = h('div', { class: 'up-item' }, h('div', { class: 'up-line' }, h('div', { class: 'up-name' }, h('div', { class: 'small break' }, it.name), note), no, again), m.el);
  return { el, draw() {
    text(note, tellItem(it)); note.classList.toggle('up-bad', it.s === 'bad');
    m.el.hidden = it.s !== 'run'; m.to(it.size ? Math.floor(it.sent / it.size * 100) : 0);
    no.hidden = !(it.s === 'wait' || it.s === 'run' && !it.fixed); again.hidden = it.s !== 'bad' && it.s !== 'stop';
  } };
}
function batchCard(b, goto) {
  const rows = new Map(), title = h('b', { class: 'break' }), note = h('div', { class: 'small num break' }), m = meter('這一批的進度'), list = h('div', { class: 'up-items' }), more = h('div', { class: 'small dim' });
  const no = btn('全部取消', () => cancelBatch(b), 'sm'), again = btn('重試', () => retry(b), 'sm');
  const el = h('section', { class: 'up-batch' }, h('div', { class: 'up-line' }, h('div', { class: 'up-name' }, title, b.dir && h('div', { class: 'small' }, '到 ', h('button', { type: 'button', class: 'up-to break', title: '開啟這個資料夾', onclick: () => goto(b.dir) }, b.dir)), note), no, again), m.el, list, more);
  return { el, draw() {
    const on = b.phase !== 'end', one = b.items.length === 1 && !b.error && (b.phase === 'go' || !on);
    text(title, one && !b.to ? '' : b.title || '上傳'); title.hidden = one && !b.to;
    note.hidden = m.el.hidden = one; text(note, tellBatch(b)); note.classList.toggle('up-bad', !!b.error);
    m.to(on ? percent(b.sent, b.size, b.n.ok, b.n.ok + b.n.run + b.n.wait) : 100, b.error || b.n.bad); m.el.hidden ||= !on;
    no.hidden = !on || one; again.hidden = on || one || !(b.error || b.n.bad || b.n.stop);
    let show = [], rest = 0;
    if (b.phase === 'go' || !on && !b.error) {
      if (b.items.length <= FEW) show = b.items;
      else { // thousands of lines would stop the page
        let bad = 0;
        const run = []; for (const it of b.items) if (it.s === 'run') run.push(it); else if (it.s === 'bad' && bad++ < MANY) show.push(it);
        show.unshift(...run); rest = b.n.wait; if (bad > MANY) rest = -(bad - MANY);
      }
    }
    for (const it of rows.keys()) if (!show.includes(it)) rows.delete(it);
    lay(list, show.map(it => { let r = rows.get(it); if (!r) rows.set(it, r = itemRow(it)); r.draw(); return r.el; }));
    text(more, rest > 0 ? '還有 ' + num(rest) + ' 個等待中' : rest < 0 ? '還有 ' + num(-rest) + ' 個失敗' : ''); more.hidden = !rest;
  } };
}

// The strip, the button for a phone and the entry in the main menu. They are
// made again after each login; the uploads stay.
let off = null, sheet = null;
document.addEventListener('signed-out', () => sheet?.close());
export function uploadBar({ go, resized }) {
  off?.();
  const cards = new Map(), list = h('div', { class: 'up-list', tabindex: '-1' });
  const goto = dir => { sheet?.close(); go(dir); };
  const head = (...extra) => {
    const t1 = h('b', { class: 'break' }), t2 = h('div', { class: 'small num' }), m = meter('全部上傳的進度');
    const no = btn('全部取消', () => cancelAll(), 'sm'), again = btn('重試', () => { for (const b of [...batches]) if (b.phase === 'end' && (b.error || b.n.bad)) retry(b); }, 'sm'), wipe = btn('清除', () => clear(), 'sm');
    return { el: h('div', { class: 'up-head' }, h('div', { class: 'up-line' }, h('div', { class: 'up-name' }, t1, t2), again, no, wipe, extra), m.el), draw(t) {
      text(t1, tell(t)); text(t2, detail(t)); t2.hidden = !t2.textContent; m.to(t.pct, t.bad && !busy());
      no.hidden = !busy(); again.hidden = busy() || !t.bad; wipe.hidden = busy();
    } };
  };
  let open = false;
  try { open = localStorage.getItem('nas-uploads-open') === '1'; } catch { /* closed at first */ }
  const fold = h('button', { type: 'button', class: 'btn sm up-fold', onclick: () => { open = !open; try { localStorage.setItem('nas-uploads-open', open ? '1' : ''); } catch { /* only until the page closes */ } draw(); } });
  const h1 = head(fold), box = h('div', { class: 'up-pop', hidden: true });
  const strip = h('aside', { class: 'ups', hidden: true, 'aria-label': '上傳進度' }, box, h1.el);
  const chip = h('button', { type: 'button', class: 'upchip', hidden: true, 'aria-haspopup': 'dialog', onclick: show });

  function show() {
    if (!phone()) { open = true; return draw(); }
    if (sheet) return;
    const h2 = head(), d = sheet = h('dialog', { class: 'up-sheet' }, h('form', { method: 'dialog', onsubmit: e => e.preventDefault() }, h('header', {}, h('h2', {}, '上傳進度')), h('div', { class: 'in' }, h2.el, list), h('footer', {}, btn('關閉', () => d.close()))));
    d.head = h2;
    d.addEventListener('close', () => { sheet = null; d.remove(); if (!busy() && !totals().bad) clear(); draw(); });
    document.body.append(d); draw(); d.showModal();
  }
  function draw() {
    const any = batches.length > 0, t = totals();
    if (!any) sheet?.close();
    if (strip.hidden === any) { strip.hidden = !any; resized(); }
    chip.hidden = !any;
    if (!any) { cards.clear(); list.replaceChildren(); return; }
    h1.draw(t); sheet?.head.draw(t);
    text(chip, now.held || now.off && busy() ? '上傳暫停' : busy() ? '上傳 ' + t.pct + '%' : t.bad ? '上傳有問題' : '上傳完成');
    chip.style.setProperty('--up', (busy() ? t.pct : 100) + '%'); chip.classList.toggle('bad', !busy() && t.bad > 0);
    text(fold, open ? '收合' : '詳細'); attr(fold, 'aria-expanded', open);
    if (!sheet && box.firstChild !== list) box.append(list);
    box.hidden = !open;
    if (!open && !sheet) return; // nobody looks at the list
    for (const b of cards.keys()) if (!batches.includes(b)) cards.delete(b);
    lay(list, [...batches].reverse().map(b => { let c = cards.get(b); if (!c) cards.set(b, c = batchCard(b, goto)); c.draw(); return c.el; }));
  }
  off = onUploads(draw);
  draw();
  return { strip, chip, entry: () => batches.length > 0 && [busy() ? '上傳進度：' + totals().pct + '%' : tell(), show] };
}
