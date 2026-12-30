// The first steps after the account is made. Every step can be skipped, and
// what is done already shows as done, so it can be opened again at any time.
import { h, api, act, btn, bytes, field, input, select, toast } from './core.js';
import { createVolume, editShare, editUser, sysVolume, tag } from './views.js';
import { firewall } from './gateway.js';
import { ddns } from './system.js';

const usable = d => d.use === 'free' || d.use === 'foreign';

export function guide(me, open) {
  let at = 0;
  const box = h('div', { class: 'guide-in' }), nav = h('ol', { class: 'guide-nav' }), foot = h('footer', {});
  const d = h('dialog', { class: 'wide guide', 'aria-label': '設定引導' }, h('header', {}, h('h2', {}, '設定引導')), nav, box, foot);
  const end = async () => { await api('guide', {}).catch(() => {}); d.close(); };
  d.addEventListener('cancel', e => { if (e.target === d) { e.preventDefault(); } });
  d.addEventListener('close', e => { if (e.target === d) d.remove(); });

  const steps = [
    { name: '名稱和時區', done: async () => { const o = await api('overview'); return !/^(nas|localhost|ubuntu)$/i.test(o.host); }, draw: async () => {
      const [o, t, z] = await Promise.all([api('overview'), api('time'), api('time/zones')]);
      const mine = Intl.DateTimeFormat().resolvedOptions().timeZone, guess = z.includes(mine) ? mine : t.zone;
      const n = input('n', o.host, { required: true, maxlength: 15 }), zo = select('z', z.map(x => [x, x.replace(/_/g, ' ')]), guess);
      return { body: [h('p', {}, '幫這台 NAS 取個名字，在電腦的「網路」裡會用這個名稱出現。'), field('NAS 名稱', n, '英文、數字和 -，最多 15 個字'), field('時區', zo, guess === t.zone ? '跟你的電腦相同' : '已依你的電腦選好，NAS 目前是 ' + t.zone)],
        next: async () => { if (n.value.trim() !== o.host) await api('hostname', { name: n.value.trim() }); if (zo.value !== t.zone) await api('time', { zone: zo.value, ntp: t.ntp, servers: t.servers, set: '' }); } };
    } },
    { name: '儲存空間', done: async () => (await api('volumes')).length > 0, draw: async () => {
      const [v, l, k, y] = await Promise.all([api('volumes'), api('levels'), api('disks'), api('sysdisk')]), free = k.filter(usable), jobs = (await api('jobs')).filter(j => j.state === 'running');
      return { body: [h('p', {}, '選幾顆硬碟組成儲存空間，檔案都放在這裡。兩顆以上可以在一顆硬碟壞掉時保住資料。'),
        v.map(x => h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', {}, x.name), tag('已建立', 'ok')), h('div', { class: 'small dim' }, x.levelName + '，共 ' + bytes(x.size)))),
        jobs.map(j => h('p', { class: 'note' }, j.title + '…完成後會自動出現在這裡')),
        !v.length && !free.length && !jobs.length && [h('p', { class: 'note warn' }, '沒有可用的硬碟。接上硬碟後，這裡會自動出現。'), y.data.state === 'free' && h('p', { class: 'small' }, '只有這組硬碟的話，也可以用系統碟剩下的 ' + bytes(y.data.size) + '，但會加快硬碟老化，壞掉時系統和資料可能一起失效。'), y.data.state === 'free' && h('div', {}, btn('用系統碟存資料', () => sysVolume(y.data).then(draw)))],
        free.length > 0 && !jobs.length && h('div', {}, btn(v.length ? '再建立一個' : '建立儲存空間（可用硬碟 ' + free.length + ' 顆）', () => createVolume(free, l).then(draw), v.length ? '' : 'main'))], key: [v, k.length, jobs.map(j => j.title)] };
    } },
    { name: '共享資料夾', done: async () => (await api('shares')).length > 0, draw: async () => {
      const [s, v, u, g] = await Promise.all(['shares', 'volumes', 'users', 'groups'].map(p => api(p)));
      return { body: [h('p', {}, '電腦和手機連到 NAS 時，看到的就是共享資料夾，例如「照片」、「文件」。'),
        s.map(x => h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', { class: 'break' }, x.name), tag('已建立', 'ok')), h('div', { class: 'small dim break' }, 'Windows 路徑：\\\\' + location.hostname + '\\' + x.name))),
        v.length ? h('div', {}, btn(s.length ? '再新增一個' : '新增共享資料夾', () => editShare(null, v, u, g, true).then(draw), s.length ? '' : 'main')) : h('p', { class: 'note warn' }, '要先建立儲存空間。'), !v.length && h('div', {}, btn('回上一步', () => go(at - 1)))], key: [s, v.length] };
    } },
    { name: '使用者', done: async () => (await api('users')).length > 1, draw: async () => {
      const [u, g] = await Promise.all([api('users'), api('groups')]);
      return { body: [h('p', {}, '幫家人或同事各建一個帳號，就能分開設定權限。只有你自己用的話，可以跳過。'),
        h('div', { class: 'row' }, u.map(x => tag(x.name + (x.admin ? '（管理員）' : ''), x.name === me.name ? '' : 'ok'))), h('div', {}, btn('新增使用者', () => editUser(null, g, true).then(draw), 'main'))], key: u };
    } },
    { name: '防火牆和 DDNS', done: async () => { const [f, n] = await Promise.all([api('firewall'), api('ddns')]); return !!f.conf?.on || (Array.isArray(n) ? n : n.list || []).length > 0; }, draw: async () => {
      const b = h('div', { class: 'stack' }), show = (fn, on) => { b.replaceChildren(); fn(b); tabs.forEach(t => t.classList.toggle('main', t === on)); };
      const tabs = [h('button', { class: 'btn', type: 'button', onclick: e => show(firewall, e.currentTarget) }, '防火牆'), h('button', { class: 'btn', type: 'button', onclick: e => show(ddns, e.currentTarget) }, 'DDNS')];
      show(firewall, tabs[0]);
      return { body: [h('p', {}, 'NAS 直接接在網際網路上時，請開啟防火牆。DDNS 讓你在外面用固定的網址連回來。只在家裡用的話，可以跳過。'), h('div', { class: 'row' }, tabs), b] };
    } },
  ];

  let key = '', cur = null, turn = 0;
  async function draw(quiet) {
    const n = ++turn, s = steps[at], y = box.scrollTop;
    if (!quiet) { box.replaceChildren(h('p', { class: 'dim' }, '載入中…')); if (!nav.firstChild) nav.append(...steps.map((x, i) => h('li', {}, h('button', { type: 'button', class: i ? '' : 'on' }, h('span', {}, String(i + 1)), x.name)))); }
    let r;
    try { r = await s.draw(); } catch (e) { if (quiet) return; r = { body: [h('p', { class: 'note bad' }, e.message)] }; }
    const k = JSON.stringify(r.key || '');
    if (n !== turn || !d.isConnected || quiet && k === key) return;
    key = k; cur = r;
    box.replaceChildren(h('h3', {}, (at + 1) + '. ' + s.name), ...[r.body].flat(9).filter(Boolean));
    box.scrollTop = quiet ? y : 0;
    marks();
  }
  async function marks() {
    const ok = await Promise.all(steps.map(s => s.done().catch(() => false)));
    nav.replaceChildren(...steps.map((s, i) => h('li', {}, h('button', { type: 'button', class: (i === at ? 'on ' : '') + (ok[i] ? 'ok' : ''), 'aria-current': i === at ? 'step' : null, onclick: () => go(i) }, h('span', {}, ok[i] ? '✓' : String(i + 1)), s.name))));
    foot.replaceChildren(btn('結束引導', end), h('span', { style: 'flex:1' }), at > 0 && btn('上一步', () => go(at - 1)) || '', at < steps.length - 1 && !ok[at] ? btn('跳過這一步', () => go(at + 1)) : '',
      btn(at < steps.length - 1 ? '下一步' : '完成', async () => { if (cur?.next) await cur.next(); if (at < steps.length - 1) go(at + 1); else { await end(); toast('設定完成，之後可以從「設定」再打開引導'); } }, 'main'));
  }
  function go(i) { at = Math.max(0, Math.min(steps.length - 1, i)); cur = null; key = ''; draw(); }
  const live = () => { if (d.isConnected && cur?.key) draw(true); };
  document.addEventListener('job-done', live); document.addEventListener('nas-changed', live);
  const t = setInterval(() => { if (d.isConnected) return live(); clearInterval(t); document.removeEventListener('job-done', live); document.removeEventListener('nas-changed', live); }, 3000);
  document.body.append(d);
  d.showModal();
  go(0);
}
