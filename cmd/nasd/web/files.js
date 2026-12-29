import { menuAt, h, api, del, act, btn, bytes, when, icon, input, field, dialog, confirmBox, toast, copy, secretRow, select, check, confirmLock, span } from './core.js';

const kind = n => { const e = n.split('.').pop().toLowerCase();
  if (['jpg', 'jpeg', 'png', 'gif', 'webp', 'avif', 'bmp'].includes(e)) return 'image';
  if (['mp4', 'm4v', 'webm', 'mov', 'mkv'].includes(e)) return 'film';
  if (['mp3', 'flac', 'm4a', 'ogg', 'wav'].includes(e)) return 'audio';
  if (['pdf', 'txt', 'md', 'log', 'json', 'yml', 'yaml', 'csv', 'ini', 'conf', 'sh', 'py', 'go', 'js', 'css', 'srt'].includes(e)) return 'doc';
  return ''; };
const q = (op, o) => '/api/files/' + op + '?' + new URLSearchParams(o);

export const files = { id: 'files', name: '檔案', icon: 'folder', color: '#b26a00', width: 980, render };

function render(body, ctx) {
  let cur = '/', data = { entries: [] }, sel = new Set(), clip = null, found = null, anchor = null, ear = null, stale = false, boxing = false;
  const crumbs = h('div', { class: 'crumbs' }), tools = h('div', { class: 'row' }), list = h('div', { class: 'files', tabindex: '0', 'aria-label': '檔案清單' }), prog = h('div', { class: 'stack' });
  const pick = h('input', { type: 'file', multiple: true, hidden: true, onchange: () => { upload([...pick.files].map(f => [f, f.name])); pick.value = ''; } });
  const find = input('q', '', { type: 'search', placeholder: '搜尋檔名', style: 'width:170px', 'aria-label': '搜尋檔名', onkeydown: act2(e => e.key === 'Enter' && search()) });
  function act2(fn) { return e => Promise.resolve(fn(e)).catch(x => toast(x.message, true)); }
  body.append(crumbs, h('div', { class: 'row between' }, tools, find), prog, list, pick);

  async function go(p) { data = await api('files/list?' + new URLSearchParams({ path: p })); const moved = cur !== data.path || !ear; cur = data.path; sel.clear(); anchor = null; found = null; draw(); if (moved) listen(); }
  // The same folder again, because something changed in it. What is selected stays.
  let again = 0, pressed = 0;
  async function refresh() {
    if (!ctx.alive() || found) return;
    if (document.hidden || boxing || body.offsetParent === null) { stale = true; return; }
    stale = false;
    const p = cur, d = await api('files/list?' + new URLSearchParams({ path: p })).catch(e => e.status === 404 ? null : undefined);
    if (p !== cur || found || d === undefined) return;
    if (!d) return go('/');
    if (JSON.stringify(d) === JSON.stringify(data)) return;
    if (boxing || Date.now() - pressed < 1000) { stale = true; return; } // a row must not vanish under a click
    data = d;
    const have = new Set(d.entries.map(e => e.path));
    for (const x of [...sel]) if (!have.has(x)) sel.delete(x);
    draw();
  }
  async function listen() {
    ear?.abort();
    const c = ear = new AbortController();
    for (let wait = 1000; ctx.alive() && !c.signal.aborted;) {
      if (cur !== '/') try {
        const r = await fetch(q('watch', { path: cur }), { headers: { 'X-NAS': '1' }, signal: c.signal });
        if (r.ok) for (const rd = r.body.getReader(), dec = new TextDecoder(); ;) {
          const { done, value } = await rd.read();
          if (done || !ctx.alive()) { c.abort(); if (done && ctx.alive()) { ear = null; setTimeout(listen, 1000); } return; }
          const t = dec.decode(value);
          if (t.includes('changed') || t.includes('ready') && wait > 1000) { clearTimeout(again); again = setTimeout(refresh, 80); }
          if (t.includes('ready')) wait = 1000;
        }
      } catch { /* again below */ }
      if (c.signal.aborted) return;
      await new Promise(x => setTimeout(x, wait)); wait = Math.min(wait * 2, 15000);
      if (cur === '/') { wait = 5000; refresh(); }
    }
  }
  ctx.every(1000, () => { if (stale) refresh(); });
  async function search() {
    const v = find.value.trim(); if (!v) return go(cur);
    const r = await api('files/search?' + new URLSearchParams({ path: cur, q: v })); found = r; sel.clear(); draw();
  }
  const op = async (o, paths, extra = {}) => { await api('files/op', { op: o, paths, ...extra }); await go(cur); };
  const chosen = () => [...sel];

  function draw() {
    const parts = cur.split('/').filter(Boolean);
    crumbs.replaceChildren(h('button', { onclick: act(() => go('/')) }, '所有資料夾'), ...parts.flatMap((p, i) => ['/', h('button', { onclick: act(() => go('/' + parts.slice(0, i + 1).join('/'))) }, p)]));
    const rows = found ? found.entries : data.entries;
    list.replaceChildren(...rows.map(row));
    if (!rows.length) list.append(h('p', { class: 'note' }, found ? '找不到符合的檔案。' : cur === '/' ? (ctx.me.admin ? '還沒有共享資料夾。請先到「儲存空間」建立磁碟區，再到「共享資料夾」新增。' : '目前沒有你能開啟的資料夾，請聯絡管理員。') : data.rw ? '這裡是空的。按「上傳」或把檔案拖進來。' : '這裡是空的。'));
    if (found?.partial) list.append(h('p', { class: 'note' }, '結果太多或搜尋太久，只顯示一部分。'));
    mark();
  }
  // Shows what is selected. The rows stay, so that the second click of a double
  // click meets the same one.
  function mark() {
    for (const e of list.children) if (e.dataset.path) { const on = sel.has(e.dataset.path), c = e.querySelector('input'); e.classList.toggle('sel', on); if (c) c.checked = on; }
    const rw = data.rw && !found, some = sel.size > 0;
    tools.replaceChildren(...[
      rw && !some && btn('上傳', () => pick.click(), 'main'),
      rw && !some && btn('新資料夾', newFolder),
      rw && !some && clip && btn((clip.op === 'copy' ? '貼上 ' : '移到這裡 ') + clip.paths.length + ' 個', paste),
      some && h('span', {}, '已選 ' + sel.size + ' 個'),
      !some && !found && data.versions && btn('找回刪除的檔案', () => older({ name: cur.split('/').pop(), path: cur }, true)),
      some && btn('下載', () => download(chosen())),
      some && btn('複製', () => { clip = { op: 'copy', paths: chosen() }; sel.clear(); mark(); toast('到目的資料夾按「貼上」'); }),
      some && data.rw && btn('移動', () => { clip = { op: 'move', paths: chosen() }; sel.clear(); mark(); toast('到目的資料夾按「移到這裡」'); }),
      some && data.rw && !found && btn('壓縮', () => pack(chosen())),
      sel.size === 1 && data.rw && !found && arcExt(chosen()[0]) && btn('解壓縮', () => unpack(entry(chosen()[0]))),
      some && data.rw && btn('刪除', () => removeAll(chosen()), 'bad'),
      some && data.rw && btn('上鎖', () => lockAll(chosen())),
      some && btn('取消選取', () => { sel.clear(); mark(); }),
    ].filter(Boolean));
  }
  function row(e) {
    const top = cur === '/' && !found, k = kind(e.name);
    return h('div', { class: 'file' + (sel.has(e.path) ? ' sel' : ''), 'data-path': e.path },
      top ? h('span') : h('input', { type: 'checkbox', checked: sel.has(e.path), 'aria-label': '選取 ' + e.name, onchange: ev => { ev.target.checked ? sel.add(e.path) : sel.delete(e.path); anchor = e.path; mark(); } }),
      h('span', { class: e.dir ? 'dir' : '' }, icon(e.dir ? 'folder' : k === 'image' ? 'image' : k === 'film' ? 'film' : 'file')),
      h('button', { class: 'name', tabindex: '-1' }, e.name, e.lock && h('span', { class: 'lockmark', title: '已上鎖' }, icon('lock')), found && h('div', { class: 'small dim' }, e.path)),
      h('span', { class: 'meta small dim num' }, e.dir ? '' : bytes(e.size)), h('span', { class: 'meta small dim num' }, e.time ? when(e.time) : ''),
      top ? h('span') : h('button', { class: 'btn', 'aria-label': e.name + ' 的更多動作', onclick: ev => { const b = ev.currentTarget.getBoundingClientRect(); if (!sel.has(e.path)) pickOne(e.path); popup(b.right, b.bottom, e); } }, '⋯'));
  }
  const rowsNow = () => found ? found.entries : data.entries;
  const entry = p => rowsNow().find(e => e.path === p);
  const openIt = e => e.dir ? go(e.path) : arcExt(e.name) && data.rw ? unpack(e) : view(e);
  function pickOne(p) { sel.clear(); sel.add(p); anchor = p; mark(); }
  function range(p) { const l = rowsNow().map(e => e.path), a = Math.max(0, l.indexOf(anchor)), b = l.indexOf(p); sel.clear(); l.slice(Math.min(a, b), Math.max(a, b) + 1).forEach(x => sel.add(x)); mark(); }

  // ---- mouse, touch and keys ----
  let finger = false, held = 0, last = null, opened = null;
  // The second of two quick clicks, on the same row or on the same spot. The
  // browser's own dblclick does not come when something changed in between.
  const again2 = (l, p, ev) => l && Date.now() - l.t < 500 && (l.p === p || Math.hypot(ev.clientX - l.x, ev.clientY - l.y) < 6);
  const spot = (p, ev) => ({ p, t: Date.now(), x: ev.clientX, y: ev.clientY });
  const open = (p, ev) => { const e = entry(p); opened = spot(p, ev); if (e) act(() => openIt(e))(); };
  // More buttons can need a second line. That must not push the rows away
  // between two clicks, so the line comes a moment later.
  const bar = tools.parentNode; let still = 0;
  function pickStill(p) {
    clearTimeout(still); bar.style.height = bar.style.overflow = '';
    const was = bar.offsetHeight; pickOne(p);
    if (bar.offsetHeight === was) return;
    bar.style.height = was + 'px'; bar.style.overflow = 'hidden';
    still = setTimeout(() => { bar.style.height = bar.style.overflow = ''; }, 500);
  }
  const at = ev => ev.target.closest?.('.file')?.dataset.path;
  body.addEventListener('pointerdown', ev => {
    finger = ev.pointerType !== 'mouse'; pressed = Date.now();
    const scroll = ev.target === body && ev.offsetX >= body.clientWidth; // the scroll bar
    if (!finger && ev.button === 0 && !scroll && !ev.target.closest('.file,button,input,.crumbs,.row')) band(ev);
  });
  for (const n of ['pointerup', 'pointercancel']) body.addEventListener(n, () => setTimeout(() => { pressed = 0; })); // after the click
  list.addEventListener('click', ev => {
    const p = at(ev), top = cur === '/' && !found, l = last; last = null;
    if (!p || ev.target.closest('input,.btn')) return;
    if (Date.now() - held < 700) return; // the end of a long press
    if (!finger && opened?.top && again2(opened, '', ev)) return; // a double click where one is enough
    if (top) { opened = { ...spot(p, ev), top }; return act(() => go(p))(); }
    if (finger && !sel.size) return act(() => openIt(entry(p)))();
    if (finger || ev.ctrlKey || ev.metaKey) { sel.has(p) ? sel.delete(p) : sel.add(p); anchor = p; mark(); }
    else if (ev.shiftKey && anchor) range(p);
    else if (again2(l, p, ev)) return open(l.p, ev);
    else { last = spot(p, ev); pickStill(p); }
    list.focus({ preventScroll: true });
  });
  // For who clicks slower and told the system so.
  list.addEventListener('dblclick', ev => { const p = at(ev); if (p && !finger && !ev.ctrlKey && !ev.metaKey && !ev.shiftKey && !ev.target.closest('input,.btn') && !(cur === '/' && !found) && !(opened && Date.now() - opened.t < 700)) open(p, ev); });
  body.addEventListener('contextmenu', ev => {
    if (ev.target.closest('input[type=search],.row.between')) return;
    ev.preventDefault();
    if (cur === '/' && !found) return;
    held = Date.now();
    const p = at(ev);
    if (p) { if (!sel.has(p)) pickOne(p); } else if (sel.size) { sel.clear(); mark(); }
    popup(ev.clientX, ev.clientY, p && entry(p));
  });
  body.addEventListener('mousedown', ev => { if (ev.shiftKey && ev.target.closest('.file')) ev.preventDefault(); }); // no text selection
  // A frame drawn with the mouse selects what it touches.
  function band(ev) {
    if (cur === '/' && !found) return;
    const x0 = ev.clientX, y0 = ev.clientY, keep = ev.ctrlKey || ev.metaKey ? new Set(sel) : new Set(), f = h('div', { class: 'band' });
    const mv = m => {
      if (!boxing && Math.hypot(m.clientX - x0, m.clientY - y0) < 6) return;
      if (!boxing) { boxing = true; document.body.append(f); }
      const l = Math.min(x0, m.clientX), t = Math.min(y0, m.clientY), R = Math.max(x0, m.clientX), b = Math.max(y0, m.clientY);
      Object.assign(f.style, { left: l + 'px', top: t + 'px', width: R - l + 'px', height: b - t + 'px' });
      sel = new Set(keep);
      for (const e of list.children) if (e.dataset.path) { const q = e.getBoundingClientRect(); const on = q.top < b && q.bottom > t && q.left < R && q.right > l; if (on) sel.add(e.dataset.path); const s = sel.has(e.dataset.path); e.classList.toggle('sel', s); const c = e.querySelector('input'); if (c) c.checked = s; }
    };
    const up = () => { removeEventListener('pointermove', mv); f.remove(); if (!boxing) { if (sel.size && !keep.size) { sel.clear(); mark(); } } else { boxing = false; mark(); } list.focus({ preventScroll: true }); };
    addEventListener('pointermove', mv); addEventListener('pointerup', up, { once: true });
    ev.preventDefault();
  }
  list.addEventListener('keydown', act2(ev => {
    if (cur === '/' && !found || ev.target.closest('input')) return;
    const c = ev.ctrlKey || ev.metaKey, k = ev.key.toLowerCase(), l = rowsNow().map(e => e.path), one = sel.size === 1 && entry([...sel][0]), rw = data.rw;
    const stop = () => ev.preventDefault();
    if (c && k === 'a') { stop(); l.forEach(p => sel.add(p)); mark(); }
    else if (c && k === 'c' && sel.size) { stop(); take('copy'); }
    else if (c && k === 'x' && sel.size && rw) { stop(); take('move'); }
    else if (c && k === 'v' && clip && rw && !found) { stop(); return paste(); }
    else if (k === 'delete' && sel.size && rw) { stop(); removeAll(chosen()); }
    else if (k === 'f2' && one?.rw && !one.lock) { stop(); renameIt(one); }
    else if (k === 'enter' && one) { stop(); return openIt(one); }
    else if (k === 'escape' && sel.size) { sel.clear(); mark(); }
    else if (k === 'backspace' && !found) { stop(); return go(cur.slice(0, cur.lastIndexOf('/')) || '/'); }
    else if (k === 'arrowdown' || k === 'arrowup') { stop(); if (!l.length) return; const i = Math.min(l.length - 1, Math.max(0, l.indexOf(tip ?? anchor) + (k === 'arrowdown' ? 1 : -1))); if (ev.shiftKey && anchor) range(l[i]); else pickOne(l[i]); tip = l[i]; list.children[i]?.scrollIntoView({ block: 'nearest' }); return; }
    if (k !== 'shift') tip = null;
  }));
  let tip = null;

  const take = o => { clip = { op: o, paths: chosen() }; mark(); toast(o === 'copy' ? '已複製，到目的資料夾貼上' : '已剪下，到目的資料夾貼上'); };
  const paste = async () => { const c = clip; if (c.op === 'move') clip = null; await op(c.op, c.paths, { dest: cur }); };
  const renameIt = e => dialog('重新命名', field('新名稱', input('n', e.name, { required: true })), { ok: '儲存', onok: f => op('rename', [e.path], { name: f.n.value.trim() }) });
  const newFolder = () => dialog('新資料夾', field('名稱', input('n', '', { required: true })), { ok: '建立', onok: async f => { await api('files/op', { op: 'mkdir', dest: cur, name: f.n.value.trim() }); await go(cur); } });

  // The menu of the right mouse button, of a long press and of the "⋯" button.
  function popup(x, y, e) {
    const n = sel.size, one = n === 1 && e, rw = data.rw, free = [...sel].every(p => { const z = entry(p); return z?.rw && !z.lock; });
    const items = e ? [
      one && ['開啟', () => e.dir ? go(e.path) : view(e)], ['下載', () => download(chosen())], null,
      rw && !found && one && !e.dir && arcExt(e.name) && ['解壓縮…', () => unpack(e)], rw && !found && ['壓縮…', () => pack(chosen())], null,
      ['複製', () => take('copy')], rw && free && ['剪下', () => take('move')], one && rw && free && ['重新命名', () => renameIt(e)], null,
      one && !e.dir && data.versions && ['先前的版本', () => older(e)], one && ['建立分享連結', () => shareLink(e)], rw && [one && e.lock ? '延長上鎖' : '上鎖', () => lockAll(chosen())], one && ['內容', () => about(e)], null,
      rw && free && ['刪除', () => removeAll(chosen()), 'bad'],
    ] : [
      rw && !found && ['上傳檔案', () => pick.click()], rw && !found && ['新資料夾', newFolder], rw && !found && clip && ['貼上 ' + clip.paths.length + ' 個', paste], null,
      ['全選', () => { rowsNow().forEach(z => sel.add(z.path)); mark(); }], !found && data.versions && ['找回刪除的檔案', () => older({ name: cur.split('/').pop(), path: cur }, true)], ['重新整理', () => go(cur)],
    ];
    menuAt(x, y, items, n > 1 && e && '已選 ' + n + ' 個');
  }
  function about(e) {
    const lock = e.lock && h('p', { class: 'note' }, '讀取鎖定時間…');
    dialog(e.name, [h('p', {}, (e.dir ? '資料夾' : bytes(e.size) + '（' + e.size.toLocaleString() + ' 位元組）')), h('p', { class: 'small dim' }, '修改時間：' + when(e.time)), h('p', { class: 'small break' }, '位置：' + e.path), lock]);
    if (lock) api('files/lockinfo?' + new URLSearchParams({ path: e.path })).then(r => { lock.textContent = '已上鎖，' + span(r.left) + '後解除。在那之前任何人都不能修改、改名或刪除。'; }).catch(() => {});
  }

  // ---- archives ----
  const arcExt = n => (/\.(zip|7z|rar|tar|tar\.gz|tgz|tar\.bz2|tbz2|tar\.xz|txz|tar\.zst|tzst|cab|lzh|lha|iso|jar)$/i.exec(n) || [])[0];
  function unpack(e) {
    const dest = cur;
    return dialog('解壓縮「' + e.name + '」', [h('p', { class: 'small dim' }, '會解到這裡的新資料夾，不會蓋掉現有的檔案。'), field('密碼（沒有就留空）', input('p', '', { type: 'password', autocomplete: 'new-password' }), '目前支援有密碼的 zip'),
      /\.zip$/i.test(e.name) && field('檔名的文字編碼', select('c', [['', '自動判斷'], ['CP950', '繁體中文（Big5）'], ['CP936', '簡體中文（GBK）'], ['CP932', '日文（Shift-JIS）'], ['UTF-8', 'UTF-8']], ''), '解出來的檔名是亂碼時再改')],
      { ok: '解壓縮', onok: async f => { follow(await api('files/arc', { op: 'extract', paths: [e.path], dest, password: f.p.value, charset: f.c?.value || '' })); } });
  }
  function pack(ps) {
    const dest = cur, one = ps.length === 1 && entry(ps[0]), name = one ? (one.dir ? one.name : one.name.replace(/\.[^.]+$/, '')) : dest.split('/').pop();
    const pw = field('密碼（選填）', input('p', '', { type: 'password', autocomplete: 'new-password' }), 'AES-256 加密。Windows 內建的解壓縮打不開，要用 7-Zip 之類的軟體。檔名不會加密');
    return dialog('壓縮 ' + ps.length + ' 個項目', [field('檔名', input('n', name, { required: true, maxlength: 200 })), field('格式', select('f', [['zip', 'zip（最通用）'], ['7z', '7z（檔案較小）'], ['tar.gz', 'tar.gz（Linux 常用）']], 'zip', { onchange: ev => { pw.hidden = ev.target.value !== 'zip'; } })), pw],
      { ok: '壓縮', onok: async f => { follow(await api('files/arc', { op: 'compress', paths: ps, dest, name: f.n.value.trim(), format: f.f.value, password: f.f.value === 'zip' ? f.p.value : '' })); } });
  }
  const followed = new Set();
  async function follow(j) {
    if (followed.has(j.id)) return;
    followed.add(j.id);
    const bar = h('i', { style: 'width:0' }), text = h('div', { class: 'small break' }, j.title);
    const line = h('div', {}, h('div', { class: 'row between' }, text, btn('取消', () => api('files/arc', { op: 'cancel', id: j.id }), 'sm')), h('div', { class: 'meter' }, bar));
    prog.append(line);
    for (let gone = 0; ctx.alive() && gone < 5;) {
      await new Promise(x => setTimeout(x, 600));
      let x;
      try { x = (await api('files/arc?id=' + j.id))[0]; } catch (e) { if (e.status === 401) return; continue; }
      if (!x) { gone++; continue; }
      bar.style.width = x.pct + '%'; text.textContent = x.title + '　' + x.pct + '%' + (x.line ? '　' + x.line : '');
      if (x.state === 'running') continue;
      toast(x.title + (x.state === 'done' ? '：完成' : '：' + x.error), x.state !== 'done');
      refresh();
      break;
    }
    line.remove();
  }
  api('files/arc').then(l => l.forEach(follow)).catch(() => {});

  // Earlier versions of a file, or what was deleted from a folder.
  function older(e, gone) {
    const box = h('div', { class: 'stack' }, h('p', { class: 'note' }, '尋找中…')), at = v => gone ? e.path + '/' + v.name : e.path;
    const back = (v, o) => async () => { await api('files/op', { op: o, paths: [at(v)], snap: v.snap }); toast('已還原'); document.querySelector('dialog[open]')?.close(); await go(cur); };
    dialog(gone ? '找回「' + e.name + '」裡刪除的檔案' : '「' + e.name + '」先前的版本', [h('p', { class: 'small dim' }, gone ? '列出曾經在這個資料夾裡，現在已經不在的項目。' : '還原前會先保留現在的內容，所以還可以再換回來。'), box], { wide: true });
    api('files/versions?' + new URLSearchParams({ path: e.path, ...(gone ? { deleted: 1 } : {}) })).then(l => box.replaceChildren(...(l.length ? l.map(v => h('div', { class: 'row between' },
      h('span', { class: 'break' }, gone && [v.name + (v.dir ? '（資料夾）' : ''), h('br')], h('span', { class: 'small dim num' }, (gone ? '最後保留於 ' + when(v.seen) : when(v.time)) + (v.dir ? '' : '，' + bytes(v.size)))),
      h('span', { class: 'row' }, !v.dir && btn('下載', () => h('a', { href: q('get', { path: at(v), snap: v.snap, dl: 1 }), download: '' }).click(), 'sm'),
        data.rw && !gone && btn('另存一份', back(v, 'restore-copy'), 'sm'), data.rw && !e.lock && btn('還原', back(v, 'restore'), 'sm main')))) : [h('p', { class: 'note' }, gone ? '沒有找到刪除的檔案。' : '還沒有先前的版本。檔案修改後會自動保留。')]))).catch(x => box.replaceChildren(h('p', { class: 'note' }, x.message)));
  }
  const lockAll = ps => dialog('上鎖 ' + ps.length + ' 個項目', [h('p', {}, '上鎖後，檔案不能修改、改名或刪除。時間到之前任何人都不能解除，包括管理員。'), field('上鎖天數', input('d', 30, { type: 'number', min: 1, max: 3650, required: true }), '已上鎖的檔案只能延長，不能縮短'), h('p', { class: 'small dim' }, '選資料夾時，裡面現有的檔案都會上鎖，資料夾也不能再加入新檔案。')], {
    ok: '上鎖', onok: async f => { const days = +f.d.value, c = await confirmLock(days, '選取的項目'); const r = await api('files/lock', { paths: ps, days, confirm: c }); toast('已上鎖 ' + r.count + ' 個項目'); await go(cur); } });
  const removeAll = ps => confirmBox('刪除 ' + ps.length + ' 個項目？', ps[0].split('/')[2] === '#recycle' ? '這些項目已在回收桶裡，刪除後無法復原。' : '資料夾有開啟回收桶時，會先移到 #recycle；沒開啟則會直接刪除。', '刪除', () => op('delete', ps));
  function download(ps) {
    const one = ps.length === 1 && [...data.entries, ...(found?.entries || [])].find(e => e.path === ps[0]);
    const u = one && !one.dir ? q('get', { path: ps[0], dl: 1 }) : '/api/files/zip?' + ps.map(p => 'path=' + encodeURIComponent(p)).join('&');
    h('a', { href: u, download: '' }).click();
  }
  function view(e) {
    const k = kind(e.name), src = q('get', { path: e.path });
    if (!k) return download([e.path]);
    const el = k === 'image' ? h('img', { src, alt: e.name }) : k === 'film' ? h('video', { src, controls: true, autoplay: true }) : k === 'audio' ? h('audio', { src, controls: true, autoplay: true }) : h('iframe', { src, title: e.name });
    el.addEventListener('error', () => el.replaceWith(h('p', { class: 'note' }, '這個瀏覽器無法播放此格式，請下載後開啟。')));
    dialog(e.name, h('div', { class: 'view' }, el), { wide: true, ok: '下載', cancel: '關閉', onok: () => download([e.path]) });
  }
  const shareLink = e => dialog('分享「' + e.name + '」', [h('p', { class: 'dim' }, '拿到連結的人不用帳號就能下載。'), field('有效期限', select('d', [['1', '1 天'], ['7', '7 天'], ['30', '30 天'], ['365', '1 年']], '7')), field('密碼（可不設）', input('p', '', { type: 'password', autocomplete: 'new-password' }))], {
    ok: '建立連結', onok: async f => { const r = await api('links', { path: e.path, days: +f.d.value, password: f.p.value }); setTimeout(() => dialog('分享連結', secretRow('連結', location.origin + '/s/' + r.token))); } });

  // Uploads run one after another; each shows its own progress. A big file goes
  // in pieces. After a break the NAS says how much it has, also days later.
  const PIECE = 16 << 20, pause = ms => new Promise(r => { const t = setTimeout(r, ms); addEventListener('online', () => { clearTimeout(t); r(); }, { once: true }); });
  let queue = Promise.resolve();
  function upload(items) {
    const dir = cur;
    if (!data.rw) return toast('這裡不能上傳', true);
    for (const [f, name] of items) {
      const bar = h('i', { style: 'width:0' }), note = h('span', { class: 'small dim num' }, '等待中'), big = f.size > PIECE / 2;
      let stop = false, x = null;
      const line = h('div', {}, h('div', { class: 'row between' }, h('span', { class: 'small break' }, name), h('span', { class: 'row' }, note, btn('取消', () => { stop = true; x?.abort(); }, 'sm'))), h('div', { class: 'meter' }, bar));
      prog.append(line);
      const base = { path: dir + '/' + name, mtime: f.lastModified || '', ...(name.includes('/') ? { mkdir: 1 } : {}) }, id = { ...base, size: f.size };
      let speed = 0, seen = 0, seenAt = 0;
      const show = n => {
        const now = performance.now();
        if (!seenAt || n < seen) { seen = n; seenAt = now; } else if (now - seenAt > 700) { const v = (n - seen) / (now - seenAt) * 1000; speed = speed ? speed * .7 + v * .3 : v; seen = n; seenAt = now; }
        bar.style.width = n / (f.size || 1) * 100 + '%'; note.textContent = bytes(n) + '／' + bytes(f.size) + (speed ? '，' + bytes(speed) + '/s' : '');
      };
      const put = (url, blob, from) => new Promise((ok, no) => {
        x = new XMLHttpRequest();
        x.open('PUT', url);
        x.setRequestHeader('X-NAS', '1');
        // A line that is dead without saying so ends here.
        let last = Date.now(); const dead = setInterval(() => { if (Date.now() - last > 45000) x.abort(); }, 5000), fin = fn => a => { clearInterval(dead); fn(a); };
        x.upload.onprogress = e => { last = Date.now(); show(from + e.loaded); };
        x.onload = fin(() => { let r = {}; try { r = JSON.parse(x.responseText); } catch { /* not ours */ } if (x.status < 300) return ok(r); no(Object.assign(new Error(r.error || '上傳失敗'), { status: x.status })); });
        x.onerror = x.onabort = fin(() => no(Object.assign(new Error('連線中斷'), { status: 0 })));
        x.send(blob);
      });
      // Runs fn until the NAS answers. Only a clear no ends it.
      const until = async fn => {
        for (let wait = 1000; ; wait = Math.min(wait * 2, 15000)) {
          if (stop) throw new Error('已取消');
          try { return await fn(); }
          catch (e) { if (stop) throw new Error('已取消'); if (e.status && ![502, 503, 504].includes(e.status)) throw e; note.textContent = '連線中斷，恢復後會自動接著傳'; await pause(wait); }
        }
      };
      queue = queue.then(async () => {
        let over = {};
        const info = await until(() => api('files/part?' + new URLSearchParams({ ...id, size: f.size || 1 })));
        if (info.exists) { if (!await confirmBox('已有同名檔案', '「' + name + '」已存在，要取代嗎？', '取代', () => true)) return; over = { overwrite: 1 }; }
        if (!big) { await until(() => put(q('put', { ...base, ...over }), f, 0)); return; }
        let have = info.have;
        if (have) toast('「' + name + '」從 ' + bytes(have) + ' 接著傳');
        for (let done = false; !done;) {
          show(have);
          const r = await until(async () => {
            try { return await put(q('part', { ...id, ...over, at: have }), f.slice(have, have + PIECE), have); }
            catch (e) { if (e.status === 0 && !stop) { note.textContent = '連線中斷，恢復後會自動接著傳'; const i = await api('files/part?' + new URLSearchParams(id)); if (i.exists && !i.have && !over.overwrite) return { done: true }; have = i.have; seenAt = 0; } throw e; }
          });
          done = r.done; if (!done) have = r.have;
        }
      }).catch(async e => {
        if (stop && big) await del('files/part?' + new URLSearchParams(id)).catch(() => {});
        toast(name + '：' + (e.status === 401 ? '登入已過期。重新登入後再選一次同一個檔案，就會接著傳' : e.message), true);
      }).finally(() => { line.remove(); if (!prog.querySelector('.meter') && ctx.alive()) refresh(); });
    }
  }
  addEventListener('beforeunload', e => { if (prog.querySelector('.meter') && ctx.alive()) e.preventDefault(); });
  body.addEventListener('dragover', e => { e.preventDefault(); body.classList.add('drop'); });
  body.addEventListener('dragleave', e => { if (!body.contains(e.relatedTarget)) body.classList.remove('drop'); });
  body.addEventListener('drop', async e => {
    e.preventDefault(); body.classList.remove('drop');
    const out = [];
    const read = async (en, pre) => {
      if (en.isFile) out.push([await new Promise((a, b) => en.file(a, b)), pre + en.name]);
      else { const r = en.createReader(); for (;;) { const l = await new Promise((a, b) => r.readEntries(a, b)); if (!l.length) break; for (const c of l) await read(c, pre + en.name + '/'); } }
    };
    for (const en of [...e.dataTransfer.items].map(i => i.webkitGetAsEntry()).filter(Boolean)) await read(en, '');
    upload(out);
  });
  go('/').catch(e => toast(e.message, true));
}
