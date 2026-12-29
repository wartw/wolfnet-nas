// The page with all programs, and with the switches of the widgets. It covers
// the home page, as on a phone.
import { h, btn, icon, input } from './core.js';
import { paint } from './widgets.js';
import { look } from './catalog.js';

export const launch = (a, onclick, title) => h('button', { class: 'launch', type: 'button', 'data-id': a.id, title, onclick }, h('span', { class: 'tile', style: 'background:' + a.color }, icon(a.icon)), h('span', { class: 'lname' }, a.name));

// d: { all(), pinned(id), pin(id, on), open(a), menu(id, x, y), store(), more(), stopped(id), wid, kinds(), closed() }
export function programs(area, d, tab = 'apps', edit = false) {
  let q = '';
  const before = document.activeElement;
  const box = h('div', { class: 'draw-in' }), nav = h('div', { class: 'seg', role: 'tablist' }), tools = h('div', { class: 'row' });
  const find = input('q', '', { type: 'search', placeholder: '搜尋程式', 'aria-label': '搜尋程式', oninput: () => { q = find.value.trim().toLowerCase(); draw(); } });
  const el = h('div', { class: 'drawer', role: 'dialog', 'aria-label': '全部程式' }, h('div', { class: 'draw-top' }, nav, h('span', { class: 'grow' }, find), tools, h('button', { class: 'dbtn', type: 'button', title: '關閉', 'aria-label': '關閉', onclick: () => close() }, icon('shut'))), box);
  const close = why => { if (!el.isConnected) return; el.remove(); removeEventListener('keydown', esc); d.closed(why); if (!why && before?.isConnected) before.focus({ preventScroll: true }); };
  const esc = e => { if (e.key === 'Escape' && !document.querySelector('.pop,dialog[open]')) close(); };

  const cell = a => {
    const on = d.pinned(a.id);
    let held = 0, kill = false;
    const b = launch(a, () => {
      if (kill) { kill = false; return; }
      if (!edit) { close('open'); return d.open(a); }
      d.pin(a.id, !on); draw();
      box.querySelector('[data-id="' + a.id + '"]')?.focus({ preventScroll: true });
    });
    if (d.stopped(a.id)) { b.classList.add('off'); b.title = '已停止'; }
    if (edit) { b.append(h('span', { class: 'badge' + (on ? ' on' : ''), 'aria-hidden': 'true' }, icon(on ? 'tick' : 'plus'))); b.setAttribute('aria-pressed', String(on)); }
    b.addEventListener('contextmenu', e => { e.preventDefault(); if (kill) return; const r = b.getBoundingClientRect(); d.menu(a.id, e.clientX || r.left, e.clientY || r.bottom); });
    b.addEventListener('pointerdown', e => { kill = false; if (e.pointerType === 'mouse' || edit) return; held = setTimeout(() => { kill = true; d.menu(a.id, e.clientX, e.clientY); }, 450); });
    for (const t of ['pointerup', 'pointercancel', 'pointerleave']) b.addEventListener(t, () => clearTimeout(held));
    return b;
  };
  const card = k => {
    const sw = h('input', { type: 'checkbox', role: 'switch', class: 'sw', checked: d.wid.has(k.id), 'aria-label': '在首頁顯示' + k.name, onchange: () => sw.checked ? d.wid.add(k.id) : d.wid.drop(k.id) });
    return h('div', { class: 'gal-c' + (k.w > 4 ? ' full' : ''), 'data-id': k.id }, h('label', { class: 'gal-t' }, h('span', {}, h('b', {}, k.name), h('span', { class: 'small' }, k.about)), sw), h('div', { class: 'wid demo', 'aria-hidden': 'true', style: k.w > 4 && matchMedia('(max-width:720px)').matches ? '' : 'height:' + (k.h * 120 - 20) + 'px' }, h('div', { class: 'wid-in' }, paint(k, k.w, k.h))));
  };
  const words = a => (a.name + ' ' + (a.like || '') + ' ' + (a.desc || '') + ' ' + look(a.id).desc + ' ' + look(a.id).words).toLowerCase();
  function draw() {
    nav.replaceChildren(...[['apps', '程式'], ['widgets', '小工具']].map(([k, t]) => h('button', { type: 'button', role: 'tab', 'aria-selected': String(tab === k), class: tab === k ? 'on' : '', onclick: () => { tab = k; draw(); } }, t)));
    find.hidden = tab !== 'apps';
    tools.replaceChildren(...(tab === 'apps' ? [h('button', { class: 'dbtn txt' + (edit ? ' on' : ''), type: 'button', 'aria-pressed': String(edit), onclick: () => { edit = !edit; draw(); } }, edit ? '完成' : '編輯首頁')] : []));
    if (tab === 'widgets') { const l = d.kinds(); return box.replaceChildren(h('p', { class: 'dhelp' }, l.length ? '打開就會出現在首頁。在首頁可以拖動換位置，拉右下角改大小；手機長按看選項。' : '你的帳號目前沒有可以使用的小工具。'), h('div', { class: 'gal' }, l.map(card))); }
    const hit = a => !q || words(a).includes(q), sec = (t, l) => l.length ? [h('h2', {}, t), h('div', { class: 'dgrid' }, l.map(cell))] : [], l = d.all().filter(hit);
    const own = l.filter(a => !a.mod && !a.port && !a.docker), mine = l.filter(a => a.mod || a.docker), more = q ? d.more().filter(hit) : [], shop = t => h('div', { class: 'dempty' }, h('p', {}, t), btn('開啟應用商店', () => { close('open'); d.store(); }));
    box.replaceChildren(...[edit && h('p', { class: 'dhelp' }, '點一下圖示，加到首頁或從首頁移除。'), ...sec('NAS 內建', own), ...sec('從商店安裝', mine),
      !q && !mine.length && d.store && shop('虛擬機、S3 伺服器、相簿等功能，需要時再從商店安裝。'), more.length > 0 && shop('商店裡還有：' + more.map(a => a.name).join('、')), q && !l.length && !more.length && h('p', { class: 'dhelp' }, '找不到「' + find.value.trim() + '」。')].filter(Boolean));
  }
  area.append(el); draw(); addEventListener('keydown', esc);
  nav.querySelector('.on').focus({ preventScroll: true });
  return { close, draw: () => { if (el.isConnected && !(tab === 'widgets' && box.childElementCount)) draw(); } };
}
