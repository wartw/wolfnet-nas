import { h, api, act, btn, bytes, when, icon, input, field, dialog, confirmBox, toast, copy, secretRow, select, confirmLock, span } from './core.js';

const kind = n => { const e = n.split('.').pop().toLowerCase();
  if (['jpg', 'jpeg', 'png', 'gif', 'webp', 'avif', 'bmp'].includes(e)) return 'image';
  if (['mp4', 'm4v', 'webm', 'mov', 'mkv'].includes(e)) return 'film';
  if (['mp3', 'flac', 'm4a', 'ogg', 'wav'].includes(e)) return 'audio';
  if (['pdf', 'txt', 'md', 'log', 'json', 'yml', 'yaml', 'csv', 'ini', 'conf', 'sh', 'py', 'go', 'js', 'css', 'srt'].includes(e)) return 'doc';
  return ''; };
const q = (op, o) => '/api/files/' + op + '?' + new URLSearchParams(o);

export const files = { id: 'files', name: '檔案', icon: 'folder', color: '#b26a00', width: 980, render };

function render(body, ctx) {
  let cur = '/', data = { entries: [] }, sel = new Set(), clip = null, found = null;
  const crumbs = h('div', { class: 'crumbs' }), tools = h('div', { class: 'row' }), list = h('div', { class: 'files' }), prog = h('div', { class: 'stack' });
  const pick = h('input', { type: 'file', multiple: true, hidden: true, onchange: () => { upload([...pick.files].map(f => [f, f.name])); pick.value = ''; } });
  const find = input('q', '', { type: 'search', placeholder: '搜尋檔名', style: 'width:170px', 'aria-label': '搜尋檔名', onkeydown: act2(e => e.key === 'Enter' && search()) });
  function act2(fn) { return e => Promise.resolve(fn(e)).catch(x => toast(x.message, true)); }
  body.append(crumbs, h('div', { class: 'row between' }, tools, find), prog, list, pick);

  async function go(p) { data = await api('files/list?' + new URLSearchParams({ path: p })); cur = data.path; sel.clear(); found = null; draw(); }
  async function search() {
    const v = find.value.trim(); if (!v) return go(cur);
    const r = await api('files/search?' + new URLSearchParams({ path: cur, q: v })); found = r; sel.clear(); draw();
  }
  const op = async (o, paths, extra = {}) => { await api('files/op', { op: o, paths, ...extra }); await go(cur); };
  const chosen = () => [...sel];

  function draw() {
    const parts = cur.split('/').filter(Boolean);
    crumbs.replaceChildren(h('button', { onclick: act(() => go('/')) }, '所有資料夾'), ...parts.flatMap((p, i) => ['/', h('button', { onclick: act(() => go('/' + parts.slice(0, i + 1).join('/'))) }, p)]));
    const rw = data.rw && !found, some = sel.size > 0;
    tools.replaceChildren(...[
      rw && !some && btn('上傳', () => pick.click(), 'main'),
      rw && !some && btn('新資料夾', () => dialog('新資料夾', field('名稱', input('n', '', { required: true })), { ok: '建立', onok: async f => { await api('files/op', { op: 'mkdir', dest: cur, name: f.n.value.trim() }); await go(cur); } })),
      rw && !some && clip && btn((clip.op === 'copy' ? '貼上 ' : '移到這裡 ') + clip.paths.length + ' 個', async () => { const c = clip; clip = null; await op(c.op, c.paths, { dest: cur }); }),
      some && h('span', {}, '已選 ' + sel.size + ' 個'),
      !some && !found && data.versions && btn('找回刪除的檔案', () => older({ name: cur.split('/').pop(), path: cur }, true)),
      some && btn('下載', () => download(chosen())),
      some && btn('複製', () => { clip = { op: 'copy', paths: chosen() }; sel.clear(); draw(); toast('到目的資料夾按「貼上」'); }),
      some && data.rw && btn('移動', () => { clip = { op: 'move', paths: chosen() }; sel.clear(); draw(); toast('到目的資料夾按「移到這裡」'); }),
      some && data.rw && btn('刪除', () => removeAll(chosen()), 'bad'),
      some && data.rw && btn('上鎖', () => lockAll(chosen())),
      some && btn('取消選取', () => { sel.clear(); draw(); }),
    ].filter(Boolean));
    const rows = found ? found.entries : data.entries;
    list.replaceChildren(...rows.map(row));
    if (!rows.length) list.append(h('p', { class: 'note' }, found ? '找不到符合的檔案。' : cur === '/' ? (ctx.me.admin ? '還沒有共享資料夾。請先到「儲存空間」建立磁碟區，再到「共享資料夾」新增。' : '目前沒有你能開啟的資料夾，請聯絡管理員。') : data.rw ? '這裡是空的。按「上傳」或把檔案拖進來。' : '這裡是空的。'));
    if (found?.partial) list.append(h('p', { class: 'note' }, '結果太多或搜尋太久，只顯示一部分。'));
  }
  function row(e) {
    const top = cur === '/' && !found, k = kind(e.name);
    return h('div', { class: 'file' },
      top ? h('span') : h('input', { type: 'checkbox', checked: sel.has(e.path), 'aria-label': '選取 ' + e.name, onchange: ev => { ev.target.checked ? sel.add(e.path) : sel.delete(e.path); draw(); } }),
      h('span', { class: e.dir ? 'dir' : '' }, icon(e.dir ? 'folder' : k === 'image' ? 'image' : k === 'film' ? 'film' : 'file')),
      h('button', { class: 'name', onclick: act(() => e.dir ? go(e.path) : view(e)) }, e.name, e.lock && h('span', { class: 'lockmark', title: '已上鎖' }, icon('lock')), found && h('div', { class: 'small dim' }, e.path)),
      h('span', { class: 'meta small dim num' }, e.dir ? '' : bytes(e.size)), h('span', { class: 'meta small dim num' }, e.time ? when(e.time) : ''),
      top ? h('span') : h('button', { class: 'btn', 'aria-label': e.name + ' 的更多動作', onclick: () => more(e) }, '⋯'));
  }
  function more(e) {
    const d = (label, fn, cls) => h('button', { class: 'btn ' + (cls || ''), type: 'button', onclick: ev => { ev.target.closest('dialog').close(); act(fn)(); } }, label);
    dialog(e.name, [h('p', { class: 'dim small' }, (e.dir ? '資料夾' : bytes(e.size)) + '，' + when(e.time)), h('div', { class: 'stack' },
      e.lock && h('p', { class: 'note' }, '讀取鎖定時間…'),
      d('下載', () => download([e.path])), !e.dir && data.versions && d('先前的版本', () => older(e)), e.rw && d(e.lock ? '延長上鎖' : '上鎖', () => lockAll([e.path])), d('建立分享連結', () => shareLink(e)),
      e.rw && !e.lock && d('重新命名', () => dialog('重新命名', field('新名稱', input('n', e.name, { required: true })), { ok: '儲存', onok: f => op('rename', [e.path], { name: f.n.value.trim() }) })),
      d('複製', () => { clip = { op: 'copy', paths: [e.path] }; draw(); toast('到目的資料夾按「貼上」'); }),
      e.rw && !e.lock && d('移動', () => { clip = { op: 'move', paths: [e.path] }; draw(); toast('到目的資料夾按「移到這裡」'); }),
      e.rw && !e.lock && d('刪除', () => removeAll([e.path]), 'bad'))]);
    if (e.lock) api('files/lockinfo?' + new URLSearchParams({ path: e.path })).then(r => { const n = document.querySelector('dialog[open] .note'); if (n) n.textContent = '已上鎖，' + span(r.left) + '後解除。在那之前任何人都不能修改、改名或刪除。'; }).catch(() => {});
  }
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

  // Uploads run one after another; each shows its own progress.
  let queue = Promise.resolve();
  function upload(items) {
    const dir = cur;
    if (!data.rw) return toast('這裡不能上傳', true);
    for (const [f, name] of items) {
      const bar = h('i', { style: 'width:0' }), line = h('div', {}, h('div', { class: 'small break' }, name), h('div', { class: 'meter' }, bar));
      prog.append(line);
      queue = queue.then(async () => {
        const send = over => new Promise((ok, no) => {
          const x = new XMLHttpRequest();
          x.open('PUT', q('put', { path: dir + '/' + name, mtime: f.lastModified || '', ...(name.includes('/') ? { mkdir: 1 } : {}), ...(over ? { overwrite: 1 } : {}) }));
          x.setRequestHeader('X-NAS', '1');
          x.upload.onprogress = e => { bar.style.width = e.loaded / e.total * 100 + '%'; };
          x.onload = () => { if (x.status < 300) return ok(); let m = '上傳失敗'; try { m = JSON.parse(x.responseText).error; } catch {} no(Object.assign(new Error(m), { status: x.status })); };
          x.onerror = () => no(new Error('連線中斷'));
          x.send(f);
        });
        try { await send(); }
        catch (e) {
          if (e.status !== 409) throw e;
          if (await confirmBox('已有同名檔案', '「' + name + '」已存在，要取代嗎？', '取代', () => true)) await send(true);
        }
      }).catch(e => toast(name + '：' + e.message, true)).finally(() => { line.remove(); if (!prog.children.length && ctx.alive()) go(cur).catch(() => {}); });
    }
  }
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
