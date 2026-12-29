import { liveCard } from './live.js';
import { h, api, upload, del, act, btn, bytes, when, field, input, check, select, dialog, confirmBox, typeToConfirm, toast, secretRow, job, confirmLock, span } from './core.js';
import { schedule, network, time, ddns, certs, domain, machine, care, recovery } from './system.js';
import { firewall, gateway } from './gateway.js';
import { remote } from './remote.js';
import { machines, devices } from './vm.js';
import { computers } from './pcs.js';
import { functions } from './fn.js';
import { releaseBox } from './release.js';

export const tag = (t, c = '') => h('span', { class: 'tag ' + c }, t);
export const table = (heads, rows) => h('div', { class: 'scroll' }, h('table', {}, h('thead', {}, h('tr', {}, heads.map(x => h('th', {}, x)))), h('tbody', {}, rows)));
export const tr = (...c) => h('tr', {}, c.map(x => x && typeof x === 'object' && 'act' in x ? h('td', { class: 'act' }, x.act) : h('td', {}, x)));
const meter = p => h('div', { class: 'meter' + (p > 95 ? ' bad' : p > 85 ? ' warn' : ''), role: 'meter', 'aria-valuenow': Math.round(p), 'aria-valuemin': 0, 'aria-valuemax': 100, 'aria-label': '已使用' }, h('i', { style: 'width:' + Math.min(100, p) + '%' }));
export const head = (t, ...b) => h('div', { class: 'row between' }, h('h2', {}, t), h('div', { class: 'row' }, b));
export const empty = t => h('p', { class: 'note' }, t);

// A view that loads data, draws it, and draws again after each change.
export function live(body, load, draw) {
  const box = h('div', { class: 'body', style: 'padding:0;overflow:visible;flex:none' });
  body.append(box);
  let last, typed = false, busy = false, took = 0, at = 0;
  // Nobody loses what they were typing: a form that was touched stays until
  // it is saved. Folds and places that were scrolled to stay as well.
  for (const t of ['input', 'change']) box.addEventListener(t, e => { if (e.target.closest('form')) typed = true; });
  const show = x => {
    const open = [...box.querySelectorAll('details')].map(d => d.open), top = [...box.querySelectorAll('.scroll,pre')].map(e => [e.scrollTop, e.scrollLeft]), first = last === undefined;
    const out = body.closest('.body'), y = out?.scrollTop;
    box.replaceChildren(...[x].flat(9).filter(Boolean));
    if (first) return;
    const d = [...box.querySelectorAll('details')], s = [...box.querySelectorAll('.scroll,pre')];
    if (d.length === open.length) d.forEach((e, i) => { e.open = e.open || open[i]; });
    if (s.length === top.length) s.forEach((e, i) => { [e.scrollTop, e.scrollLeft] = top[i]; });
    if (out) out.scrollTop = y;
  };
  const again = async quiet => {
    quiet = quiet === 'quiet';
    if (busy && quiet) return;
    busy = true;
    const t0 = performance.now();
    try {
      const d = await load(), k = JSON.stringify(d);
      took = performance.now() - t0;
      if (quiet && (k === last || typed || box.contains(document.activeElement) && document.activeElement.matches('input,select,textarea') || String(getSelection()) && box.contains(getSelection().anchorNode))) return;
      if (!quiet) typed = false;
      show(draw(d, again)); last = k;
    } catch (e) { if (!quiet) { box.replaceChildren(h('p', { class: 'note bad' }, e.message)); last = ''; } }
    finally { busy = false; at = performance.now(); }
  };
  const visible = () => box.isConnected && box.offsetParent !== null && !document.hidden;
  const done = () => { if (box.isConnected) again(); }, soon = () => visible() && again('quiet');
  document.addEventListener('job-done', done);
  document.addEventListener('nas-changed', soon);
  const timer = setInterval(() => {
    if (!box.isConnected) { if (at) { clearInterval(timer); document.removeEventListener('job-done', done); document.removeEventListener('nas-changed', soon); } return; }
    if (visible() && performance.now() - at > Math.max(1900, took * 5)) again('quiet'); // slow ones less often
  }, 500);
  again();
  return again;
}
export function menu(body, want, items) {
  if (!items) { items = want; want = null; }
  const start = Math.max(0, items.findIndex(x => x[0] === want));
  const nav = h('div', { class: 'menu' }), box = h('div', { class: 'stack', style: 'gap:18px' });
  body.append(nav, box);
  items.forEach(([label, fn], i) => { const b = h('button', { onclick: () => { nav.querySelector('.on')?.classList.remove('on'); b.classList.add('on'); box.replaceChildren(); fn(box); } }, label); nav.append(b); if (i === start) setTimeout(() => { b.click(); b.scrollIntoView({ block: 'nearest', inline: 'nearest' }); }); });
}

// ---- storage ----
const health = { healthy: ['正常', 'ok'], degraded: ['已降級', 'bad'], rebuilding: ['重建中', 'warn'], changing: ['變更中', 'warn'], failed: ['無法使用', 'bad'] };
const useName = d => ({ free: '未使用', foreign: '有舊資料', system: '系統碟', volume: d.volume }[d.use]);

function storage(body, ctx) { menu(body, [['儲存空間', b => volumes(b, ctx)], ['檢查與最佳化', b => care(b, ctx)], ['更換硬體', b => recovery(b)]]); }
function systemDisks(y, free, again) {
  const swap = () => {
    if (!free.length) return dialog('更換系統硬碟', [h('p', {}, '沒有可用的硬碟。請先裝上新的硬碟，至少 ' + bytes(y.need) + '。')], { cancel: '知道了' });
    const old = y.health === 'degraded' ? y.disks.filter(d => !d.ok) : y.disks, pick = select('disk', free.map(d => [d.id, d.name + '，' + bytes(d.size) + (d.use === 'foreign' ? '，裡面有資料' : '')]));
    const name = input('cf', '', { required: true, autocapitalize: 'off' });
    return dialog('更換系統硬碟', [h('p', {}, 'NAS 會把系統複製到新硬碟，過程中可以繼續使用。'), y.health === 'degraded' && !old.length ? null : field('要換掉的硬碟', select('old', [...(y.health === 'degraded' ? [['', '已經拔掉的那一顆']] : []), ...old.map(d => [d.name, d.name])])), field('新硬碟', pick), h('p', { class: 'note' }, '新硬碟會全部清空，無法復原。'), field('輸入新硬碟的名稱確認，例如 ' + free[0].name, name)],
      { ok: '清空並更換', danger: true, onok: f => job(api('sysdisk/replace', { disk: f.disk.value, old: f.old ? f.old.value : '', confirm: f.cf.value.trim() })) }).then(again);
  };
  return h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', {}, y.kind === 'zfs' ? 'ZFS 鏡像' : 'RAID 1'), tag(...{ healthy: ['正常', 'ok'], rebuilding: ['重建中 ' + Math.max(0, y.progress).toFixed(0) + '%', 'warn'], degraded: ['缺少硬碟', 'bad'] }[y.health])),
    h('div', { class: 'small' }, y.disks.map(d => d.name + (d.ok ? '' : '（故障或重建中）')).join('、') + '，應有 ' + y.want + ' 顆'), y.health === 'degraded' && h('p', { class: 'small' }, 'NAS 仍可使用，但剩下的硬碟壞掉就無法開機，請盡快更換。'),
    y.health !== 'rebuilding' && h('div', {}, btn('更換硬碟', swap, y.health === 'degraded' ? 'main' : 'sm')));
}
function volumes(body, ctx) {
  const again = live(body, async () => { const [v, d, l, y] = await Promise.all([api('volumes'), api('disks'), api('levels'), api('sysdisk')]); return { v, d, l, y, f: d.some(x => x.use === 'foreign') ? await api('foreign') : [] }; }, ({ v, d, l, y, f }, again) => {
    const free = d.filter(x => x.use === 'free' || x.use === 'foreign');
    return [
      head('儲存空間', btn('建立儲存空間', () => createVolume(free, l), 'main')),
      v.length ? h('div', { class: 'stack' }, v.map(x => volume(x, free, again))) : empty(free.length ? '還沒有儲存空間。選幾顆硬碟，建立第一個。' : '還沒有儲存空間，也沒有可用的硬碟。'),
      f.length > 0 && [h('h2', {}, '之前的儲存空間'), h('div', { class: 'stack' }, f.map(x => h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', {}, x.name), x.locked.length ? tag('有未到期的鎖定', 'warn') : tag('可以加回')), h('div', { class: 'small break' }, '硬碟：' + x.disks.join('、') + (x.shares.length ? '。資料夾：' + x.shares.join('、') : '')),
        x.locked.length > 0 && h('p', { class: 'small' }, '「' + x.locked.join('、') + '」裡有上鎖的檔案，這些硬碟不能清空。'), x.known ? h('div', {}, h('div', { class: 'stack', style: 'gap:8px' }, x.sealed && !v.length && h('p', { class: 'small' }, '這裡有舊 NAS 的設定備份（' + when(x.saved) + '）。有復原金鑰的話，帳號、權限、設定和所有儲存空間可以一次接回。'), h('div', { class: 'row' }, x.sealed && !v.length && btn('整台接回', () => dialog('接回舊 NAS', [h('p', {}, '會恢復舊 NAS 的帳號、權限、設定、應用和儲存空間，加密資料夾也會解鎖。網路設定維持這台目前的。檔案上鎖的期限不變。'), field('復原金鑰', input('k', '', { required: true, autocomplete: 'off', autocapitalize: 'characters', spellcheck: 'false', placeholder: 'NAS-XXXXXXX-…' }))], { ok: '接回', onok: f => job(api('foreign/' + x.id + '/restore', { key: f.k.value })) }), 'main'),
          btn(x.sealed && !v.length ? '只加回儲存空間' : '加回來', () => dialog('加回 ' + x.name + '？', [h('p', {}, '儲存空間、共享資料夾和裡面的檔案都會恢復。帳號不會恢復，請之後重新設定權限。'), x.sealed && !v.length && h('p', { class: 'note' }, '這樣做之後，就不能再用這份備份整台接回。'), field('復原金鑰（選填）', input('k', '', { autocomplete: 'off', autocapitalize: 'characters', spellcheck: 'false' }), '填了會順便解鎖加密資料夾。沒有的話，之後用加密密碼解鎖')], { ok: '加回來', onok: f => job(api('foreign/' + x.id + '/adopt', { key: f.k.value })) }), x.sealed && !v.length ? '' : 'main')))) : h('p', { class: 'small dim' }, '不是這套系統建立的，無法加回。'))))],
      y.kind && [h('h2', {}, '系統硬碟'), systemDisks(y, free, again)],
      h('h2', {}, '硬碟'),
      h('div', { class: 'bays' }, d.map(disk)),
    ];
  });
  ctx.every(10000, again);
}
const verdict = { ok: ['健康', 'ok'], watch: ['需要留意', 'warn'], bad: ['有故障風險', 'bad'], unknown: ['無 SMART', ''] };
function disk(d) {
  return h('div', { class: 'bay ' + (d.health.level === 'bad' ? 'bad' : d.use) }, h('div', { class: 'row between' }, h('b', {}, d.name), h('span', { class: 'num' }, bytes(d.size))),
    h('div', { class: 'small break' }, d.model || '未知型號'), h('div', { class: 'small dim break' }, d.serial),
    h('div', { class: 'small' }, (d.ssd ? 'SSD' : 'HDD') + (d.smart.temp ? '，' + d.smart.temp + '°C' : '')),
    h('div', { class: 'row', style: 'margin-top:4px' }, tag(useName(d)), tag(...verdict[d.health.level])),
    d.health.level !== 'unknown' && d.health.why.map(w => h('div', { class: 'small' }, w)));
}
function volume(v, free, again) {
  const [t, c] = health[v.health], can = a => v.actions.includes(a), p = v.size ? v.used / v.size * 100 : 0;
  const op = (title, action) => btn(title, () => diskOp(v, free, title, action));
  return h('div', { class: 'card' },
    h('div', { class: 'row between' }, h('div', { class: 'row' }, h('h3', {}, v.name), tag(t, c)), h('span', { class: 'dim small' }, v.levelName + '，' + ({ zfs: 'ZFS', btrfs: 'Btrfs', ext4: 'ext4', xfs: 'XFS' }[v.fs]))),
    meter(p), h('div', { class: 'small num' }, '已用 ' + bytes(v.used) + '，共 ' + bytes(v.size)),
    v.detail && h('div', { class: 'small' }, v.detail + (v.progress >= 0 ? ' ' + v.progress + '%' : '')),
    h('div', { class: 'row small' }, v.members.map(m => tag(m.disk + '：' + ({ ONLINE: '正常', in_sync: '正常', AVAIL: '待命', INUSE: '使用中', spare: '備援' }[m.state] || m.state) + (m.role === '熱備援' || m.role === '快取' ? '（' + m.role + '）' : ''), /ONLINE|in_sync|AVAIL|INUSE|spare/.test(m.state) ? '' : 'bad'))),
    h('div', { class: 'row' },
      can('replace') && op('更換硬碟', 'replace'), can('change') && btn('變更硬碟或模式', () => changeVolume(v, free).then(again), 'main'),
      can('spare') && op('加熱備援', 'spare'), can('cache') && op('加 SSD 快取', 'cache'),
      btn('檢查資料', () => job(api('volumes/' + v.name + '/scrub', {}))),
      btn('刪除', () => typeToConfirm('刪除 ' + v.name + '？', '上面的資料會全部消失，無法復原。', v.name, '刪除', () => job(del('volumes/' + v.name + '?confirm=' + v.name))), 'bad')));
}
const diskPick = (free, multi, onchange) => free.length ? h('div', { class: 'stack', style: 'gap:8px' }, free.map(d => h('label', { class: 'c pick' }, h('input', { type: multi ? 'checkbox' : 'radio', name: 'disk', value: d.id, 'data-old': d.use === 'foreign', onchange }),
  h('span', {}, h('b', {}, d.name + ' '), bytes(d.size) + (d.ssd ? ' SSD ' : ' '), h('span', { class: 'dim small break' }, d.model + ' ' + d.serial), d.use === 'foreign' && h('div', { class: 'small', style: 'color:var(--warn)' }, '上面有舊資料'))))) : empty('沒有可用的硬碟。');
const picked = f => [...f.querySelectorAll('input[name=disk]:checked')];
const wipeBox = () => check('wipe', '我知道所選硬碟上的資料會全部清除', false, { required: true });

export function createVolume(free, levels) {
  const rec = h('div', { class: 'stack', style: 'gap:8px' }), fs = field('檔案系統', select('fs', [['btrfs', 'Btrfs（有快照，建議）'], ['ext4', 'ext4'], ['xfs', 'XFS']], 'btrfs'));
  const upd = () => {
    const ds = picked(disks).map(i => free.find(d => d.id === i.value)), n = ds.length, sz = ds.map(d => d.size).sort((a, b) => a - b), low = sz[0] || 0, sum = sz.reduce((a, b) => a + b, 0), old = rec.querySelector(':checked')?.value;
    const cap = l => ({ mirror: low, raidz1: low * (n - 1), raidz2: low * (n - 2), raidz3: low * (n - 3), raid10: low * n / 2, stripe: sum, hybrid1: sum - (sz[n - 1] || 0), hybrid2: sum - (sz[n - 1] || 0) - (sz[n - 2] || 0), raid1: low, raid5: low * (n - 1), raid6: low * (n - 2), raid0: low * n, linear: sum, basic: low }[l.id]);
    const ok = l => n >= l.min && !(l.id === 'raid10' && n % 2) && !(l.id === 'basic' && n > 1);
    const best = { 1: 'zfs/stripe', 2: 'zfs/mirror', 3: 'zfs/raidz1' }[n] || 'zfs/raidz2', cur = old && ok(levels.find(l => l.kind + '/' + l.id === old)) ? old : best;
    rec.replaceChildren(...(n ? levels.filter(ok) : []).map(l => { const v = l.kind + '/' + l.id; return h('label', { class: 'c pick' }, h('input', { type: 'radio', name: 'level', value: v, checked: v === cur, onchange: showFS }), h('span', {}, h('b', {}, l.name), ' 約 ' + bytes(cap(l)), h('div', { class: 'small dim' }, l.desc))); }));
    if (!n) rec.append(h('p', { class: 'dim small' }, '選好硬碟後，這裡會列出可用的類型和容量。'));
    showFS();
  };
  const showFS = () => { fs.hidden = !(rec.querySelector(':checked')?.value || '').startsWith('md/'); };
  const disks = diskPick(free, true, upd);
  upd();
  return dialog('建立儲存空間', [h('span', { class: 'lab' }, '硬碟'), disks, h('span', { class: 'lab' }, 'RAID 類型'), rec, fs, wipeBox()], {
    wide: true, ok: '建立', onok: async f => { const [kind, level] = (f.level?.value || '').split('/'); if (!level) throw new Error('請選擇硬碟和 RAID 類型'); await job(api('volumes', { kind, level, fs: f.fs.value, disks: picked(f).map(i => i.value), wipe: f.wipe.checked })); } });
}
function diskOp(v, free, title, action) {
  const old = action === 'replace' && field('要換掉的硬碟', select('old', [['', '已經拔掉或故障消失的那顆'], ...[...new Set(v.members.map(m => m.disk))].map(d => [d, d])], ''));
  return dialog(title + '：' + v.name, [old, h('span', { class: 'lab' }, action === 'replace' ? '新硬碟' : '硬碟'), diskPick(free, false), wipeBox()], {
    ok: title, onok: f => job(api('volumes/' + v.name + '/disk', { action, disks: picked(f).map(i => i.value), old: f.old?.value || '', wipe: true })) });
}

// Three steps: choose, read the checks and tick every risk, type the name.
async function changeVolume(v, free) {
  const { options, members, groups } = await api('volumes/' + v.name + '/change'), url = 'volumes/' + v.name + '/change';
  const list = h('div', { class: 'stack', style: 'gap:8px' }, options.map(o => h('label', { class: 'c pick' + (o.why ? ' off' : '') }, h('input', { type: 'radio', name: 'opt', value: o.id, disabled: !!o.why }), h('span', {}, h('b', {}, o.title), h('div', { class: 'small dim' }, o.why || o.desc)))));
  let opt;
  if (!await dialog('變更 ' + v.name, [h('p', { class: 'small' }, '目前是 ' + v.levelName + '，' + members.length + ' 顆硬碟。先選要做什麼，下一步會檢查，確認後才會開始。'), list], { wide: true, ok: '下一步', onok: f => { opt = options.find(o => o.id === f.opt?.value); if (!opt) throw new Error('請選擇一項'); return true; } })) return;
  let req, plan;
  const zlv = [['mirror', 'ZFS 鏡像（2 顆以上）'], ['raidz1', 'ZFS RAID-Z1（3 顆以上，可壞 1 顆）'], ['raidz2', 'ZFS RAID-Z2（4 顆以上，可壞 2 顆）'], ['raidz3', 'ZFS RAID-Z3（5 顆以上，可壞 3 顆）'], ['raid10', 'ZFS 鏡像條帶（4 顆以上，偶數）'], ['stripe', 'ZFS 單碟／條帶（沒有容錯）']];
  const wantNew = opt.add > 0 || opt.id === 'add' || opt.id === 'move', many = !opt.max || opt.max > 1;
  const dropBox = opt.drop !== 0 && h('div', {}, h('span', { class: 'lab' }, opt.drop > 0 ? '要移除的硬碟（選 ' + opt.drop + ' 顆）' : '要移除的硬碟（至少保留 ' + opt.keep + ' 顆）'), groups.some(g => g.length > 1) && v.level === 'raid10' && h('p', { class: 'small dim' }, '鏡像分組：' + groups.map(g => g.join('＋')).join('，')), members.map(m => check('drop', m, false, { value: m })));
  if (!await dialog(opt.title + '：' + v.name, [h('p', {}, opt.desc), opt.id === 'move' && field('新的模式', select('lv', zlv, 'raidz2')), dropBox, wantNew && h('span', { class: 'lab' }, opt.add > 0 ? '新硬碟（至少 ' + opt.add + ' 顆' + (opt.mult ? '，' + opt.mult + ' 的倍數' : '') + '）' : '新硬碟'), wantNew && diskPick(free, many)], { wide: true, ok: '開始檢查', onok: async f => {
    req = { id: opt.id, level: f.lv?.value || '', disks: picked(f).map(i => i.value), drop: [...f.querySelectorAll('[name=drop]:checked')].map(i => i.value) };
    plan = await api(url + '/check', req); return true; } })) return;
  const icon = { ok: ['通過', 'ok'], warn: ['注意', 'warn'], block: ['不能繼續', 'bad'] }, side = (t, s) => h('div', { class: 'card' }, h('div', { class: 'small dim' }, t), h('b', {}, s.level), h('div', { class: 'small num' }, s.disks + ' 顆硬碟，' + bytes(s.size)), h('div', { class: 'small' }, s.failures ? '可壞 ' + s.failures + ' 顆' : '沒有容錯'));
  const time = plan.hours < 1 ? '不到 1 小時' : plan.hours < 48 ? '約 ' + Math.ceil(plan.hours) + ' 小時' : '約 ' + Math.ceil(plan.hours / 24) + ' 天';
  const report = [h('div', { class: 'grid2' }, side('現在', plan.before), side('之後', plan.after)), h('p', { class: 'small' }, '預估時間：' + time + '。實際時間看硬碟速度和使用量。'),
    h('span', { class: 'lab' }, '檢查結果'), h('div', { class: 'stack', style: 'gap:8px' }, plan.checks.map(c => h('div', { class: 'row', style: 'align-items:flex-start;flex-wrap:nowrap' }, tag(...icon[c.state]), h('span', { class: 'small' }, c.text))))];
  if (plan.blocked) { await dialog('檢查沒有通過', [...report, h('p', { class: 'note bad' }, '請先處理標示「不能繼續」的項目。這次沒有做任何變更。')], { wide: true }); return; }
  if (!await dialog('確認風險：' + opt.title, [...report, h('span', { class: 'lab' }, '請逐項確認'), plan.risks.map(r => check('risk', r.text, false, { value: r.id }))], { wide: true, ok: '我了解這些風險', onok: f => {
    req.accept = [...f.querySelectorAll('[name=risk]:checked')].map(i => i.value);
    if (req.accept.length < plan.risks.length) throw new Error('每一項都要勾選才能繼續'); return true; } })) return;
  await typeToConfirm('最後確認', '按下「開始變更」後就會動到 ' + v.name + ' 的硬碟' + (opt.id === 'move' ? '。' : '，而且不能取消或還原。') + '過程中請保持供電。', v.name, '開始變更', f => job(api(url, { ...req, token: plan.token, confirm: v.name })));
}

// ---- shares ----
function shares(body, ctx) {
  const boss = ctx.me.admin;
  live(body, async () => { const [s, v, u, g] = await Promise.all(['shares', 'volumes', 'users', 'groups'].map(p => api(p))); return { s, v, u, g }; }, ({ s, v, u, g }, again) => [
    head('共享資料夾', btn('新增', () => editShare(null, v, u, g, boss).then(again), 'main')),
    !v.length ? empty('請先到「儲存空間」建立一個儲存空間。') : !s.length ? empty('還沒有共享資料夾。') : h('div', { class: 'cards' }, s.map(x => h('div', { class: 'card' },
      h('div', { class: 'row between' }, h('h3', { class: 'break' }, x.name), x.encrypted && tag(x.locked ? '已上鎖' : '已解鎖', x.locked ? 'warn' : 'ok')),
      h('div', { class: 'small dim' }, x.volume + (x.quotaGB ? '，上限 ' + x.quotaGB + ' GB' : '') + (x.nfs.length ? '，NFS' : '') + (x.timeMachine ? '，Time Machine' : '')), x.desc && h('div', { class: 'small break' }, x.desc),
      x.lock.on && h('div', { class: 'small' }, tag('檔案上鎖', 'ok'), ' ' + (x.lock.auto ? '新檔案 ' + x.lock.grace + ' 分鐘沒有變動就鎖 ' + x.lock.days + ' 天' : '手動上鎖')), x.lockLeft > 0 && h('div', { class: 'small' }, '最長的鎖定還有 ' + span(x.lockLeft)),
      h('div', { class: 'row' }, !x.locked && btn('設定', () => editShare(x, v, u, g, boss).then(again), 'sm'), boss && x.snapshot && !x.locked && btn('快照', () => snapshots(x), 'sm'), boss && x.lock.on && btn('操作記錄', () => opLog(x), 'sm'),
        boss && x.encrypted && (x.locked ? btn('解鎖', () => dialog('解鎖「' + x.name + '」', field('加密密碼或復原金鑰', input('p', '', { type: 'password', required: true })), { ok: '解鎖', onok: f => api('shares/' + encodeURIComponent(x.name) + '/lock', { lock: false, passphrase: f.p.value }) }).then(again), 'sm') : btn('上鎖', async () => { await api('shares/' + encodeURIComponent(x.name) + '/lock', { lock: true }); again(); }, 'sm')),
        !x.lockLeft && btn('刪除', () => typeToConfirm('刪除「' + x.name + '」？', '裡面的檔案和快照會全部消失，無法復原。', x.name, '刪除', () => del('shares/' + encodeURIComponent(x.name) + '?confirm=' + encodeURIComponent(x.name))).then(again), 'sm bad')))))]);
}
export function editShare(x, vols, users, groups, boss) {
  const isNew = !x; x ||= { name: '', desc: '', volume: vols[0]?.name, perms: { 'g:nasusers': 'rw' }, recycle: true, nfs: [], quotaGB: 0, lock: { readers: [] } };
  const L = { grace: 10, days: 30, ...x.lock }; if (!L.grace) L.grace = 10; if (!L.days) L.days = 30;
  const auto = h('div', { class: 'grid2' }, field('幾分鐘沒有變動就上鎖', input('lg', L.grace, { type: 'number', min: 1, max: 10080 })), field('上鎖天數', input('ld', L.days, { type: 'number', min: 1, max: 3650 }), '從上鎖時開始算')), aBox = check('la', '新檔案自動上鎖', L.auto, { onchange: () => showLock() });
  const lockBox = h('div', { class: 'stack' }, h('p', { class: 'small dim' }, '上鎖的檔案在時間到之前不能修改、改名或刪除，管理員和系統也不能解除。這個資料夾只能用 SMB、WebDAV 和網頁開啟，每次讀取都會記錄。'), aBox, auto,
    h('div', {}, h('span', { class: 'lab' }, '誰能讀取和複製上鎖的檔案'), h('p', { class: 'small dim' }, '都不勾選時，能讀取這個資料夾的人都可以。管理員一律可以。檔案上鎖後就不能再更改。'), groups.map(g => check('lr', '群組 ' + g.name, L.readers?.includes('g:' + g.name), { value: 'g:' + g.name })), users.filter(u => !u.admin).map(u => check('lr', u.name, L.readers?.includes('u:' + u.name), { value: 'u:' + u.name }))));
  const onBox = check('lo', '啟用檔案上鎖（防勒索、防竄改）', L.on, { onchange: () => showLock() }), snapDays = field('快照保護天數', input('ls', L.snap || 0, { type: 'number', min: 0, max: 3650 }), '新的快照在這段時間內任何人都不能刪除。0 表示不保護。檔案變動時自動保留的版本不受這項保護');
  const vers = field('檔案變動時保留先前的版本', select('ver', [['0', '自動'], ['1', '最快每 1 分鐘'], ['5', '最快每 5 分鐘'], ['15', '最快每 15 分鐘'], ['60', '最快每小時'], ['-1', '關閉']], String(x.versions || 0)), '用戶可以在「檔案」自己還原。兩小時內的全部保留，之後逐漸減少，最久 30 天。會占用儲存空間');
  const showLock = () => { lockBox.hidden = !onBox.querySelector('input').checked; auto.hidden = !aBox.querySelector('input').checked; }; showLock();
  const perm = (k, label, none) => tr(label, select('perm:' + k, [['', k[0] === 'u' ? '依群組' : '沒有權限'], ['rw', '可讀寫'], ['ro', '唯讀'], ...(none ? [['none', '禁止']] : [])], x.perms[k] || '', { 'aria-label': label + '的權限' }));
  const rules = h('div', { class: 'stack' }), rule = (r = { host: '', rw: true, mapUser: '' }) => { const e = h('div', { class: 'row nfs' }, input('nh', r.host, { placeholder: '192.168.1.0/24', 'aria-label': 'NFS 來源', style: 'flex:2;min-width:150px' }), select('nw', [['1', '可讀寫'], ['', '唯讀']], r.rw ? '1' : '', { 'aria-label': 'NFS 權限', style: 'flex:1;min-width:104px' }), select('nm', [['', '保留 UID'], ...users.map(u => [u.name, '視為 ' + u.name])], r.mapUser, { 'aria-label': 'NFS 身分', style: 'flex:1.4;min-width:120px' }), btn('移除', () => e.remove(), 'sm')); rules.append(e); };
  x.nfs.forEach(rule);
  const enc = isNew && h('div', { class: 'stack' }, check('encrypted', '加密這個資料夾（重新開機後要輸入密碼解鎖）', false, { onchange: e => { pass.hidden = !e.target.checked; } })), pass = field('加密密碼', input('passphrase', '', { type: 'password', autocomplete: 'new-password' }), '忘記密碼就無法救回資料');
  pass.hidden = true; if (enc) enc.append(pass);
  const vol = isNew && select('volume', vols.map(v => [v.name, v.name + '（' + v.fs + '）']), x.volume, { onchange: () => sync() }), sync = () => { const z = vols.find(v => v.name === (vol ? vol.value : x.volume)); if (enc) enc.hidden = z.fs !== 'zfs'; quota.hidden = snapDays.hidden = vers.hidden = !['zfs', 'btrfs'].includes(z.fs); };
  const quota = field('容量上限（GB）', input('quota', x.quotaGB, { type: 'number', min: 0 }), '0 表示不限制');
  sync();
  return dialog(isNew ? '新增共享資料夾' : '設定「' + x.name + '」', [
    isNew && field('名稱', input('name', '', { required: true, maxlength: 60 })), isNew && field('儲存空間', vol), field('說明', input('desc', x.desc)), quota, enc,
    h('span', { class: 'lab' }, '權限'), h('p', { class: 'small dim' }, '管理員一律可讀寫。使用者的設定優先於群組。'), h('div', { class: 'scroll' }, h('table', {}, h('tbody', {}, perm('g:nasusers', '所有使用者'), groups.map(g => perm('g:' + g.name, '群組 ' + g.name)), users.filter(u => !u.admin).map(u => perm('u:' + u.name, u.name, true))))),
    h('span', { class: 'lab' }, '選項'), h('div', {}, check('recycle', '刪除的檔案先放到回收桶', x.recycle), check('hidden', '在「網路上的芳鄰」隱藏', x.hidden), check('tm', '讓 Mac 用來做 Time Machine 備份', x.timeMachine)),
    vers, boss && h('span', { class: 'lab' }, '防勒索'), boss ? onBox : h('div', { hidden: true }, onBox), boss ? lockBox : h('div', { hidden: true }, lockBox), h('div', { hidden: !boss }, snapDays),
    h('div', { class: 'row between' }, h('span', { class: 'lab' }, 'NFS 來源'), btn('加入', () => rule(), 'sm')), rules,
  ], { wide: true, ok: isNew ? '建立' : '儲存', onok: async f => {
    const lock = { on: f.lo.checked, auto: f.lo.checked && f.la.checked, grace: +f.lg.value || 0, days: +f.ld.value || 0, snap: snapDays.hidden ? 0 : +f.ls.value || 0, readers: [...f.querySelectorAll('[name=lr]:checked')].map(i => i.value) };
    let ok = false;
    if (lock.auto && !(x.lock.auto && x.lock.days === lock.days)) ok = await confirmLock(lock.days, '之後放進這個資料夾的每個檔案，');
    if (lock.snap > (x.lock.snap || 0)) ok = await confirmLock(lock.snap, '之後的每份快照') || ok;
    const perms = {}; for (const s of f.querySelectorAll('[name^="perm:"]')) if (s.value) perms[s.name.slice(5)] = s.value;
    return api('shares', { lock, confirm: ok, create: isNew, name: isNew ? f.elements.namedItem('name').value.trim() : x.name, volume: vol ? vol.value : x.volume, desc: f.desc.value, perms, recycle: f.recycle.checked, hidden: f.elements.namedItem('hidden').checked, timeMachine: f.tm.checked, quotaGB: +f.quota.value || 0, versions: +f.ver.value,
      encrypted: !!(enc && !enc.hidden && f.encrypted.checked), passphrase: f.passphrase?.value || '', nfs: [...f.querySelectorAll('.nfs')].map(r => ({ host: r.querySelector('[name=nh]').value.trim(), rw: !!r.querySelector('[name=nw]').value, mapUser: r.querySelector('[name=nm]').value })).filter(r => r.host) });
  } });
}
function snapshots(x) {
  const box = h('div', { class: 'stack' }), p = 'shares/' + encodeURIComponent(x.name) + '/snapshots';
  live(box, () => api(p), (l, again) => [btn('立即建立快照', async () => { await api(p, {}); again(); }, 'main'),
    l.length ? table(['時間', '占用', ''], l.map(s => tr([when(s.time), ' ', s.auto && tag('自動'), s.ver && tag('檔案變動'), s.left > 0 && [' ', tag('受保護 ' + span(s.left), 'ok')]], bytes(s.size), { act: [btn('還原', () => confirmBox('還原到 ' + when(s.time) + '？', '整個資料夾會回到當時的內容。還原前會先為現在的狀態建立快照。' + (x.lock.on ? '這個資料夾有檔案上鎖，所以會還原到新的「還原-日期」資料夾。' : ''), '還原', () => job(api(p + '/' + s.name + '/restore', {}))), 'sm'), ' ', !(s.left > 0) && btn('刪除', async () => { await del(p + '/' + s.name); again(); }, 'sm bad')] }))) : empty('還沒有快照。要定時建立，請到「備份與排程」。')]);
  return dialog('「' + x.name + '」的快照', [h('p', { class: 'small dim' }, 'Windows 使用者也能在資料夾按右鍵，從「以前的版本」打開快照。'), box], { wide: true });
}

const opName = { read: '讀取／複製', write: '寫入', delete: '刪除', rename: '改名／移動', mkdir: '新增資料夾', lock: '上鎖', unlock: '到期解除', restore: '還原先前的版本', 'restore-copy': '另存先前的版本' };
function opLog(x) {
  const box = h('div', { class: 'stack' }), q = input('q', '', { type: 'search', placeholder: '搜尋檔名、帳號或 IP', 'aria-label': '搜尋操作記錄' });
  const load = async () => { const l = await api('shares/' + encodeURIComponent(x.name) + '/log?' + new URLSearchParams({ q: q.value.trim() }));
    box.replaceChildren(l.length ? table(['時間', '誰', '動作', '檔案'], l.map(e => tr(h('span', { class: 'small num' }, when(e.t)), h('span', {}, e.user, h('div', { class: 'small dim' }, e.via + (e.ip ? '，' + e.ip : ''))), [opName[e.op] || e.op, !e.ok && [' ', tag('被拒絕', 'bad')]], h('span', { class: 'break' }, e.path + (e.to ? ' → ' + e.to : ''))))) : empty('沒有符合的記錄。')); };
  q.addEventListener('change', act(load)); act(load)();
  return dialog('「' + x.name + '」的操作記錄', [h('p', { class: 'small dim' }, '記錄存在同一個儲存空間，只能增加，不能修改。最多顯示最近 1000 筆。'), q, box], { wide: true });
}

// ---- users ----
function blocked(b) {
  live(b, () => api('guard'), (g, again) => { const l = Object.entries(g.blocked || {}); return [
    l.map(([n, t]) => h('div', { class: 'note bad' }, h('p', {}, n[0] === '@' ? '共享資料夾「' + n.slice(1) + '」在 ' + when(t) + ' 疑似被勒索軟體加密。請看事件記錄，處理完再解除。舊快照已停止自動清除。' : n + ' 在 ' + when(t) + ' 因疑似勒索軟體被切斷檔案連線。舊快照已停止自動清除。請先檢查這個人的電腦，再解除。'), g.files?.[n] && h('details', {}, h('summary', {}, '受影響的檔案（' + g.files[n].length + ' 個以上）'), h('div', { class: 'small break' }, g.files[n].slice(0, 200).map(x => h('div', {}, x))), h('p', { class: 'small' }, '請到「共享資料夾」的快照還原這些檔案。')), h('div', { style: 'margin-top:8px' }, btn('解除封鎖', () => confirmBox('解除 ' + n.replace('@', '') + ' 的封鎖？', '請先確認惡意程式已經清除。', '解除', () => api('guard/release/' + encodeURIComponent(n), {})).then(again), 'sm')))),
    h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', {}, '勒索軟體偵測'), tag(g.off ? '已關閉' : '運作中', g.off ? 'warn' : 'ok')), h('p', { class: 'small' }, '符合下面任一種情況時，會切斷這個帳號或暫停容器、建立受保護的快照，並通知你：'), h('ul', { class: 'small' }, h('li', {}, '一分鐘內有 20 個檔案被改成不明的副檔名'), h('li', {}, '十分鐘內有 10 個檔案的內容變成亂碼，檔名沒變也算')), h('p', { class: 'small dim' }, '每個檔案都有 SHA-256 和格式的記錄，寫入後會重新比對，每天和每週日再全部檢查。' + (g.pass ? '上次檢查：' + when(g.pass) : '還沒做過第一次檢查')), h('div', { class: 'row' }, !g.off && btn('立即檢查全部檔案', async () => { await api('guard/check', {}); toast('已開始，在背景慢慢檢查'); }, 'sm'), btn(g.off ? '開啟' : '關閉', async () => { await api('guard', { off: !g.off }); again(); }, 'sm')))]; });
}
function users(body, ctx) {
  const boss = ctx.me.admin, tabs = [['使用者', b => live(b, async () => ({ u: await api('users'), g: await api('groups') }), ({ u, g }, again) => [head('使用者', btn('新增', () => editUser(null, g, boss).then(again), 'main')),
    table(['帳號', '群組', ''], u.map(x => tr([h('b', { class: 'break' }, x.name), ' ', x.admin && tag('管理員'), ' ', x.from && tag(x.gone ? '已不在網域' : '網域', x.gone ? 'warn' : ''), ' ', x.disabled && tag('已停用', 'warn'), ' ', x.totp && tag('兩步驟', 'ok'), x.desc && h('div', { class: 'small dim break' }, x.desc)], x.groups.join('、'),
      { act: (boss || !x.admin) && [btn('編輯', () => editUser(x, g, boss).then(again), 'sm'), ' ', !x.from && btn('改名', () => rename('帳號', x.name, 'users').then(again), 'sm'), ' ', (!x.from || x.gone) && x.name !== ctx.me.name && btn('刪除', () => confirmBox('刪除 ' + x.name + '？', '帳號會被刪除，檔案會保留。', '刪除', () => del('users/' + x.name)).then(again), 'sm bad')] })))])]];
  if (boss) tabs.push(['權限組', b => live(b, async () => ({ g: await api('groups'), u: await api('users'), e: await api('everyone') }), ({ g, u, e }, again) => [head('權限組', btn('新增', () => editGroup(null, u).then(again), 'main')),
    h('p', { class: 'small' }, '把人加進權限組，就會得到這個組的資料夾權限、服務權限和管理權限。資料夾權限在「共享資料夾」的設定裡選。'),
    g.length ? table(['名稱', '成員', ''], g.map(x => { const m = u.filter(k => k.groups.includes(x.name)).map(k => k.name); return tr([h('b', {}, x.name), ' ', x.from && tag('網域'), x.desc && h('div', { class: 'small dim break' }, x.desc), rightsText(x)], h('span', { class: 'small break' }, m.join('、') || '沒有成員'),
      { act: [btn('編輯', () => editGroup(x, u).then(again), 'sm'), ' ', !x.from && btn('改名', () => rename('權限組', x.name, 'groups').then(again), 'sm'), ' ', !x.from && btn('刪除', () => confirmBox('刪除權限組 ' + x.name + '？', '成員的帳號不受影響，但會失去這個組的權限。', '刪除', () => del('groups/' + x.name)).then(again), 'sm bad')] }); })) : empty('還沒有權限組。'),
    h('div', { class: 'card' }, h('h3', {}, '所有人的服務權限'), rightsText({ access: e.access }) || h('p', { class: 'small dim' }, '沒有另外設定的人可以使用所有服務。'), h('div', {}, btn('更改', () => dialog('所有人的服務權限', [h('p', { class: 'small' }, '帳號或權限組有設定時，以那邊的為準。管理員不受限制。'), useBox(e.access, [['', '允許'], ['deny', '拒絕']])], { ok: '儲存', onok: f => api('everyone', { access: uses(f) }) }).then(again), 'sm')))])], ['網域', domain], ['防勒索', blocked]);
  if (tabs.length > 1) menu(body, tabs); else tabs[0][1](body);
}
const useNames = { smb: 'SMB', files: '網頁檔案管理', webdav: 'WebDAV', sftp: 'SFTP', ftp: 'FTP' }, areaNames = { users: '管理一般使用者', shares: '管理共享資料夾', monitor: '查看系統監控與記錄' };
const useBox = (a, opts) => h('div', { class: 'scroll' }, h('table', {}, h('tbody', {}, Object.entries(useNames).map(([k, n]) => tr(n, select('use:' + k, opts, a?.[k] || '', { 'aria-label': n + '的權限' }))))));
const uses = f => Object.fromEntries(Object.keys(useNames).map(k => [k, f['use:' + k].value]).filter(x => x[1]));
const rightsText = x => { const l = v => Object.keys(useNames).filter(k => x.access?.[k] === v).map(k => useNames[k]).join('、'), t = [l('deny') && '拒絕：' + l('deny'), l('allow') && '允許：' + l('allow'), x.manage?.length > 0 && '可以' + x.manage.map(k => areaNames[k]).join('、')].filter(Boolean); return t.length > 0 && h('div', { class: 'small' }, t.join('；')); };
const nameHint = '小寫英文開頭，可用數字、_ 和 -';
const rename = (what, name, path) => dialog('更改' + what + '名稱', [field('新的名稱', input('n', name, { required: true, autocapitalize: 'off' }), nameHint), h('p', { class: 'small' }, what === '帳號' ? '密碼和檔案不變。這個人會被登出，之後要用新的名稱登入。' : '成員和權限不變。')], { ok: '更改', onok: f => api(path + '/' + name + '/rename', { name: f.n.value.trim() }) });
export function editUser(x, groups, boss) {
  const isNew = !x; x ||= { name: '', groups: [], desc: '', email: '' };
  return dialog(isNew ? '新增使用者' : '編輯 ' + x.name, [isNew && field('帳號', input('n', '', { required: true, autocapitalize: 'off' }), nameHint), x.from ? h('p', { class: 'small' }, '這是網域帳號。名稱、密碼和網域群組要在網域更改。') : field(isNew ? '密碼' : '新密碼（不改請留空）', input('p', '', { type: 'password', required: isNew, minlength: 8, autocomplete: 'new-password' }), '至少 8 個字元'), !x.from && h('div', { class: 'grid2' }, field('說明', input('d', x.desc)), field('電子郵件', input('em', x.email, { type: 'email' }))),
    groups.some(g => !g.from) && h('div', {}, h('span', { class: 'lab' }, '權限組'), groups.filter(g => !g.from).map(g => check('g', g.name, x.groups.includes(g.name), { value: g.name, disabled: !boss && g.manage?.length > 0 }))),
    h('div', {}, boss && check('admin', '管理員（可以更改所有設定）', x.admin), !isNew && check('dis', '停用帳號', x.disabled), x.totp && check('rt', '關閉此人的兩步驟驗證', false)),
    h('details', {}, h('summary', {}, '服務權限'), h('p', { class: 'small dim', style: 'margin:10px 0' }, '這裡的設定優先於權限組。'), useBox(x.access, [['', '依權限組'], ['allow', '允許'], ['deny', '拒絕']]))],
  { ok: isNew ? '建立' : '儲存', onok: f => api('users', { create: isNew, name: isNew ? f.n.value.trim() : x.name, password: f.p?.value || '', desc: f.d?.value || '', email: f.em?.value.trim() || '', admin: !!f.admin?.checked, disabled: !!f.dis?.checked, resetTotp: !!f.rt?.checked, access: uses(f), groups: [...f.querySelectorAll('[name=g]:checked')].map(i => i.value) }) });
}
function editGroup(x, us) {
  const isNew = !x; x ||= { name: '', desc: '' };
  return dialog(isNew ? '新增權限組' : '編輯 ' + x.name, [isNew && field('名稱', input('n', '', { required: true, autocapitalize: 'off' }), nameHint), field('說明', input('d', x.desc)),
    x.from ? h('p', { class: 'small' }, '這是網域的群組，成員要在網域更改。') : h('div', {}, h('span', { class: 'lab' }, '成員'), us.filter(u => !u.from || !u.gone).map(u => check('m', u.name, u.groups.includes(x.name), { value: u.name }))),
    h('span', { class: 'lab' }, '服務權限'), h('p', { class: 'small dim' }, '一個人在多個組時，只要有一個組拒絕就不能用。'), useBox(x.access, [['', '不設定'], ['allow', '允許'], ['deny', '拒絕']]),
    h('div', {}, h('span', { class: 'lab' }, '管理權限'), h('p', { class: 'small dim' }, '讓成員不是管理員也能做這些事。'), Object.entries(areaNames).map(([k, n]) => check('mg', n, x.manage?.includes(k), { value: k })))],
  { wide: true, ok: isNew ? '建立' : '儲存', onok: f => { const on = k => [...f.querySelectorAll('[name=' + k + ']:checked')].map(i => i.value); return api('groups', { create: isNew, name: isNew ? f.n.value.trim() : x.name, desc: f.d.value, members: on('m'), access: uses(f), manage: on('mg') }); } });
}

// ---- file services ----
function services(body) {
  const host = location.hostname;
  live(body, () => api('services'), (s, again) => { const f = h('form', { class: 'stack', onsubmit: e => { e.preventDefault(); act(async () => { await api('services', { smb: f.smb.checked, nfs: f.nfs.checked, ftp: f.ftp.checked, sftp: f.sftp.checked, webdav: f.webdav.checked, workgroup: f.wg.value.trim(), smbEncrypt: f.enc.checked }); again(); }, '已套用')({ currentTarget: f.go }); } },
    svc('smb', 'SMB', 'Windows、Mac、手機都能用的網路資料夾', '\\\\' + host, s.smb), h('div', { class: 'grid2' }, field('工作群組', input('wg', s.workgroup)), check('enc', '只接受加密連線（較舊的裝置會連不上）', s.smbEncrypt)),
    svc('nfs', 'NFS', '給 Linux 和虛擬機主機。來源要在每個共享資料夾裡設定', host + ':/volume1/…', s.nfs), svc('webdav', 'WebDAV', '可從瀏覽器以外的程式經 HTTPS 存取', 'https://' + host + ':5001/dav/', s.webdav),
    svc('sftp', 'SFTP', '經 SSH 加密傳檔', 'sftp://' + host, s.sftp), svc('ftp', 'FTP（必須加密）', '給舊設備。需要支援 FTPS 的程式', 'ftpes://' + host, s.ftp), h('div', {}, h('button', { class: 'btn main', name: 'go' }, '套用'))); return f; });
  const svc = (n, t, d, a, on) => h('div', { class: 'card' }, check(n, [h('b', {}, t), h('div', { class: 'small dim' }, d)], on), on && h('code', { style: 'justify-self:start' }, a));
}

// ---- S3 ----
function s3(body, ctx) { menu(body, [['外部儲存', b => clouds(b, ctx)], ['S3 伺服器', b => s3Server(b, ctx)]]); }
// Folders whose files are at another S3 service.
function clouds(body, ctx) {
  ctx.every(10000, live(body, async () => { const [c, r, s] = await Promise.all([api('clouds'), api('remotes'), api('shares')]); return { c, r, s }; }, ({ c, r, s }, again) => {
    const link = async () => { await editRemote({ type: 's3', name: '', params: {} }, r); again(); };
    const edit = x => {
      const isNew = !x; x ||= { cache: 10 };
      const from = select('from', r.remotes.map(y => [y.id, y.name]), x.remote), path = input('path', '', { list: 'cloud-buckets', placeholder: '儲存桶或儲存桶/資料夾', autocapitalize: 'off' }), list = h('datalist', { id: 'cloud-buckets' });
      const load = async () => { list.replaceChildren(); const id = from.value; try { const l = await api('remotes/' + id + '/ls?path='); if (id === from.value) list.replaceChildren(...l.map(b => h('option', { value: b.Name }))); } catch { /* a key may not be allowed to list them */ } };
      from.onchange = load; if (isNew) load();
      return dialog(isNew ? '連接外部儲存' : '編輯「' + x.name + '」', [isNew && field('連線', from), isNew && field('儲存桶', path, 'S3 一定要選儲存桶，其他類型可以留空'), list, isNew && field('放在哪個共享資料夾', select('share', s.filter(y => !y.locked).map(y => [y.name, y.name])), '能用這個共享資料夾的人，就能用裡面的外部檔案'), isNew && field('顯示的資料夾名稱', input('nm', '', { required: true }), '請用新的名稱，或一個空的資料夾'),
        field('本機快取上限（GB）', input('cache', x.cache, { type: 'number', min: 1, max: 10000, required: true }), '用過的檔案先留在 NAS，再次開啟比較快'), check('ro', '唯讀，不能從 NAS 修改或刪除', x.ro)],
      { ok: isNew ? '連接' : '儲存', onok: f => api('clouds', isNew ? { remote: from.value, path: path.value, share: f.share.value, name: f.nm.value, cache: +f.cache.value, ro: f.ro.checked } : { id: x.id, cache: +f.cache.value, ro: f.ro.checked }) }).then(again);
    };
    return [head('外部儲存', r.remotes.length > 0 && s.length > 0 && btn('連接成資料夾', () => edit(), 'main'), btn('新增 S3 連線', link, r.remotes.length ? '' : 'main')),
      !r.remotes.length ? empty('連到 Amazon S3、Cloudflare R2、MinIO 等服務後，儲存桶會變成 NAS 上的一個資料夾，也可以用來存放備份。')
        : !s.length ? empty('請先新增一個共享資料夾，外部的檔案會顯示在裡面。')
        : c.length ? h('div', { class: 'cards' }, c.map(x => h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', { class: 'break' }, x.name), tag(x.up ? '已連線' : '沒有連上', x.up ? 'ok' : 'bad')), h('div', { class: 'small break' }, (r.remotes.find(y => y.id === x.remote)?.name || '') + ' ' + x.path), h('div', { class: 'small dim break' }, '在「' + x.share + '」裡' + (x.ro ? '，唯讀' : '')), x.waiting > 0 && h('div', { class: 'small' }, x.waiting + ' 個檔案等待上傳'), !x.up && x.error && h('div', { class: 'small break' }, x.error.slice(-300)),
          h('div', { class: 'row' }, btn('編輯', () => edit(x), 'sm'), btn('移除', () => confirmBox('移除「' + x.name + '」？', '只會移除 NAS 上的資料夾，外部的檔案不受影響。', '移除', () => del('clouds/' + x.id)).then(again), 'sm bad'))))) : empty('還沒有連接成資料夾的儲存桶。'),
      r.remotes.length > 0 && h('p', { class: 'small dim' }, '要把 NAS 的快照備份到外部 S3，請到「備份與排程」新增「版本備份」，並選這裡的連線。')];
  }));
}
function s3Server(body, ctx) {
  const again = live(body, async () => { const [s, sh, u] = await Promise.all([api('s3'), api('shares'), api('users')]); return { s, sh, u }; }, ({ s, sh, u }, again) => {
    const c = s.conf, url = (c.tls ? 'https' : 'http') + '://' + location.hostname + ':' + c.port;
    const set = () => { const pickShare = select('share', [['', '請選擇'], ...sh.filter(x => !x.locked).map(x => [x.name, x.name + (s.used.includes(x.name) ? '（裡面已有檔案，不能選）' : '')])], sh.some(x => x.name === c.share) ? c.share : '', { required: true });
      for (const o of pickShare.options) if (s.used.includes(o.value)) o.disabled = true;
      return dialog('S3 伺服器設定', [check('en', '啟用 S3 伺服器', c.enabled || !c.share), field('存放在', pickShare, '只能選空的共享資料夾。每個儲存桶是裡面的一個資料夾，可同時用 SMB 開啟'), h('div', { class: 'grid2' }, field('連接埠', input('port', c.port, { type: 'number' })), field('區域', input('region', c.region))), field('虛擬主機網域（可不填）', input('domain', c.domain, { placeholder: 's3.example.com' }), '讓程式用「儲存桶.網域」的方式連線'), check('tls', '使用 HTTPS（自簽憑證需在用戶端設為信任）', c.tls)],
      { ok: '套用', onok: f => api('s3', { enabled: f.en.checked, share: f.share.value, port: +f.port.value, region: f.region.value.trim(), domain: f.domain.value.trim(), tls: f.tls.checked }) }).then(again); };
    if (!sh.length) return empty('S3 需要一個共享資料夾來存放資料。請先新增共享資料夾。');
    return [head('S3 伺服器', tag(!c.enabled ? '未啟用' : s.running ? '執行中' : '沒有回應', !c.enabled ? '' : s.running ? 'ok' : 'bad'), btn('設定', set, c.enabled ? '' : 'main')), s.error && h('p', { class: 'note bad' }, s.error),
      !c.enabled ? empty('啟用後，支援 Amazon S3 的程式和備份軟體就能把資料存到這台 NAS。') : [h('div', { class: 'card' }, secretRow('端點網址', url), h('div', { class: 'small dim' }, '區域 ' + c.region + '。大多數程式要選「路徑樣式」（path-style）。')),
        head('存取金鑰', btn('新增金鑰', () => dialog('新增金鑰', [field('使用者', select('u', u.map(x => [x.name, x.name])), '上傳的檔案會屬於這個人'), field('角色', select('r', [['userplus', '一般，可建立儲存桶'], ['user', '一般，不可建立儲存桶'], ['admin', '管理員']], 'userplus'))], { ok: '建立', onok: async f => { const k = await api('s3/keys', { user: f.u.value, role: f.r.value }); setTimeout(() => dialog('金鑰已建立', [h('p', { class: 'note warn' }, 'Secret Key 只顯示這一次，請先存好。'), secretRow('Access Key', k.access), secretRow('Secret Key', k.secret), secretRow('端點網址', url)])); } }).then(again))),
        c.keys.length ? table(['Access Key', '使用者', '權限', ''], c.keys.map(k => tr([h('code', {}, k.access), k.note && h('div', { class: 'small dim break' }, k.note)], k.user, [k.off ? tag('已停用', 'bad') : null, h('div', { class: 'small' }, k.role === 'admin' ? '全部儲存桶' : [s.buckets.filter(b => b.owner === k.access).map(b => b.name + '（擁有者）'), Object.entries(k.buckets || {}).map(([b, r]) => b + (r === 'rw' ? '（可寫）' : '（唯讀）'))].flat().join('、') || '沒有'), k.until > 0 && h('div', { class: 'small dim' }, '到期 ' + when(k.until))], { act: [btn('權限', () => s3Key(k, s.buckets).then(again), 'sm'), ' ', btn('刪除', () => confirmBox('刪除金鑰？', '使用這組金鑰的程式會立刻無法連線。', '刪除', () => del('s3/keys/' + k.access)).then(again), 'sm bad')] }))) : empty('還沒有金鑰。'),
        head('儲存桶', c.keys.length > 0 && btn('新增儲存桶', () => dialog('新增儲存桶', [field('名稱', input('n', '', { required: true, autocapitalize: 'off' }), '小寫英文、數字、- 和 .'), field('擁有者', select('o', c.keys.map(k => [k.access, k.user + '（' + k.access + '）'])))], { ok: '建立', onok: f => api('s3/buckets', { name: f.n.value.trim(), owner: f.o.value }) }).then(again))),
        s.buckets.length ? table(['名稱', '擁有者', ''], s.buckets.map(b => tr(b.name, c.keys.find(k => k.access === b.owner)?.user ? c.keys.find(k => k.access === b.owner).user + '（' + b.owner + '）' : b.owner, { act: btn('換擁有者', () => dialog('「' + b.name + '」的擁有者', field('金鑰', select('o', c.keys.filter(k => !k.off).map(k => [k.access, k.user + '（' + k.access + '）']), b.owner)), { ok: '儲存', onok: f => api('s3/buckets/' + b.name + '/owner', { owner: f.o.value }) }).then(again), 'sm') }))) : empty('還沒有儲存桶。')]];
  });
}

const s3Key = (k, buckets) => {
  const day = k.until ? new Date(k.until * 1000 - new Date().getTimezoneOffset() * 60000).toISOString().slice(0, 10) : '', other = buckets.filter(b => b.owner !== k.access);
  return dialog('「' + k.access + '」的權限', [k.role === 'admin' && h('p', { class: 'note' }, '這是管理員金鑰，一定能使用全部儲存桶。'), field('說明', input('note', k.note || '', { placeholder: '例如：辦公室備份' })),
    k.role !== 'admin' && h('div', { class: 'stack' }, h('span', { class: 'lab' }, '可以使用的儲存桶'), other.length ? other.map(b => field(b.name, select('b:' + b.name, [['', '不能使用'], ['ro', '唯讀'], ['rw', '可讀寫']], k.buckets?.[b.name] || ''))) : h('p', { class: 'small dim' }, '沒有其他金鑰的儲存桶。自己建立的儲存桶一定能使用。')),
    field('到期日（可不填）', input('until', day, { type: 'date' }), '這一天結束後自動停用'), check('off', '停用這組金鑰', k.off)],
  { ok: '儲存', onok: f => api('s3/keys/' + k.access, { note: f.note.value, off: f.off.checked, until: f.until.value ? Math.floor(new Date(f.until.value + 'T23:59:59').getTime() / 1000) : 0, buckets: Object.fromEntries(other.map(b => [b.name, f.elements.namedItem('b:' + b.name)?.value]).filter(x => x[1])) }) });
};

// ---- block storage ----
function san(body) {
  live(body, async () => { const [s, v] = await Promise.all([api('san'), api('volumes')]); return { s, v }; }, ({ s, v }, again) => {
    const c = s.conf, ips = s.net.flatMap(n => n.ips.filter(i => !i.includes(':')).map(i => [i.split('/')[0], n.name])), L = c.luns || [], H = c.hosts || [], paths = (c.portals || []).length + (c.fcPorts || []).length;
    const set = () => dialog('連線路徑', [check('en', '啟用區塊儲存（iSCSI／光纖通道）', c.enabled || !c.iqn), h('span', { class: 'lab' }, 'iSCSI：從哪些 IP 提供'), h('p', { class: 'small dim' }, '多路徑至少選兩個，並接在不同的網路卡、交換器和網段。這些 IP 要設為固定。'), h('div', {}, ips.map(([ip, n]) => check('ip', ip + '（' + n + '）', c.portals?.includes(ip), { value: ip }))),
      h('span', { class: 'lab' }, '光纖通道埠'), s.fc.length ? h('div', {}, s.fc.map(f => check('fc', f.wwpn.match(/../g).join(':') + '（' + f.state + '）', c.fcPorts?.includes(f.wwpn), { value: f.wwpn }))) : h('p', { class: 'small dim' }, '沒有偵測到光纖通道卡。支援 QLogic 2500 系列以後的 HBA。'), s.fc.length > 0 && h('p', { class: 'note warn' }, '光纖通道功能還沒有在實體硬體上測試過。第一次啟用後要重新開機。')],
      { ok: '套用', onok: f => api('san', { enabled: f.en.checked, portals: [...f.querySelectorAll('[name=ip]:checked')].map(i => i.value), fcPorts: [...f.querySelectorAll('[name=fc]:checked')].map(i => i.value) }) }).then(again);
    const show = x => dialog('「' + x.name + '」的連線資料', [h('p', {}, '在伺服器上啟用多路徑（Windows 的 MPIO、Linux 的 multipath-tools、VMware 的 Round Robin），再連到下面每一個位址。'), secretRow('目標 IQN', c.iqn), (c.portals || []).map((p, i) => secretRow('路徑 ' + (i + 1), p + ':3260')), secretRow('CHAP 帳號', x.user), secretRow('CHAP 密碼', x.pass)]);
    const host = x => { const isNew = !x; x ||= { name: '', type: 'iscsi', id: '', luns: [] }; return dialog(isNew ? '登記主機' : '編輯「' + x.name + '」', [field('名稱', input('nm', x.name, { required: true })), isNew && field('連線方式', select('ty', [['iscsi', 'iSCSI'], ['fc', '光纖通道']], 'iscsi')), isNew && field('主機的 IQN 或 WWPN', input('hid', '', { required: true, autocapitalize: 'off', placeholder: 'iqn.1991-05.com.microsoft:server1' }), '在伺服器的 iSCSI 啟動器或 HBA 工具裡可以看到'), h('div', {}, h('span', { class: 'lab' }, '可以使用的 LUN'), L.map(l => check('l', l.name + '（' + l.sizeGB + ' GB）', x.luns.includes(l.name), { value: l.name })), !L.length && h('p', { class: 'small dim' }, '還沒有 LUN，可以之後再回來勾選。')), h('p', { class: 'note warn' }, '同一個 LUN 給兩台以上的主機時，主機要用叢集檔案系統（例如 VMFS），否則資料會毀損。')],
      { ok: isNew ? '登記' : '儲存', onok: async f => { const r = await api('san/hosts', { create: isNew, name: f.nm.value.trim(), type: isNew ? f.ty.value : x.type, id: isNew ? f.hid.value : x.id, luns: [...f.querySelectorAll('[name=l]:checked')].map(i => i.value) }); if (isNew && r.type === 'iscsi') setTimeout(() => show(r)); } }).then(again); };
    return [head('區塊儲存', tag(!c.enabled ? '未啟用' : s.problem ? '異常' : paths > 1 ? '多路徑，' + paths + ' 條' : '單一路徑', !c.enabled ? '' : s.problem ? 'bad' : paths > 1 ? 'ok' : 'warn'), btn('連線路徑', set, c.enabled ? '' : 'main')), s.problem && h('p', { class: 'note bad' }, s.problem),
      !c.enabled && empty('把一塊空間當成硬碟，經 iSCSI 或光纖通道給伺服器、虛擬化主機使用。設定兩條以上的路徑後，斷一條線也不會中斷。'),
      head('LUN', btn('新增 LUN', () => v.length ? dialog('新增 LUN', [field('名稱', input('nm', '', { required: true, autocapitalize: 'off' }), '小寫英文、數字和 -'), field('儲存空間', select('v', v.map(x => [x.name, x.name + '（剩 ' + bytes(x.avail) + '）']))), field('容量（GB）', input('gb', '', { type: 'number', min: 1, required: true })), check('thin', '用多少占多少（可以設得比剩餘空間大，但用滿時主機會寫入失敗）', false)], { ok: '建立', onok: f => api('san/luns', { name: f.nm.value.trim(), volume: f.v.value, sizeGB: +f.gb.value, thin: f.thin.checked }) }).then(again) : toast('請先建立儲存空間', true))),
      L.length ? table(['名稱', '容量', '使用的主機', ''], L.map(l => tr([h('b', {}, l.name), h('div', { class: 'small dim' }, l.volume + (l.thin ? '，用多少占多少' : ''))], l.sizeGB + ' GB', H.filter(x => x.luns?.includes(l.name)).map(x => x.name).join('、') || '沒有', { act: [btn('放大', () => dialog('放大 ' + l.name, field('新容量（GB）', input('gb', l.sizeGB, { type: 'number', min: l.sizeGB + 1, required: true }), '放大後，還要在伺服器上重新掃描磁碟並延伸分割區'), { ok: '放大', onok: f => api('san/luns/' + l.name + '/grow', { sizeGB: +f.gb.value }) }).then(again), 'sm'), ' ', btn('刪除', () => typeToConfirm('刪除 ' + l.name + '？', '上面的資料會全部消失，無法復原。', l.name, '刪除', () => del('san/luns/' + l.name + '?confirm=' + l.name)).then(again), 'sm bad')] }))) : empty('還沒有 LUN。'),
      head('主機', btn('登記主機', () => host())), H.length ? table(['名稱', '連線', ''], H.map(x => tr([h('b', {}, x.name), h('div', { class: 'small dim break' }, x.id)], x.type === 'fc' ? '光纖通道' : tag((s.sessions[x.id] || 0) + ' 條路徑', s.sessions[x.id] > 1 ? 'ok' : s.sessions[x.id] ? 'warn' : ''), { act: [x.type === 'iscsi' && btn('連線資料', async () => show(await api('san/hosts/' + encodeURIComponent(x.id) + '/secret')), 'sm'), ' ', btn('編輯', () => host(x), 'sm'), ' ', btn('移除', () => confirmBox('移除「' + x.name + '」？', '這台主機會立刻失去它的磁碟。請先在主機上卸載。', '移除', () => del('san/hosts/' + encodeURIComponent(x.id))).then(again), 'sm bad')] }))) : empty('還沒有登記主機。只有登記過的主機才能連線。')];
  });
}

// ---- UPS ----
function ups(b, ctx) {
  const st = { online: ['市電正常', 'ok'], battery: ['使用電池中', 'warn'], low: ['電池快用完', 'bad'], unknown: ['讀不到狀態', 'bad'] };
  ctx.every(10000, live(b, () => api('ups'), ({ conf: c, state: s, drivers }, again) => [c.mode !== 'off' && h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', {}, s.model || 'UPS'), tag(...(st[s.status] || st.unknown))), s.charge >= 0 && meter2(s.charge), h('div', { class: 'small num' }, [s.charge >= 0 && '電量 ' + Math.round(s.charge) + '%', s.runtime >= 0 && '可撐 ' + Math.round(s.runtime / 60) + ' 分鐘', s.load >= 0 && '負載 ' + Math.round(s.load) + '%'].filter(Boolean).join('，'))),
    c.mode === 'off' && empty('接上 UPS 後，停電時 NAS 會通知你，並在電池用完前安全關機。'),
    h('div', {}, btn('設定 UPS', async () => { const drv = select('drv', drivers.map(d => [d, d]), c.driver || 'usbhid-ups'), usb = h('div', { class: 'stack' }, field('驅動程式', drv, '大多數 APC、CyberPower、Eaton 用 usbhid-ups'), h('div', {}, btn('自動偵測', async () => { const r = await api('ups/scan', {}); if (r.driver) { drv.value = r.driver; toast('找到 UPS'); } else toast('沒有找到 USB 接的 UPS', true); }))), n3 = c.snmp || {}, ver = select('sv', [['v1', 'v1'], ['v2c', 'v2c'], ['v3', 'v3（可加密）']], n3.version || 'v2c', { onchange: () => upd() }), keep = c.mode === 'snmp' ? '不改請留空' : '',
        comm = field('社群名稱', input('sc', '', { autocapitalize: 'off', autocomplete: 'off' }), keep || '很多機種預設是 public'), v3 = h('div', { class: 'grid2' }, field('SNMP 帳號', input('su', n3.user, { autocapitalize: 'off' })), field('驗證方式', select('sa', ['SHA', 'SHA256', 'SHA384', 'SHA512', 'MD5'].map(x => [x, x]), n3.authProto || 'SHA')), field('驗證密碼', input('sp', '', { type: 'password', autocomplete: 'new-password' }), keep), field('加密方式', select('se', [['AES', 'AES'], ['AES192', 'AES192'], ['AES256', 'AES256'], ['DES', 'DES'], ['', '不加密']], n3.privProto ?? 'AES')), field('加密密碼', input('sq', '', { type: 'password', autocomplete: 'new-password' }), keep)),
        snmp = h('div', { class: 'stack' }, h('div', { class: 'grid2' }, field('UPS 的 IP', input('sh', n3.host)), field('SNMP 版本', ver)), comm, v3), share = h('div', {}, check('share', '讓其他 NAS 也跟著這台 UPS（相容群暉）', c.share)), net = h('div', { class: 'grid2' }, field('對方 IP', input('ho', c.host)), field('UPS 名稱', input('un', c.name || 'ups')), field('帳號', input('us', c.user || 'monuser')), field('密碼', input('pw', '', { type: 'password', autocomplete: 'new-password' }), '群暉預設是 secret；不改請留空')), min = field('停電幾分鐘後關機', input('mi', c.minutes || 0, { type: 'number', min: 0, max: 600 }), '0 表示撐到電池快用完才關機');
      const mode = select('mode', [['off', '不使用'], ['usb', 'UPS 用 USB 接在這台 NAS'], ['snmp', 'UPS 有網路卡（SNMP）'], ['net', '跟著另一台 NAS 的 UPS（群暉或 NUT）']], c.mode, { onchange: () => upd() }), upd = () => { usb.hidden = mode.value !== 'usb'; snmp.hidden = mode.value !== 'snmp'; share.hidden = usb.hidden && snmp.hidden; comm.hidden = ver.value === 'v3'; v3.hidden = !comm.hidden; net.hidden = mode.value !== 'net'; min.hidden = mode.value === 'off'; }; upd();
      await dialog('UPS 設定', [field('連接方式', mode), usb, snmp, share, net, min], { ok: '套用', onok: f => api('ups', { mode: mode.value, driver: drv.value, share: f.share.checked, host: f.ho.value.trim(), name: f.un.value.trim(), user: f.us.value.trim(), pass: f.pw.value, snmp: { host: f.sh.value.trim(), version: ver.value, community: f.sc.value, user: f.su.value.trim(), authProto: f.sa.value, authPass: f.sp.value, privProto: f.se.value, privPass: f.sq.value }, minutes: +f.mi.value || 0 }) }); again(); }, 'main'))]));
}
const meter2 = p => h('div', { class: 'meter' + (p < 20 ? ' bad' : p < 50 ? ' warn' : ''), role: 'meter', 'aria-valuenow': p, 'aria-valuemin': 0, 'aria-valuemax': 100, 'aria-label': '電池電量' }, h('i', { style: 'width:' + p + '%' }));

// ---- backup ----
const taskTypes = { snapshot: '資料夾快照', backup: '版本備份', sync: '雲端同步', scrub: '檢查儲存空間', smart: '硬碟自我檢測', script: '執行指令' };
const dows = ['日', '一', '二', '三', '四', '五', '六'];
// Every messenger has its own card: what is on, how to get the key, and a test.
function notifyPage(b) {
  return live(b, () => api('notify'), (n, again) => {
    const has = n.has || {}, keep = ok => ok ? '已儲存，不改請留空' : '';
    const f = h('form', { class: 'stack', onsubmit: e => e.preventDefault() }), v = k => f[k].value.trim();
    const send = test => api('notify', { tgToken: v('tt'), tgChat: v('tc'), lineToken: v('lt'), lineTo: v('ll'), discord: v('dc'), slack: v('sl'), webhook: v('wh'), smtpHost: v('sh'), smtpPort: +f.sp.value || 587, smtpUser: v('su'), smtpPass: f.pw.value, from: v('fr'), to: v('to'), test });
    const save = (test, need) => act(async () => { if (test && need && !need()) throw new Error('請先把這一項填好'); await send(test); toast(test ? '已送出測試通知，請看有沒有收到' : '已儲存'); again(); });
    const card = (id, name, on, need, steps, ...rest) => h('details', { class: 'card', open: on }, h('summary', {}, h('strong', {}, name), ' ', on ? tag('使用中', 'ok') : tag('未設定')),
      h('div', { class: 'stack', style: 'margin-top:12px' }, steps && h('ol', { class: 'small', style: 'margin:0;padding-left:1.4em' }, steps.map(x => h('li', {}, x))), ...rest, h('div', { class: 'row' }, h('button', { class: 'btn', type: 'button', onclick: save(id, need) }, '儲存並測試'))));
    const secret = (k, on, max) => input(k, '', { type: 'password', autocomplete: 'off', maxlength: max, placeholder: on ? '••••••••' : '' });
    const find = h('div', { class: 'row' });
    f.append(h('p', {}, '硬碟異常、RAID 降級、空間不足或備份失敗時通知你。可以同時使用好幾種。'),
      card('tg', 'Telegram', has.tg, () => v('tc') && (v('tt') || has.tg), ['在 Telegram 搜尋 @BotFather，傳送 /newbot，照指示取名，會拿到一串權杖。', '打開你的新機器人，按「開始」。要發到群組的話，把機器人加進群組。', '把權杖貼在下面，再按「找出聊天室」。'],
        field('機器人權杖', secret('tt', has.tg, 100), keep(has.tg)), field('聊天室 ID', input('tc', n.tgChat || '', { maxlength: 40 }), has.tg ? '清空後儲存，就會停用' : ''),
        h('div', {}, btn('找出聊天室', async () => { const l = await api('notify/chats', { token: v('tt') }); f.tc.value = l[0].id; find.replaceChildren(...l.map(c => h('button', { class: 'btn' + (c.id === f.tc.value ? ' main' : ''), type: 'button', onclick: e => { f.tc.value = c.id; [...find.children].forEach(x => x.classList.toggle('main', x === e.currentTarget)); } }, c.name))); })), find),
      card('line', 'LINE', has.line, () => v('ll') && (v('lt') || has.line), ['LINE Notify 已經停止服務，所以要用你自己的 LINE 官方帳號，免費申請。', '到 LINE Official Account Manager 建立帳號，在「設定」的「Messaging API」啟用。', '到 LINE Developers 開啟這個 channel：在「Messaging API」頁最下面發行 Channel access token，在「Basic settings」頁最下面找到 Your user ID。', '用你的 LINE 掃描「Messaging API」頁的 QR code，把官方帳號加為好友。'],
        field('Channel access token', secret('lt', has.line, 400), keep(has.line)), field('使用者 ID', input('ll', n.lineTo || '', { maxlength: 40, placeholder: 'U…' }), 'U 開頭加 32 個字，不是平常的 LINE ID。' + (has.line ? '清空後儲存，就會停用。' : '') + '免費帳號每月能發的則數有限')),
      card('discord', 'Discord', !!n.discord, () => v('dc'), ['在頻道的「編輯頻道」開啟「整合」，建立 Webhook，複製網址。'], field('Webhook 網址', input('dc', n.discord || '', { type: 'url', placeholder: 'https://discord.com/api/webhooks/…' }))),
      card('slack', 'Slack', !!n.slack, () => v('sl'), ['在 Slack 建立應用程式並啟用 Incoming Webhooks，選好頻道，複製網址。'], field('Webhook 網址', input('sl', n.slack || '', { type: 'url', placeholder: 'https://hooks.slack.com/services/…' }))),
      card('mail', '電子郵件', !!(n.smtpHost && n.to), () => v('sh') && v('to'), null, h('div', { class: 'grid2' }, field('SMTP 主機', input('sh', n.smtpHost)), field('連接埠', input('sp', n.smtpPort || 587, { type: 'number' })), field('帳號', input('su', n.smtpUser)), field('密碼', input('pw', '', { type: 'password', autocomplete: 'new-password' }), keep(has.smtp)), field('寄件人', input('fr', n.from)), field('收件人', input('to', n.to)))),
      card('webhook', '其他 Webhook', !!n.webhook, () => v('wh'), null, field('Webhook 網址', input('wh', n.webhook, { type: 'url', placeholder: 'https://…' }), '會收到 JSON，適合 Mattermost 或自己的服務')),
      h('div', { class: 'row' }, h('button', { class: 'btn main', type: 'button', onclick: save('') }, '儲存')));
    return f;
  });
}

export const plan = s => { const t = String(s.hour).padStart(2, '0') + ':' + String(s.min).padStart(2, '0'); return { manual: '手動', hourly: '每小時 ' + s.min + ' 分', daily: '每天 ' + t, weekly: '每週' + dows[s.dow] + ' ' + t, monthly: '每月 ' + s.dom + ' 日 ' + t }[s.every]; };
function backup(body) {
  menu(body, [['其他電腦', computers], ['工作', b => live(b, async () => { const [t, r, s, v] = await Promise.all(['tasks', 'remotes', 'shares', 'volumes'].map(p => api(p))); return { t, r, s, v }; }, (d, again) => [
    head('備份與排程', btn('新增', () => dialog('要新增哪一種工作？', h('div', { class: 'stack' }, [['snapshot', '同一台 NAS 上保留舊版本，誤刪時幾秒就能還原'], ['backup', '先做快照，再加密並去除重複後存到外部 S3、雲端或另一台機器，保留多個版本'], ['sync', '資料夾和雲端保持一致，在雲端看到的就是原檔'], ['scrub', '讀過所有資料，找出並修復損壞'], ['smart', '讓每顆硬碟做一次短檢測'], ['script', '執行自訂指令。鎖定 root 後，會用建立者的身分執行']].map(([k, t]) => h('button', { class: 'btn', type: 'button', style: 'text-align:left', onclick: e => { e.target.closest('dialog').close(); editTask({ type: k, name: taskTypes[k], enabled: true, schedule: { every: 'daily', hour: 3, min: 0, dow: 0, dom: 1 }, shares: [], keep: 14, dir: 'up', mode: 'copy' }, d).then(again); } }, h('b', {}, taskTypes[k]), h('div', { class: 'small dim' }, t))))), 'main')),
    d.t.length ? h('div', { class: 'cards' }, d.t.map(t => h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', { class: 'break' }, t.name), !t.enabled && tag('已停用')), h('div', { class: 'small' }, taskTypes[t.type] + '，' + plan(t.schedule)), h('div', { class: 'small dim break' }, [t.shares?.join('、'), t.remote && (d.r.remotes.find(r => r.id === t.remote)?.name + ' ' + t.path), t.volume].filter(Boolean).join('；')),
      when(t.lastRun) ? h('div', { class: 'small break' }, tag(t.lastOK ? '成功' : '失敗', t.lastOK ? 'ok' : 'bad'), ' ' + when(t.lastRun), !t.lastOK && h('div', {}, t.lastMsg.slice(0, 300))) : h('div', { class: 'small dim' }, '還沒執行過'),
      h('div', { class: 'row' }, btn('立即執行', () => job(api('tasks/' + t.id + '/run', {})), 'sm'), btn('編輯', () => editTask(t, d).then(again), 'sm'), t.type === 'backup' && btn('還原', () => restore(t, d.s), 'sm'), btn('刪除', () => confirmBox('刪除「' + t.name + '」？', '已備份的資料不會刪除。' + (t.type === 'backup' ? '請先記下備份密碼，沒有密碼就無法打開那些備份。' : ''), '刪除', () => del('tasks/' + t.id)).then(again), 'sm bad'))))) : empty('還沒有工作。建議先為重要的資料夾新增每天的快照，再加一份雲端備份。')])],
  ['遠端連線', b => live(b, () => api('remotes'), (d, again) => [head('遠端連線', btn('新增', () => dialog('選擇類型', h('div', { class: 'stack' }, d.types.map(t => h('button', { class: 'btn', type: 'button', style: 'text-align:left', onclick: e => { e.target.closest('dialog').close(); editRemote({ type: t.id, name: '', params: {} }, d).then(again); } }, t.name)))), 'main')),
    d.remotes.length ? table(['名稱', '類型', ''], d.remotes.map(r => tr(r.name, d.types.find(t => t.id === r.type).name + (r.params.provider ? '：' + r.params.provider : ''), { act: [btn('測試', async () => { await api('remotes/' + r.id + '/ls?path='); toast('連線正常'); }, 'sm'), ' ', btn('編輯', () => editRemote(r, d).then(again), 'sm'), ' ', btn('刪除', () => confirmBox('刪除「' + r.name + '」？', '遠端的資料不受影響。', '刪除', () => del('remotes/' + r.id)).then(again), 'sm bad')] }))) : empty('還沒有連線。支援 ' + d.providers.length + ' 種 S3 服務，以及 WebDAV、SFTP、SMB、Google 雲端硬碟等。')])]]);
}
const editRemote = (r, d) => { const t = d.types.find(x => x.id === r.type); return dialog(t.name, [field('名稱', input('name_', r.name, { required: true })), t.fields.map(f => field(f.label, f.key === 'provider' ? select('provider', d.providers.map(p => [p.id, p.name]), r.params.provider || 'AWS') : input('k_' + f.key, r.params[f.key] || '', { type: f.secret ? 'password' : 'text', autocomplete: f.secret ? 'new-password' : 'off', required: f.need && !(f.secret && r.id), autocapitalize: 'off' }), f.secret && r.id ? '不改請留空' : f.hint))], { ok: '儲存', onok: f => api('remotes', { id: r.id || '', type: r.type, name: f.name_.value, params: Object.fromEntries(t.fields.map(x => [x.key, x.key === 'provider' ? f.provider.value : f['k_' + x.key].value])) }) }); };
// The fields for how often something runs, and how to read them.
export function scheduleFields(s) {
  const time = h('div', { class: 'grid2' });
  const every = select('every', [['daily', '每天'], ['weekly', '每週'], ['monthly', '每月'], ['hourly', '每小時'], ['manual', '只手動執行']], s.every, { onchange: () => upd() });
  const dow = field('星期', select('dow', dows.map((x, i) => [String(i), '星期' + x]), String(s.dow))), dom = field('日期', input('dom', s.dom || 1, { type: 'number', min: 1, max: 28 })), at = field('時間', input('at', String(s.hour).padStart(2, '0') + ':' + String(s.min).padStart(2, '0'), { type: 'time', required: true }));
  const upd = () => { dow.hidden = every.value !== 'weekly'; dom.hidden = every.value !== 'monthly'; at.hidden = every.value === 'manual'; at.firstChild.textContent = every.value === 'hourly' ? '時間（只看分鐘）' : '時間'; };
  time.append(field('多久一次', every), dow, dom, at); upd();
  return { el: time, get: f => { const [H, M] = f.at.value.split(':'); return { every: f.every.value, hour: +H, min: +M, dow: +f.dow.value, dom: +f.dom.value }; } };
}
function editTask(t, d) {
  const isShare = ['snapshot', 'backup', 'sync'].includes(t.type), rem = ['backup', 'sync'].includes(t.type);
  if (rem && !d.r.remotes.length) return dialog('還沒有遠端連線', h('p', {}, '請先到「遠端連線」分頁新增要備份到哪裡。'));
  const list = d.s.filter(x => t.type !== 'snapshot' || x.snapshot);
  const when_ = scheduleFields(t.schedule);
  return dialog(taskTypes[t.type], [field('名稱', input('name_', t.name, { required: true })),
    isShare && h('div', {}, h('span', { class: 'lab' }, '共享資料夾'), list.length ? list.map(x => h('label', { class: 'c' }, h('input', { type: t.type === 'sync' ? 'radio' : 'checkbox', name: 'share', value: x.name, checked: t.shares?.includes(x.name) }), x.name)) : empty('沒有可用的共享資料夾。')),
    rem && field('遠端連線', select('remote', d.r.remotes.map(r => [r.id, r.name]), t.remote)), rem && field('遠端路徑', input('path', t.path || '', { required: true, placeholder: '儲存桶名稱/資料夾' })),
    t.type === 'sync' && field('方向', select('dir', [['up', '從 NAS 到遠端'], ['down', '從遠端到 NAS']], t.dir)), t.type === 'sync' && field('來源刪除的檔案', select('mode', [['copy', '目的地保留'], ['sync', '目的地也刪除']], t.mode)),
    ['snapshot', 'backup'].includes(t.type) && field('保留幾份', input('keep', t.keep, { type: 'number', min: 1, max: 1000 })), t.type === 'scrub' && field('儲存空間', select('volume', d.v.map(v => [v.name, v.name]), t.volume)), t.type === 'script' && field('指令', h('textarea', { name: 'script', required: true }, t.script || ''), '以 root 身分在 bash 執行'), when_.el, check('en', '啟用排程', t.enabled)],
  { ok: '儲存', onok: f => { return api('tasks', { id: t.id || '', type: t.type, name: f.name_.value, enabled: f.en.checked, schedule: when_.get(f), shares: [...f.querySelectorAll('[name=share]:checked')].map(i => i.value), remote: f.remote?.value || '', path: f.path?.value || '', dir: f.elements.namedItem('dir')?.value || '', mode: f.mode?.value || '', keep: +(f.keep?.value || 0), volume: f.volume?.value || '', script: f.script?.value || '' }); } });
}
async function restore(t, sh) {
  const v = await api('tasks/' + t.id + '/versions');
  if (!v.length) return dialog('還原', empty('還沒有備份版本。'));
  return dialog('還原「' + t.name + '」', [field('版本', select('v', v.map(x => [x.id, when(x.time)]))), field('還原到', select('s', sh.filter(x => !x.locked).map(x => [x.name, x.name])), '會放在新的「還原-日期」資料夾，不會覆蓋現有檔案'), btn('顯示備份密碼', async () => { const p = await api('tasks/' + t.id + '/password'); dialog('備份密碼', [h('p', { class: 'note warn' }, '請把密碼存在 NAS 以外的地方。NAS 損壞時，要靠它才能用 restic 打開備份。'), secretRow('密碼', p.password)]); })], { ok: '還原', onok: f => job(api('tasks/' + t.id + '/restore', { version: f.v.value, share: f.s.value })) });
}

// ---- app center ----
function appCenter(body, ctx) {
  menu(body, [['應用程式', b => live(b, async () => { const [a, v, s] = await Promise.all(['apps', 'volumes', 'shares'].map(p => api(p))); return { a, v, s }; }, ({ a, v, s }, again) => [!a.docker && h('p', { class: 'note bad' }, 'Docker 沒有執行，目前不能安裝。'), head('應用程式', btn('自訂 Compose', () => dialog('自訂 Docker Compose', [field('名稱', input('n', '', { required: true, autocapitalize: 'off' })), field('儲存空間', select('v', v.map(x => [x.name, x.name]))), field('網頁連接埠（可不填）', input('port', '', { type: 'number' })), field('compose.yml', h('textarea', { name: 'c', required: true }))], { wide: true, ok: '安裝', onok: f => job(api('apps', { id: f.n.value.trim(), volume: f.v.value, port: +f.port.value || 0, compose: f.c.value })) }).then(again))),
    h('div', { class: 'cards' }, a.apps.map(x => h('div', { class: 'card', style: 'align-content:space-between' }, h('div', { class: 'stack', style: 'gap:4px' }, h('div', { class: 'row between' }, h('h3', {}, x.name), x.installed && tag(x.running ? '執行中' : '已停止', x.running ? 'ok' : 'warn')), h('div', { class: 'small' }, x.desc), x.like && h('div', { class: 'small dim' }, '對應 ' + x.like)),
      x.id === 'wireguard' && h('div', {}, btn('沒有對外 IP？', () => ctx.open('settings', '從外面連線'), 'sm')),
      h('div', { class: 'row' }, !x.installed ? btn('安裝', () => { const need = a.shares[x.id] || []; if (!v.length) return dialog('還不能安裝', h('p', {}, '請先建立儲存空間。')); const names = { media: '媒體資料夾', downloads: '下載資料夾', sync: '同步資料夾', recordings: '錄影資料夾' }; return dialog('安裝 ' + x.name, [field('設定存放在', select('v', v.map(y => [y.name, y.name]))), field('連接埠', input('port', x.port, { type: 'number', required: true })), need.map(k => field(names[k] || k, select('s_' + k, s.filter(y => !y.locked).map(y => [y.name, y.name])))), need.length > 0 && !s.length && h('p', { class: 'note warn' }, '請先新增共享資料夾。')], { ok: '安裝', onok: f => job(api('apps', { id: x.id, volume: f.v.value, port: +f.port.value, shares: Object.fromEntries(need.map(k => [k, f['s_' + k].value])) })) }); }, 'main sm') : [
        x.running && x.urlPort > 0 && h('a', { class: 'btn sm main', style: 'text-decoration:none', target: '_blank', rel: 'noopener', href: x.scheme + '://' + location.hostname + ':' + x.urlPort }, '開啟'), btn(x.running ? '停止' : '啟動', () => job(api('apps/' + x.id + '/' + (x.running ? 'stop' : 'start'), {})), 'sm'), btn('更新', () => job(api('apps/' + x.id + '/update', {})), 'sm'), btn('編輯部署', () => editCompose(x.id), 'sm'), btn(x.gpu ? '停用顯示卡' : '使用顯示卡', () => confirmBox(x.gpu ? '停用顯示卡？' : '讓 ' + x.name + ' 使用顯示卡？', '應用程式會重新啟動。' + (x.gpu ? '' : '轉檔或 AI 辨識也要在應用程式自己的設定裡開啟硬體加速。'), x.gpu ? '停用' : '使用', () => job(api('apps/' + x.id + '/gpu', { on: !x.gpu }))), 'sm'), btn('移除', () => confirmBox('移除 ' + x.name + '？', '程式會移除，設定和資料會留在儲存空間的 .apps 資料夾。', '移除', () => job(api('apps/' + x.id + '/remove', {}))), 'sm bad')]))))])],
  ['容器', containers], ['映像檔', images]]);
}
async function containers(b) {
  const vols = () => api('volumes'), stats = {};
  const again = live(b, () => api('containers'), (l, again) => [head('容器', btn('新增容器', async () => newContainer(await vols(), await api('shares')).then(again), 'main')), l.length ? table(['名稱', '狀態', '處理器／記憶體', ''], l.map(c => { const p = /com\.docker\.compose\.project=nas-([a-z0-9_-]+)/.exec(c.labels || '')?.[1], run = c.state === 'running', s = h('span', { class: 'small num' }, stats[c.id] || ''); s.dataset.id = c.id;
    return tr([h('b', { class: 'break' }, c.name), h('div', { class: 'small dim break' }, c.image)], [tag(run ? '執行中' : c.state === 'exited' ? '已停止' : c.state, run ? 'ok' : c.state === 'restarting' ? 'bad' : ''), h('div', { class: 'small dim' }, c.ports)], s, { act: [p && btn('編輯部署', () => editCompose(p), 'sm'), ' ', btn('記錄', async () => { const r = await api('containers/' + c.id + '/logs', {}); dialog(c.name, h('pre', {}, r.text || '沒有記錄'), { wide: true }); }, 'sm'), ' ', run && btn('執行指令', () => execIn(c), 'sm'), ' ', btn(run ? '停止' : '啟動', async () => { await api('containers/' + c.id + '/' + (run ? 'stop' : 'start'), {}); again(); }, 'sm'), ' ', run && btn('重新啟動', async () => { await api('containers/' + c.id + '/restart', {}); again(); }, 'sm'), !run && !p && btn('刪除', () => confirmBox('刪除容器 ' + c.name + '？', '容器內沒有存到資料夾的內容會消失。', '刪除', () => api('containers/' + c.id + '/remove', {})).then(again), 'sm bad')] }); })) : empty('沒有容器。')]);
  const load = async () => { try { for (const x of await api('containers/stats')) { stats[x.ID] = x.CPUPerc + '／' + x.MemUsage.split(' / ')[0]; const e = b.querySelector('[data-id="' + x.ID + '"]'); if (e) e.textContent = stats[x.ID]; } } catch {} if (b.isConnected && b.contains(box)) setTimeout(load, 8000); }, box = b.firstChild;
  setTimeout(load, 500);
}
async function editCompose(id) {
  const r = await api('apps/' + id + '/compose');
  return dialog('編輯部署：' + id, [h('p', { class: 'small dim' }, '儲存後會重新部署。新設定無法啟動時，會自動改回原本的設定。'), h('textarea', { name: 'c', style: 'min-height:46vh', spellcheck: 'false', 'aria-label': 'compose.yml' }, r.text)], { wide: true, ok: '儲存並部署', onok: f => job(api('apps/' + id + '/compose', { text: f.c.value }, 'PUT')) });
}
function newContainer(vols, sh) {
  if (!vols.length) return dialog('還不能部署', h('p', {}, '請先建立儲存空間。'));
  const rows = (add, cells) => { const box = h('div', { class: 'stack' }); return [box, btn(add, () => { const e = h('div', { class: 'row it' }, cells(), btn('移除', () => e.remove(), 'sm')); box.append(e); }, 'sm')]; };
  const n = (name, ph, st, a = {}) => input(name, '', { placeholder: ph, 'aria-label': ph, style: 'flex:' + (st || 1) + ';min-width:90px;width:auto', ...a });
  const ports = rows('加入連接埠', () => [n('ph', 'NAS 埠', 1, { type: 'number', required: true }), n('pc', '容器埠', 1, { type: 'number', required: true }), select('pp', [['tcp', 'TCP'], ['udp', 'UDP']], 'tcp', { style: 'width:auto', 'aria-label': '協定' })]);
  const mounts = rows('加入資料夾', () => [select('ms', [['', '新的私人資料夾'], ...sh.filter(x => !x.locked).map(x => [x.name, x.name])], '', { style: 'flex:1;width:auto', 'aria-label': 'NAS 資料夾' }), n('mp', '容器內路徑，例如 /data', 1.4, { required: true }), h('label', { class: 'c' }, h('input', { type: 'checkbox', name: 'mr' }), '唯讀')]);
  const env = rows('加入環境變數', () => [n('ek', '名稱', 1, { required: true }), n('ev', '值', 1.5)]);
  const get = (box, fn) => [...box.querySelectorAll('.it')].map(e => fn(k => e.querySelector('[name=' + k + ']')));
  return dialog('新增容器', [h('div', { class: 'grid2' }, field('名稱', input('nm', '', { required: true, autocapitalize: 'off' })), field('映像檔', input('im', '', { required: true, autocapitalize: 'off', placeholder: 'nginx:latest' }))), h('div', { class: 'grid2' }, field('設定存放在', select('v', vols.map(x => [x.name, x.name]))), field('重新啟動', select('re', [['unless-stopped', '除非手動停止'], ['always', '一律'], ['on-failure', '失敗時'], ['no', '不要']], 'unless-stopped'))),
    h('span', { class: 'lab' }, '連接埠'), ports, h('span', { class: 'lab' }, '資料夾'), mounts, h('span', { class: 'lab' }, '環境變數'), env, h('details', {}, h('summary', {}, '進階'), h('div', { class: 'stack', style: 'margin-top:10px' }, check('hn', '直接使用 NAS 的網路（不用設定連接埠）', false), h('div', { class: 'grid2' }, field('記憶體上限（MB）', input('mm', '', { type: 'number', min: 6 })), field('處理器上限（核心）', input('cp', '', { placeholder: '1.5' }))), field('啟動指令', input('cm', ''))))],
  { wide: true, ok: '部署', onok: f => job(api('containers', { name: f.nm.value.trim(), image: f.im.value.trim(), volume: f.v.value, restart: f.re.value, hostNet: f.hn.checked, memMB: +f.mm.value || 0, cpus: f.cp.value.trim(), command: f.cm.value, ports: get(ports[0], q => ({ host: +q('ph').value, container: +q('pc').value, proto: q('pp').value })), mounts: get(mounts[0], q => ({ share: q('ms').value, path: q('mp').value.trim(), ro: q('mr').checked })), env: get(env[0], q => ({ key: q('ek').value.trim(), val: q('ev').value })) })) });
}
// Commands run inside the container only, one at a time.
function execIn(c) {
  const out = h('pre', { style: 'min-height:8em' }, ''), i = input('cmd', '', { autocapitalize: 'off', autocomplete: 'off', placeholder: 'ls /', 'aria-label': '指令' });
  const go = act(async () => { const q = i.value; if (!q.trim()) return; out.textContent += '$ ' + q + '\n'; i.value = ''; const r = await api('containers/' + c.id + '/exec', { cmd: q }); out.textContent += r.text + (r.text && !r.text.endsWith('\n') ? '\n' : ''); out.scrollTop = 1e9; });
  i.addEventListener('keydown', e => { if (e.key === 'Enter') { e.preventDefault(); go(); } });
  return dialog('在 ' + c.name + ' 執行指令', [h('p', { class: 'small dim' }, '只在容器內執行，影響不到 NAS 系統。每個指令最多 2 分鐘，不能執行需要互動的程式。'), out, h('div', { class: 'row' }, i, btn('執行', go, 'main'))], { wide: true });
}
const images = b => live(b, () => api('images'), (l, again) => [head('映像檔', btn('下載', () => dialog('下載映像檔', field('名稱', input('i', '', { required: true, autocapitalize: 'off', placeholder: 'nginx:latest' })), { ok: '下載', onok: f => job(api('images', { image: f.i.value })) }), 'main'), btn('清除沒用到的', () => confirmBox('清除沒用到的映像檔？', '沒有任何容器使用的映像檔會刪除，需要時會再下載。', '清除', async () => { const r = await api('images/prune', {}); toast(r.text || '已清除'); }).then(again))),
  l.length ? table(['名稱', '大小', ''], l.map(i => tr([h('b', { class: 'break' }, i.Repository), ' ', h('span', { class: 'dim' }, i.Tag), h('div', { class: 'small dim' }, i.CreatedSince)], i.Size, { act: btn('刪除', async () => { await del('images/' + i.ID); again(); }, 'sm bad') }))) : empty('沒有映像檔。')]);

// ---- monitor ----
function chart(title, l, series, fmt, top) {
  const mx = top || Math.max(1, ...series.flatMap(s => l.map(x => x[s.k]))) * 1.1, n = Math.max(2, l.length), ns = 'http://www.w3.org/2000/svg';
  const svg = document.createElementNS(ns, 'svg'); svg.setAttribute('viewBox', '0 0 300 100'); svg.setAttribute('preserveAspectRatio', 'none'); svg.setAttribute('class', 'chart'); svg.setAttribute('role', 'img'); svg.setAttribute('aria-label', title);
  const line = (c, d) => { const p = document.createElementNS(ns, 'path'); p.setAttribute('class', c); p.setAttribute('d', d); svg.append(p); };
  [0.5, 99.5, 50].forEach(y => line('g', 'M0 ' + y + 'H300'));
  series.forEach((s, i) => line(i ? 'b' : 'a', l.map((x, j) => (j ? 'L' : 'M') + (j / (n - 1) * 300).toFixed(1) + ' ' + (99 - x[s.k] / mx * 98).toFixed(1)).join('') || 'M0 99'));
  const last = l.at(-1);
  return h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', {}, title), h('span', { class: 'small num' }, series.map((s, i) => [h('span', { class: 'key' + (i ? ' b' : ''), style: i ? 'margin-left:12px' : '' }), s.n + ' ' + (last ? fmt(last[s.k]) : '')]))), svg);
}
function monitor(body, ctx) {
  body.append(liveCard());
  const pc = x => Math.round(x) + '%', bs = x => bytes(x) + '/s', dur = s => { const d = Math.floor(s / 86400), H = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60); return (d ? d + ' 天 ' : '') + (H ? H + ' 小時 ' : '') + m + ' 分'; };
  ctx.every(5000, live(body, () => api('overview'), o => [h('div', { class: 'cards' }, chart('處理器', o.history, [{ k: 'cpu', n: '使用率' }], pc, 100), chart('記憶體', o.history, [{ k: 'mem', n: bytes(o.memTotal - o.memAvail) + '／' + bytes(o.memTotal) }], pc, 100), chart('網路', o.history, [{ k: 'rx', n: '接收' }, { k: 'tx', n: '傳送' }], bs), chart('硬碟', o.history, [{ k: 'read', n: '讀取' }, { k: 'write', n: '寫入' }], bs)),
    h('h2', {}, '這台 NAS'), h('div', { class: 'scroll' }, h('table', {}, h('tbody', {}, [['主機名稱', o.host], ['已開機', dur(o.uptime)], ['處理器', o.cpu + '，' + o.cores + ' 核心' + (o.temp ? '，' + o.temp + '°C' : '')], ['作業系統', o.os + '，核心 ' + o.kernel], ['版本', o.version], ...o.net.map(n => ['網路 ' + n.name, (n.up ? n.ips.join('，') : '沒有連線') + (n.speed > 0 ? '，' + n.speed + ' Mbps' : '')])].map(r => tr(h('span', { class: 'dim' }, r[0]), h('span', { class: 'break' }, r[1])))))) ]));
}
function logs(body, ctx) {
  const lv = { info: ['資訊', ''], warn: ['注意', 'warn'], error: ['錯誤', 'bad'] };
  const tabs = [['事件', b => live(b, () => api('events'), l => l.length ? table(['時間', '', '內容'], l.map(e => tr(h('span', { class: 'small num', style: 'white-space:nowrap' }, when(e.t)), tag(...lv[e.level]), h('span', { class: 'break' }, e.msg)))) : empty('沒有事件。'))],
    ['工作進度', b => live(b, () => api('jobs'), l => l.length ? l.map(j => h('details', { class: 'card', open: j.state === 'running' }, h('summary', {}, j.title + ' ', tag({ running: '執行中', done: '完成', failed: '失敗' }[j.state], { running: 'warn', done: 'ok', failed: 'bad' }[j.state]), h('span', { class: 'small dim' }, ' ' + when(j.start))), j.error && h('p', { class: 'note bad break' }, j.error), h('pre', {}, j.log || '沒有輸出'))) : empty('開機後還沒有執行過工作。'))],
    ['系統記錄', b => { const out = h('pre', {}), s = select('u', [['nasd', 'NAS 系統'], ['smbd', 'SMB'], ['nfs-server', 'NFS'], ['nas-s3', 'S3'], ['nas-tailscale', 'Tailscale'], ['docker', 'Docker'], ['ssh', 'SSH 與 SFTP'], ['vsftpd', 'FTP'], ['kernel', '核心']], 'nasd', { 'aria-label': '選擇服務', onchange: () => act(load)() }), load = async () => { out.textContent = (await api('journal?unit=' + s.value)).text; out.scrollTop = 1e9; }; b.append(s, out); act(load)(); }]];
  if (ctx.me.admin) menu(body, tabs); else tabs[0][1](body);
}

// ---- settings ----
function settings(body, ctx) {
  const mine = b => {
    if (ctx.me.from) b.append(h('p', { class: 'note' }, '這是網域帳號，名稱和密碼要在網域更改。')); else b.append(h('div', { class: 'card' }, h('h3', {}, '帳號名稱'), h('div', {}, h('b', {}, ctx.me.name)), h('div', {}, btn('更改名稱', () => dialog('更改帳號名稱', [field('新的名稱', input('n', ctx.me.name, { required: true, autocapitalize: 'off' }), nameHint), field('目前的密碼', input('p', '', { type: 'password', required: true, autocomplete: 'current-password' })), h('p', { class: 'small' }, '密碼和檔案不變。更改後要用新的名稱重新登入，網路資料夾也是。')], { ok: '更改', onok: async f => { await api('me/name', { name: f.n.value.trim(), password: f.p.value }); toast('名稱已更改，請重新登入'); setTimeout(() => location.reload(), 1500); } })))),
      h('div', { class: 'card' }, h('h3', {}, '更改密碼'), h('p', { class: 'small dim' }, '網路資料夾（SMB）也會改用新密碼。'), h('div', {}, btn('更改密碼', () => dialog('更改密碼', [field('目前的密碼', input('o', '', { type: 'password', required: true, autocomplete: 'current-password' })), field('新密碼', input('n', '', { type: 'password', required: true, minlength: 8, autocomplete: 'new-password' }), '至少 8 個字元')], { ok: '更改', onok: async f => { await api('me/password', { old: f.o.value, new: f.n.value }); toast('密碼已更改，請重新登入'); } })))));
    b.append(
      h('div', { class: 'card' }, h('h3', {}, '兩步驟驗證'), h('p', { class: 'small dim' }, '登入網頁時，除了密碼還要輸入手機上的 6 位數驗證碼。'), h('div', {}, ctx.me.totp ? btn('關閉', () => dialog('關閉兩步驟驗證', field('密碼', input('p', '', { type: 'password', required: true })), { ok: '關閉', onok: async f => { await api('me/totp', { secret: '', password: f.p.value }); toast('已關閉'); location.reload(); } }), 'bad') : btn('開啟', totp))));
    live(b, () => api('links'), (l, again) => [h('h2', {}, '分享連結'), l.length ? table(['檔案', '到期', ''], l.map(x => tr([h('span', { class: 'break' }, x.path), ' ', x.hasPass && tag('有密碼'), x.user !== ctx.me.name && h('div', { class: 'small dim' }, x.user)], when(x.expires), { act: [btn('複製', () => navigator.clipboard.writeText(location.origin + '/s/' + x.token).then(() => toast('已複製')), 'sm'), ' ', btn('停止分享', async () => { await del('links/' + x.token); again(); }, 'sm bad')] }))) : empty('沒有分享中的檔案。')]);
  };
  if (!ctx.me.admin) return mine(body);
  menu(body, ctx.arg, [['我的帳號', mine], ['通知', notifyPage],
    ['更新', b => updatesView(b, ctx)], ['UPS', b => ups(b, ctx)], ['網路', b => network(b, ctx)], ['從外面連線', b => remote(b, ctx)], ['系統', machine], ['時間', time], ['DDNS', ddns], ['憑證', certs], ['顯示卡', devices], ['root 鎖定', b => rootLock(b, ctx)], ['代理與轉發', gateway], ['防火牆', firewall], ['主機', b => live(b, () => api('overview'), (o, again) => [h('div', { class: 'card' }, h('h3', {}, '設定引導'), h('p', { class: 'small dim' }, '一步一步設定名稱、儲存空間、共享資料夾、使用者和防火牆。'), h('div', {}, btn('打開引導', () => ctx.guide()))),h('div', { class: 'card' }, h('h3', {}, '主機名稱'), h('div', {}, o.host), h('div', {}, btn('更改', () => dialog('主機名稱', field('名稱', input('n', o.host, { required: true, maxlength: 15 })), { ok: '儲存', onok: f => api('hostname', { name: f.n.value.trim() }) }).then(again)))),
      h('div', { class: 'card' }, h('h3', {}, '電源'), h('div', { class: 'row' }, btn('重新開機', () => confirmBox('重新開機？', '所有連線會中斷幾分鐘。', '重新開機', () => api('power', { action: 'reboot' }))), btn('關機', () => confirmBox('關機？', '關機後要到 NAS 旁按電源鍵才能再開啟。', '關機', () => api('power', { action: 'poweroff' })), 'bad')))])]]);
}
// Serious holes without a fix. ubuntu.com often does not answer, so this always
// says from when the list is and whether the newest lookup worked.
function openHoles(s) {
  const at = when(s.openAt), some = s.open?.length > 0;
  const from = !s.openError ? at && (some ? '這是 ' + at + ' 的資料。' : '目前沒有尚未修補的重大漏洞（' + at + ' 的資料）。')
    : '最近一次向 Ubuntu 查重大漏洞沒有完成（' + when(s.openTry) + '，' + s.openError + '），會自動再查。'
      + (at ? (some ? '這裡列的是 ' + at + ' 的資料' + (s.openPart ? '，加上這次已經查到的部分。' : '。') : at + ' 查的時候，沒有尚未修補的重大漏洞。') : some ? '這裡只列出已經查到的部分。' : '目前還沒有資料。')
      + '安全修補不靠這個查詢，照樣會自動安裝。';
  if (!some) return from && h('p', { class: 'small dim break' }, from);
  return h('div', { class: 'note warn' }, h('p', {}, '有重大漏洞，但 Ubuntu 還沒發布修補。發布後會自動安裝。'), s.open.map(o => h('details', {}, h('summary', {}, o.pkg + '：' + o.ids.length + ' 個'), h('div', { class: 'small break' }, o.ids.join('、')))), h('p', { class: 'small break' }, from));
}
function updatesView(b, ctx) {
  const up = releaseBox();
  ctx.every(15000, live(b, () => api('updates'), ({ conf: c, status: s, versions: v, now, previous: pv }, again) => {
    const f = h('form', { class: 'stack', onsubmit: e => e.preventDefault() }, check('sys', '系統套件的一般更新', !c.noSystem), check('tools', '內建元件（S3 伺服器 versitygw、雲端連線 rclone、憑證 lego）', !c.noTools), check('ap', 'Docker 應用程式', !c.noApps), check('sf', 'NAS 主程式', !c.noSelf), field('NAS 主程式的更新來源', input('src', c.source, { type: 'url', placeholder: '留空就用官方來源（GitHub）' }), '一般不用填。只會安裝簽章正確的檔案'), check('rb', '核心有安全更新時，在下面的時間自動重新開機', !c.noReboot), check('rl', 'Ubuntu 大版本（例如 24.04 升 26.04）。推出 7 天後，在下面的時間自動升級並重新開機', !c.noRelease), field('重新開機的日子', select('dy', [['0', '每天'], ...['一', '二', '三', '四', '五', '六', '日'].map((d, i) => [String(i + 1), '星期' + d])], String(c.day || 0))), field('重新開機時間', select('hr', [...Array(23).keys()].map(i => [String(i + 1), String(i + 1).padStart(2, '0') + ':00']), String(c.hour || 4)), 'NAS 現在的時間是 ' + now),
      h('div', {}, btn('儲存', async () => { await api('updates', { noSystem: !f.sys.checked, noTools: !f.tools.checked, noApps: !f.ap.checked, noReboot: !f.rb.checked, noRelease: !f.rl.checked, noSelf: !f.sf.checked, source: f.src.value.trim(), hour: +f.hr.value, day: +f.dy.value }); toast('已儲存'); again(); }, 'main')));
    if (b.contains(document.activeElement) && document.activeElement.closest('form')) return [...b.lastChild.childNodes];
    return [head('更新', s.running ? tag('檢查中', 'warn') : s.reboot ? tag('等待重新開機', 'warn') : s.error ? tag('有項目沒檢查成功', 'warn') : tag(when(s.checked) ? '已是最新' : '尚未檢查', when(s.checked) ? 'ok' : ''), btn('立即檢查', () => job(api('updates/check', {})), 'main')),
      h('p', { class: 'small' }, '系統、NAS 主程式、內建元件和應用程式都是每小時檢查一次。' + (when(s.checked) ? '上次檢查：' + when(s.checked) + '。' : '') + 'Ubuntu 的安全修補一律自動安裝，不能關閉。元件或應用程式的新版無法執行時，會自動改回舊版。'),
      s.error && s.error.split('\n').map(e => h('p', { class: 'note bad break' }, e)), s.waiting?.length > 0 && h('p', { class: 'note warn break' }, '有新版但沒有自動安裝：' + s.waiting.join('、')),
      openHoles(s),
      up, !s.release.from && s.release.found && h('div', { class: 'card' }, h('h3', {}, 'Ubuntu ' + s.release.name), h('p', { class: 'small' }, s.release.error ? !s.release.last ? s.release.error : '上次沒有升級成功，處理好原因後可以再試一次。' : '有新的 Ubuntu 大版本。升級約需 1 小時，完成後會重新開機，期間服務會中斷。'), h('div', {}, btn('檢查並升級', () => upgradeRelease(s.release).then(again)))),
      h('div', { class: 'card' }, h('h3', {}, '自動安裝'), f), h('p', { class: 'small dim' }, '目前版本：NAS ' + v.nasd + '、versitygw ' + v.versitygw + '、rclone ' + v.rclone + '。', h('a', { href: 'https://github.com/wartw/wolfnet-nas', target: '_blank', rel: 'noopener' }, '原始碼（AGPL-3.0）')),
      h('div', { class: 'card' }, h('h3', {}, '手動更新 NAS 主程式'), h('p', { class: 'small' }, '選擇下載好的 .nas 更新檔。更新時網頁會中斷幾分鐘，資料和設定會保留。新版無法啟動時，會自動改回舊版。'), h('div', { class: 'row' }, btn('上傳更新檔', () => pickUpdate(v.nasd), 'main'), btn('從 USB 隨身碟更新', () => usbUpdate(v.nasd)), btn('從更新來源安裝', () => sourceUpdate(v.nasd)), pv.version && !pv.blocked && btn('改回上一版 ' + pv.version, () => confirmBox('改回 ' + pv.version + '？', '用在新版有問題時。資料和設定會保留，但新版才有的功能會停用。網頁會中斷約 1 分鐘。之後不會自動再裝回 ' + v.nasd + '。', '改回', async () => { await api('updates/back', {}); toast('開始改回上一版'); waitVersion(v.nasd); }))), pv.blocked && h('p', { class: 'small dim' }, pv.blocked)),
      h('div', { class: 'card' }, h('h3', {}, '救援模式'), h('p', { class: 'small' }, '系統無法正常啟動時使用。可以改回上一版、從 USB 安裝更新檔、修復系統硬碟和開機選單、重設網路或管理員密碼。不能讀取檔案，也不能解除檔案鎖定。'), h('ul', { class: 'small' }, h('li', {}, '開機時在選單選「NAS Rescue」。Linux 或 NAS 主程式無法啟動時會自動進入。'), h('li', {}, '系統硬碟開不了機時，用救援 USB 開機。請趁系統正常時先做一支。')), h('div', {}, btn('製作救援 USB', () => makeStick()))),
      h('h2', {}, '更新記錄'), s.history?.length ? table(['時間', '項目', '版本'], [...s.history].reverse().slice(0, 100).map(i => tr(h('span', { class: 'small num' }, when(i.time)), [h('b', { class: 'break' }, i.name), i.cve?.length > 0 && h('div', { class: 'small break' }, '修補 ' + i.cve.join('、')), i.error && h('div', { class: 'small break' }, tag(i.name === 'Ubuntu' ? '有錯誤' : '失敗，維持舊版', 'bad'), ' ' + i.error)], h('span', { class: 'small break' }, i.from + ' → ' + i.to)))) : empty('還沒有更新記錄。')];
  }));
}
function pickUpdate(from) {
  return new Promise((ok, no) => {
    const i = h('input', { type: 'file', onchange: async () => {
      const f = i.files[0]; if (!f) return ok();
      try {
        if (!await confirmBox('安裝 ' + f.name + '？', '會先檢查簽章。安裝時網頁和檔案服務會短暫中斷。', '安裝', () => true)) return ok();
        toast('上傳中，請不要關閉網頁'); await upload('updates/upload', f); toast('檔案檢查通過，開始更新'); ok(); waitVersion(from);
      } catch (e) { no(e); }
    } });
    i.addEventListener('cancel', () => ok()); i.click();
  });
}
async function sourceUpdate(from) {
  const s = await api('updates/self');
  if (!s.newer) return toast('已經是最新版 ' + from);
  if (!await confirmBox('從 ' + from + ' 更新到 ' + s.latest + '？', (s.bad ? s.latest + ' 之前沒有裝成功，或曾經改回上一版。' : '') + '安裝時網頁會中斷幾分鐘，資料、設定和登入狀態會保留。裝不起來時會自動改回 ' + from + '。', '更新', () => true)) return;
  const j = await api('updates/self', {});
  if (j.latest) return toast('已經是最新版 ' + j.latest);
  await job(j); toast('正在安裝 ' + s.latest); waitVersion(from);
}
// The page reloads once the other version answers.
async function waitVersion(from) {
  for (const end = Date.now() + 15 * 6e4; Date.now() < end;) { await new Promise(r => setTimeout(r, 5000)); try { if ((await api('updates')).versions.nasd !== from) { location.reload(); return; } } catch {} }
}
async function usbUpdate(from) {
  const l = await api('updates/usb');
  if (!l.length) return confirmBox('找不到更新檔', '把 .nas 更新檔放在 USB 隨身碟的最上層，插到 NAS，再試一次。', '知道了', () => true);
  await dialog('從 USB 隨身碟更新', [h('p', { class: 'small' }, '會先檢查簽章。安裝時網頁和檔案服務會短暫中斷，更新失敗會自動改回舊版。'), h('div', { class: 'stack' }, l.map((u, i) => h('label', { class: 'check' }, h('input', { type: 'radio', name: 'f', value: String(i), required: true, disabled: !!u.error }), h('span', { class: 'break' }, (u.name || u.dev) + (u.error ? '：' + u.error : '（' + u.version + '）')))))], { ok: '安裝', onok: async f => { const u = l[+f.f.value]; await api('updates/usb', { dev: u.dev, name: u.name }); toast('檔案檢查通過，開始更新'); waitVersion(from); } });
}
async function makeStick() {
  const { sticks } = await api('rescue');
  if (!sticks.length) return confirmBox('找不到 USB 隨身碟', '請插上 1 GB 以上的隨身碟，再試一次。', '知道了', () => true);
  await dialog('製作救援 USB', [h('p', { class: 'note bad' }, '隨身碟上的所有資料都會清除，無法復原。'), field('隨身碟', select('d', sticks.map(d => [d.id, d.name + '　' + (d.model || 'USB') + '　' + bytes(d.size)]))), field('請輸入隨身碟的代號（例如 ' + sticks[0].name + '）', input('w', '', { required: true, autocomplete: 'off' }))], { ok: '清除並製作', danger: true, onok: f => job(api('rescue/stick', { disk: f.d.value, confirm: f.w.value.trim() })) });
}
function rootLock(b, ctx) {
  live(b, () => api('root'), (d, again) => when(d.at) ? [h('div', { class: 'row between' }, h('h2', {}, 'root 鎖定'), tag('已鎖定', 'ok')), h('p', {}, '從 ' + when(d.at) + ' 開始，只有 NAS 系統能使用 root。每小時會再檢查一次。'), h('p', { class: 'small' }, '忘記管理員密碼或連不上網路時，請在 NAS 接上螢幕和鍵盤，畫面上有重設選單。更新都在「更新」頁面進行。')]
    : [h('div', { class: 'row between' }, h('h2', {}, 'root 鎖定'), tag('未鎖定', 'warn')), h('p', {}, '鎖定後，任何人都不能取得 root，包括管理員。只有 NAS 系統本身能用。勒索軟體即使拿到管理員帳號，也不能解除檔案鎖定或清空硬碟。'),
      h('ul', { class: 'small' }, ['不能再用 SSH 或螢幕登入 Ubuntu，sudo 也會失效', '安裝 Ubuntu 時建立的帳號會停用', '開機選單會上鎖，不能修改開機參數', '指令排程改用儲存者的身分執行', '需要主機最高權限的 Docker 容器不能部署', '系統和 NAS 的更新只能在網頁進行'].map(x => h('li', {}, x))),
      d.blocks.length > 0 && h('div', { class: 'note warn' }, h('p', {}, '要先處理：'), d.blocks.map(x => h('p', { class: 'small break' }, x))),
      h('div', {}, btn('鎖定 root', async () => {
        if (!await dialog('無法復原', [h('p', {}, '鎖定後沒有解除的方法，只能重新安裝 Ubuntu。儲存空間裡的資料不受影響。'), check('a', '我知道之後不能再登入這台主機的 Ubuntu', false, { required: true }), check('b', '我知道只能重新安裝系統才能解除', false, { required: true }), check('c', '我有另外備份重要資料', false, { required: true })], { ok: '下一步', onok: () => true })) return;
        await dialog('最後確認', [field('請輸入「鎖定 root」', input('w', '', { required: true })), field('你的 NAS 密碼', input('p', '', { type: 'password', required: true, autocomplete: 'current-password' }))], { ok: '鎖定', danger: true, onok: f => job(api('root/lock', { confirm: f.w.value.trim(), password: f.p.value, accept: true })) }); again();
      }, 'main'))]);
}
async function upgradeRelease(r) {
  const x = await api('updates/release');
  if (x.blocks.length) return dialog('現在不能升級', [h('p', {}, '目前是 ' + x.now + '。'), x.blocks.map(b => h('p', { class: 'note warn' }, b))]);
  return typeToConfirm('升級到 Ubuntu ' + r.name + '？', '檢查都通過了，NAS 需要的套件在新版都有。' + (x.tested ? '' : '這個版本的 NAS 還沒有完整測試過這個升級。') + '升級後不能退回舊版，請先備份重要資料，並確認電源穩定。設定會先另存一份。升級途中可能連不上 NAS，完成後會自動重新開機。', r.found, '開始升級', f => api('updates/release', { confirm: r.found }));
}
function totp() {
  const a = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567', s = [...crypto.getRandomValues(new Uint8Array(32))].map(x => a[x % 32]).join('');
  return dialog('開啟兩步驟驗證', [h('p', {}, '在手機的驗證器程式（例如 Google Authenticator）選「輸入設定金鑰」，貼上這串金鑰：'), secretRow('設定金鑰', s), h('a', { href: 'otpauth://totp/NAS?secret=' + s + '&issuer=NAS' }, '在這支手機的驗證器開啟'), field('手機顯示的 6 位數', input('c', '', { required: true, inputmode: 'numeric', maxlength: 6 })), field('你的 NAS 密碼', input('p', '', { type: 'password', required: true }))], { ok: '開啟', onok: async f => { await api('me/totp', { secret: s, code: f.c.value.trim(), password: f.p.value }); toast('已開啟'); location.reload(); } });
}

export const apps = [
  { id: 'storage', name: '儲存空間', icon: 'disk', color: '#0c6b5e', admin: true, render: storage },
  { id: 'shares', name: '共享資料夾', icon: 'share', color: '#94521a', admin: true, area: 'shares', render: shares },
  { id: 'users', name: '使用者', icon: 'users', color: '#3a5a99', admin: true, area: 'users', render: users },
  { id: 'services', name: '檔案服務', icon: 'net', color: '#4b6b2f', admin: true, width: 720, render: services },
  { id: 's3', name: 'S3 儲存', icon: 'bucket', color: '#a8432b', admin: true, render: s3 },
  { id: 'san', name: '區塊儲存', icon: 'san', color: '#7a5c12', admin: true, render: san },
  { id: 'backup', name: '備份與排程', icon: 'backup', color: '#6a4a94', admin: true, render: backup },
  { id: 'apps', name: '應用中心', icon: 'apps', color: '#9a3b63', admin: true, width: 980, render: appCenter },
  { id: 'vms', name: '虛擬機', icon: 'vm', color: '#2f6b6f', admin: true, width: 980, render: machines },
  { id: 'fns', name: '無伺服器', icon: 'fn', color: '#5a4fa3', admin: true, width: 980, render: functions },
  { id: 'monitor', name: '系統監控', icon: 'chart', color: '#1f6f8b', admin: true, area: 'monitor', render: monitor },
  { id: 'logs', name: '記錄', icon: 'log', color: '#5c6166', admin: true, area: 'monitor', render: logs },
  { id: 'power', name: '定時開關機', icon: 'power', color: '#8a3b3b', admin: true, width: 640, render: schedule },
  { id: 'settings', name: '設定', icon: 'gear', color: '#444f5a', width: 760, render: settings },
];
