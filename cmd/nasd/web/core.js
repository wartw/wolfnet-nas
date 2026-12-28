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

export async function api(path, body, method) {
  let r;
  try {
    r = await fetch('/api/' + path, {
      method: method || (body === undefined ? 'GET' : 'POST'),
      headers: { 'X-NAS': '1', ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}) },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch { throw new ApiError('連不上 NAS，請檢查網路', 0); }
  const j = await r.json().catch(() => ({}));
  if (!r.ok) {
    if (r.status === 401 && path !== 'login') document.dispatchEvent(new Event('signed-out'));
    throw new ApiError(j.error || '發生錯誤（' + r.status + '）', r.status);
  }
  return j;
}
export async function upload(path, file) {
  let r;
  try { r = await fetch('/api/' + path, { method: 'POST', headers: { 'X-NAS': '1', 'Content-Type': 'application/octet-stream' }, body: file }); } catch { throw new ApiError('上傳中斷，請再試一次', 0); }
  const j = await r.json().catch(() => ({}));
  if (!r.ok) throw new ApiError(j.error || '發生錯誤（' + r.status + '）', r.status);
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
  lock: 'M6 11h12v9H6zM8.500 11V8a3.500 3.500 0 0 1 7 0v3M12 14.500v2',
  file: 'M6 3h8l4 4v14H6zM14 3v4h4',
  image: 'M4 5h16v14H4zM4 16l4.500-4.500L13 16l3-3 4 4M15.500 9h.01',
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
