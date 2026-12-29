// Small helpers shared by every view. Text always goes in as text nodes, so
// file and user names can never become markup.
export function h(tag, attrs, ...kids) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === false || v == null) continue;
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'value' || k === 'checked' || k === 'disabled' || k === 'selected') e[k] = v;
    else e.setAttribute(k, v === true ? '' : v);
  }
  e.append(...kids.flat(9).filter(x => x != null && x !== false));
  return e;
}

export class ApiError extends Error { constructor(m, s) { super(m); this.status = s; } }

export async function api(path, body, method, signal) {
  let r;
  try {
    r = await fetch('/api/' + path, {
      method: method || (body === undefined ? 'GET' : 'POST'),
      headers: { 'X-NAS': '1', ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}) },
      body: body === undefined ? undefined : JSON.stringify(body), signal,
    });
  } catch { throw new ApiError('連不上 NAS，請檢查網路', 0); }
  const j = await r.json().catch(() => ({}));
  if (!r.ok) {
    if (r.status === 401 && path !== 'login') document.dispatchEvent(new Event('signed-out'));
    throw new ApiError(j.error || '發生錯誤（' + r.status + '）', r.status);
  }
  return j;
}
export const del = p => api(p, undefined, 'DELETE');

export function toast(msg, bad) {
  const t = h('div', { class: 'toast' + (bad ? ' bad' : '') }, msg);
  document.getElementById('toasts').append(t);
  setTimeout(() => t.remove(), bad ? 9000 : 3500);
}

// Runs an action from a button: disables it meanwhile and shows any error.
export function act(fn, okMsg) {
  return async ev => {
    const b = ev?.currentTarget;
    if (b) b.disabled = true;
    try { const r = await fn(ev); if (okMsg) toast(okMsg); return r; }
    catch (e) { toast(e.message, true); }
    finally { if (b) b.disabled = false; }
  };
}
export const btn = (label, fn, cls = '') => h('button', { class: 'btn ' + cls, type: 'button', onclick: act(fn) }, label);

export function bytes(n) {
  if (n == null || n < 0) return '';
  const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  let i = 0;
  while (n >= 1000 && i < 5) { n /= 1000; i++; }
  return (i && n < 100 ? n.toFixed(1) : Math.round(n)) + ' ' + u[i];
}
export const when = t => { const d = new Date(typeof t === 'number' ? t * 1000 : t); return d.getFullYear() < 2000 ? '' : d.toLocaleString('zh-TW', { dateStyle: 'short', timeStyle: 'short', hour12: false }); };

// A small menu at a place on the screen. Items are [text, action, class]; null is a line.
export function menuAt(x, y, items, title) {
  document.querySelector('.pop')?.dispatchEvent(new Event('shut'));
  const back = document.activeElement, m = h('div', { class: 'pop', role: 'menu' }, title && h('div', { class: 'small dim' }, title));
  let line = false;
  for (const i of items) { if (i === null) { line = m.querySelector('button') !== null; continue; } if (!i) continue; if (line) m.append(h('hr')); line = false; m.append(h('button', { type: 'button', role: 'menuitem', class: i[2] || '', onclick: () => { shut(); act(i[1])(); } }, i[0])); }
  const shut = () => { m.remove(); removeEventListener('pointerdown', out, true); removeEventListener('keydown', key, true); removeEventListener('blur', shut); };
  const out = ev => { if (!m.contains(ev.target)) shut(); };
  const key = ev => { const b = [...m.querySelectorAll('button')], i = b.indexOf(document.activeElement); if (ev.key === 'Escape') { ev.stopPropagation(); ev.preventDefault(); shut(); back?.focus({ preventScroll: true }); } else if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') { ev.preventDefault(); b[(i + (ev.key === 'ArrowDown' ? 1 : b.length - 1)) % b.length].focus(); } };
  m.addEventListener('shut', shut);
  document.body.append(m);
  m.style.left = Math.max(6, Math.min(x, innerWidth - m.offsetWidth - 6)) + 'px'; m.style.top = Math.max(6, Math.min(y, innerHeight - m.offsetHeight - 6)) + 'px';
  m.querySelector('button')?.focus({ preventScroll: true });
  setTimeout(() => { addEventListener('pointerdown', out, true); addEventListener('keydown', key, true); addEventListener('blur', shut); });
}

const paths = {
  disk: 'M4 5h16v6H4zM4 13h16v6H4zM16.5 8h.01M16.5 16h.01M7 8h4M7 16h4',
  folder: 'M3 6.5h6l2 2.5h10v10.5H3z',
  share: 'M3 6h6l2 2.5h10V19H3zM12 11.5v5M9.5 14h5',
  users: 'M9 11a3.2 3.2 0 1 0 0-6.4A3.2 3.2 0 0 0 9 11zM3 19.5c0-3.4 2.6-5.5 6-5.5s6 2.1 6 5.5M16 5a3 3 0 0 1 0 5.8M17.5 14.3c2.2.6 3.5 2.4 3.5 5.2',
  net: 'M12 9V5M5 19v-4h14v4M12 9v6M3 19h4M10 19h4M17 19h4M9 5h6',
  bucket: 'M4 7c0-1.5 3.6-2.5 8-2.5S20 5.500 20 7 16.400 9.500 12 9.500 4 8.500 4 7zM4 7l2 11.500c.300 1 2.800 1.700 6 1.700s5.700-.700 6-1.700L20 7',
  backup: 'M4 12a8 8 0 1 1 2.500 5.800M4 12l-1.500-2M4 12l2.500-1.500M12 8v4.500l3 1.800',
  apps: 'M4 4h7v7H4zM13.500 4h6.500v7h-6.500zM4 13.500h7V20H4zM16.700 13.500v6.500M13.500 16.700H20',
  chart: 'M3 13h4l2.500-7 4.500 12 2.500-5H21',
  log: 'M6 3.500h12v17H6zM9 8h6M9 12h6M9 16h4',
  gear: 'M12 15.200a3.200 3.200 0 1 0 0-6.400 3.200 3.200 0 0 0 0 6.400zM12 2.800v3M12 18.200v3M2.800 12h3M18.200 12h3M5.500 5.500l2.100 2.100M16.400 16.400l2.100 2.100M18.500 5.500l-2.100 2.100M7.600 16.400l-2.100 2.100',
  san: 'M3 4h18v5H3zM6 6.500h.01M12 9v3M5 15v-3h14v3M3 15h4v5H3zM10 15h4v5h-4zM17 15h4v5h-4zM12 12v3',
  vm: 'M3 4.500h18v12H3zM9 20h6M12 16.500V20M10 8l4 2.500-4 2.500z',
  fn: 'M8 5H6.500A2 2 0 0 0 4.500 7v3L3 12l1.500 2v3a2 2 0 0 0 2 2H8M16 5h1.500a2 2 0 0 1 2 2v3l1.500 2-1.500 2v3a2 2 0 0 1-2 2H16M12.800 8l-3 4.500h4.400l-3 4',
  lock: 'M6 11h12v9H6zM8.500 11V8a3.500 3.500 0 0 1 7 0v3M12 14.500v2',
  file: 'M6 3h8l4 4v14H6zM14 3v4h4',
  image: 'M4 5h16v14H4zM4 16l4.500-4.500L13 16l3-3 4 4M15.500 9h.01',
  power: 'M12 3.5v8M7.200 6.800a7 7 0 1 0 9.600 0',
  grid: 'M5 5h.01M12 5h.01M19 5h.01M5 12h.01M12 12h.01M19 12h.01M5 19h.01M12 19h.01M19 19h.01',
  store: 'M4.500 8.500h15l-1 11.500h-13zM8.500 11V7a3.500 3.500 0 0 1 7 0v4',
  cloud: 'M7 18.500a4.500 4.500 0 0 1-.500-9 6 6 0 0 1 11.500 1.500 3.800 3.800 0 0 1-.500 7.500z',
  box: 'M12 3l8 4.500v9L12 21l-8-4.500v-9zM4 7.500l8 4.500 8-4.500M12 12v9',
  shield: 'M12 3l7.500 3v5.500c0 4.500-3 7.700-7.500 9.500-4.500-1.800-7.500-5-7.500-9.500V6z',
  music: 'M9 18V5.500l10-2V16M9 18a2.500 2.500 0 1 1-5 0 2.500 2.500 0 0 1 5 0zM19 16a2.500 2.500 0 1 1-5 0 2.500 2.500 0 0 1 5 0z',
  home: 'M3.500 11.500L12 4l8.500 7.500M6 9.500V20h12V9.500M10 20v-5.500h4V20',
  camera: 'M3 7h13v10H3zM16 11l5-3v8l-5-3',
  sync: 'M4.500 10a8 8 0 0 1 14-3l1.500 2M20 4.500V9h-4.500M19.500 14a8 8 0 0 1-14 3L4 15M4 19.500V15h4.500',
  down: 'M12 4v11M7.500 10.500L12 15l4.500-4.500M4.500 19.500h15',
  key: 'M8 15.500a4 4 0 1 1 3.500-5.800L21 9.700v3h-2.500v2.500h-3v-2.500h-4A4 4 0 0 1 8 15.500zM7.500 11.500h.01',
  route: 'M6 8.500a2.500 2.500 0 1 0 0-5 2.500 2.500 0 0 0 0 5zM18 20.500a2.500 2.500 0 1 0 0-5 2.500 2.500 0 0 0 0 5zM8.500 6H15a3 3 0 0 1 0 6H9a3 3 0 0 0 0 6h6.500',
  plus: 'M12 5v14M5 12h14', minus: 'M5 12h14', tick: 'M5 12.500l4.500 4.500L19 7.500', dots: 'M5.500 12h.01M12 12h.01M18.500 12h.01', find: 'M10.500 17a6.500 6.500 0 1 0 0-13 6.500 6.500 0 0 0 0 13zM15.500 15.500L20.500 20.500', shut: 'M6 6l12 12M18 6L6 18',
  film: 'M4 5h16v14H4zM10 9.200v5.600l4.800-2.800z',
};
export function icon(n) {
  const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  s.setAttribute('viewBox', '0 0 24 24'); s.setAttribute('class', 'i'); s.setAttribute('aria-hidden', 'true');
  const p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  p.setAttribute('d', paths[n] || paths.file); s.append(p);
  return s;
}

// ---- forms and dialogs ----
export const field = (label, el, hint) => h('label', { class: 'f' }, h('span', {}, label), el, hint && h('small', { class: 'dim' }, hint));
export const input = (name, value = '', a = {}) => h('input', { name, value, autocomplete: 'off', ...a });
export const check = (name, label, on, a = {}) => h('label', { class: 'c' }, h('input', { type: 'checkbox', name, checked: !!on, ...a }), h('span', {}, label));
export const select = (name, opts, value, a = {}) => h('select', { name, ...a }, opts.map(([v, l]) => h('option', { value: v, selected: v === value }, l)));

export function dialog(title, content, { ok = '確定', onok, danger, wide, cancel = '取消' } = {}) {
  return new Promise(done => {
    let result = null;
    const go = onok !== undefined && h('button', { class: 'btn main' + (danger ? ' bad-main' : '') }, ok);
    const form = h('form', { method: 'dialog' }, h('header', {}, h('h2', {}, title)), h('div', { class: 'in' }, content),
      h('footer', {}, h('button', { class: 'btn', type: 'button', onclick: () => d.close() }, go ? cancel : '關閉'), go));
    const d = h('dialog', { class: wide ? 'wide' : '' }, form);
    form.addEventListener('submit', async e => {
      e.preventDefault();
      if (!go || go.disabled) return;
      go.disabled = true;
      try { result = (await onok(form)) ?? true; d.close(); }
      catch (x) { toast(x.message, true); }
      finally { go.disabled = false; }
    });
    d.addEventListener('close', () => { d.remove(); done(result); });
    document.body.append(d);
    d.showModal();
  });
}
export const confirmBox = (title, text, ok, fn) => dialog(title, h('p', {}, text), { ok, onok: fn });
// Locks cannot be undone, so long ones are asked for twice.
export async function confirmLock(days, what) {
  if (days <= 90) return false;
  const until = new Date(Date.now() + days * 864e5).toLocaleDateString('zh-TW');
  const r = await typeToConfirm('確定要鎖 ' + days + ' 天？', what + '大約要到 ' + until + ' 才會解除。在那之前任何人都不能提早解除，包括管理員和系統本身；NAS 關機的時間不算在內，會往後延。', String(days), '確定上鎖', () => true);
  if (!r) throw new Error('已取消，沒有上鎖');
  return true;
}
export const span = s => s >= 172800 ? Math.ceil(s / 86400) + ' 天' : s >= 7200 ? Math.ceil(s / 3600) + ' 小時' : Math.ceil(s / 60) + ' 分鐘';
export const typeToConfirm = (title, text, word, ok, fn) => dialog(title, [h('p', {}, text), field('請輸入「' + word + '」', input('w', '', { required: true, autocapitalize: 'off' }))],
  { ok, onok: f => { if (f.w.value !== word) throw new Error('輸入的名稱不符'); return fn(); } });

export async function copy(text) {
  try { await navigator.clipboard.writeText(text); toast('已複製'); }
  catch { toast('無法複製，請手動選取', true); }
}
export const secretRow = (label, v) => h('div', { class: 'stack', style: 'gap:4px' }, h('span', { class: 'lab' }, label), h('div', { class: 'row' }, h('code', { style: 'flex:1' }, v), btn('複製', () => copy(v), 'sm')));

// Starts a job and shows how far it is in a window that stays in front, so
// nothing can be clicked twice. The NAS goes on when the window is closed.
export async function jobBox(p, about) {
  const j = await p, t0 = Date.parse(j.start) || Date.now();
  const line = h('p', { class: 'break', role: 'status' }, '準備中…'), bar = h('i'), meter = h('div', { class: 'meter busy' }, bar), log = h('pre', {}, '');
  const more = h('details', {}, h('summary', {}, '詳細記錄'), log), time = h('p', { class: 'small dim num' });
  const shut = h('button', { class: 'btn', type: 'button', onclick: () => d.close() }, '在背景繼續');
  const title = h('h2', {}, j.title);
  const d = h('dialog', {}, h('form', { method: 'dialog', onsubmit: e => e.preventDefault() }, h('header', {}, title),
    h('div', { class: 'in' }, line, meter, time, about && h('p', { class: 'small dim' }, about), more), h('footer', {}, shut)));
  let shown = true;
  d.addEventListener('close', () => { shown = false; d.remove(); });
  document.body.append(d);
  d.showModal();
  const clock = setInterval(() => { const s = Math.max(0, Math.round((Date.now() - t0) / 1000)); time.textContent = '已經過 ' + Math.floor(s / 60) + ' 分 ' + s % 60 + ' 秒'; }, 1000);
  for (;;) {
    let x;
    try { x = (await api('jobs')).find(x => x.id === j.id); } catch (e) { if (e.status === 401) break; line.textContent = '連不上 NAS，正在重試…'; }
    if (x) {
      const l = x.log.trim().split('\n');
      line.textContent = l[l.length - 1].slice(0, 200) || '準備中…';
      const end = log.scrollTop + log.clientHeight >= log.scrollHeight - 8;
      log.textContent = x.log;
      if (end) log.scrollTop = log.scrollHeight;
      if (x.pct) { meter.classList.remove('busy'); bar.style.width = x.pct + '%'; }
      if (x.state !== 'running') {
        const ok = x.state === 'done';
        title.textContent = j.title + (ok ? '：完成' : '：失敗');
        line.textContent = ok ? '已經完成，可以關閉這個視窗。' : x.error;
        line.className = 'break note' + (ok ? '' : ' bad');
        meter.classList.remove('busy'); bar.style.width = '100%'; if (!ok) { meter.classList.add('bad'); more.open = true; }
        shut.textContent = '關閉';
        if (!shown) toast(title.textContent + (ok ? '' : '。' + x.error), !ok);
        document.dispatchEvent(new Event('job-done'));
        break;
      }
    }
    await new Promise(r => setTimeout(r, shown ? 700 : 3000));
  }
  clearInterval(clock);
  return j;
}

// Starts a background job and tells the person how it ends.
export async function job(p) {
  const j = await p;
  toast(j.title + '：已開始');
  watch(j.id);
  return j;
}
async function watch(id) {
  for (let wait = 1000; ; wait = Math.min(wait * 1.3, 8000)) {
    await new Promise(r => setTimeout(r, wait));
    let j;
    try { j = (await api('jobs')).find(x => x.id === id); } catch (e) { if (e.status === 401) return; continue; }
    if (!j) return;
    if (j.state !== 'running') {
      toast(j.title + (j.state === 'done' ? '：完成' : '：失敗。' + j.error), j.state !== 'done');
      document.dispatchEvent(new Event('job-done'));
      return;
    }
  }
}
