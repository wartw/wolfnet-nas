// Virtual machines, their images, and the devices they can take over.
import { h, api, del, btn, bytes, when, input, select, field, check, dialog, confirmBox, typeToConfirm, toast, job, jobBox } from './core.js';
import { live, head, table, tr, tag, empty, menu } from './views.js';

const states = { running: ['執行中', 'ok'], paused: ['已暫停', 'warn'], off: ['已關機', ''], stopping: ['關機中', 'warn'] };
const systems = [['linux', 'Linux'], ['windows', 'Windows'], ['other', '其他']];
const nicModels = [['virtio', 'VirtIO（最快）'], ['e1000e', 'Intel（相容性好）'], ['rtl8139', 'Realtek（舊系統）']];
const buses = [['virtio', 'VirtIO（最快）'], ['scsi', 'VirtIO SCSI'], ['sata', 'SATA（相容性好）'], ['ide', 'IDE（舊系統）']];
const mem = mb => mb % 1024 ? mb + ' MB' : mb / 1024 + ' GB';
const screen = v => window.open('screen.html?id=' + v.id, '_blank', 'noopener');

export function machines(body, ctx) {
  if (!ctx.me.admin) return list(body, ctx);
  menu(body, [['虛擬機', b => list(b, ctx)], ['映像檔', isos], ['裝置直通', b => passthrough(b)]]);
}

function list(body, ctx) {
  ctx.every(5000, live(body, () => api('vms'), (d, again) => {
    const admin = ctx.me.admin;
    if (!d.ready) return admin ? [h('p', {}, '在 NAS 上執行 Windows、Linux 等完整的電腦。需要先安裝約 500 MB 的元件。'), !d.kvm && h('p', { class: 'note warn' }, '這台 NAS 的處理器沒有開啟虛擬化，虛擬機無法啟動。請到主機板的 BIOS 開啟 Intel VT-x 或 AMD-V。'), h('div', {}, btn('安裝虛擬機功能', () => jobBox(api('vms/install', {}), '安裝在 NAS 上進行，關掉視窗或瀏覽器都不會中斷。'), 'main'))] : empty('虛擬機功能還沒有安裝。');
    const used = d.list.filter(v => v.state !== 'off').reduce((a, v) => a + v.memMB, 0);
    return [admin && head('虛擬機', btn('新增', () => edit(null, d).then(again), 'main'), btn('匯入', () => bring(d))),
      !d.kvm && h('p', { class: 'note warn' }, '這台 NAS 的處理器沒有開啟虛擬化，虛擬機無法啟動。請到主機板的 BIOS 開啟 Intel VT-x 或 AMD-V。'),
      admin && h('p', { class: 'small dim' }, '執行中的虛擬機使用 ' + mem(used) + ' 記憶體，NAS 共有 ' + (d.memMB / 1024).toFixed(1) + ' GB' + '、' + d.cpus + ' 個處理器核心。'),
      d.list.length ? h('div', { class: 'cards' }, d.list.map(v => card(v, d, admin, again))) : empty(admin ? '還沒有虛擬機。先到「映像檔」加入安裝光碟，再按「新增」。' : '沒有分配給你的虛擬機。')];
  }));
}

function card(v, d, admin, again) {
  const on = v.state !== 'off', busy = d.busy?.[v.id], power = a => async () => { await api('vms/' + v.id + '/power', { action: a }); again(); };
  return h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', { class: 'break' }, v.name), tag(...(states[v.state] || [v.state, 'warn']))),
    v.desc && h('div', { class: 'small break' }, v.desc),
    h('div', { class: 'small num' }, v.cpus + ' 核心，記憶體 ' + mem(v.memMB) + '，占用 ' + bytes(v.space)),
    on && h('div', { class: 'small num' }, '處理器 ' + Math.round(v.cpu) + '%' + (v.used ? '，記憶體 ' + bytes(v.used) : '')),
    v.ips.length > 0 && h('div', { class: 'small num break' }, 'IP：' + v.ips.join('、')),
    busy && h('div', { class: 'small' }, tag('正在' + busy, 'warn')), admin && on && v.dirty && h('div', { class: 'small dim' }, '有設定要關機再啟動後才會生效。'),
    h('div', { class: 'row' }, !on || v.state === 'paused' ? btn(on ? '繼續' : '啟動', power('start'), 'sm main') : v.video !== 'none' && btn('開啟畫面', () => screen(v), 'sm main'),
      v.state === 'running' && btn('關機', power('shutdown'), 'sm'), btn('更多', () => more(v, d, admin, again), 'sm')));
}

function more(v, d, admin, again) {
  const on = v.state !== 'off', close = e => e.currentTarget?.closest('dialog')?.close();
  const act = (label, fn, cls = '') => btn(label, async e => { close(e); await fn(); again(); }, cls), power = a => () => api('vms/' + v.id + '/power', { action: a });
  return dialog(v.name, [h('div', { class: 'row' }, v.state === 'running' && [act('重新開機', power('reboot')), act('暫停', power('pause'))],
    on && act('強制關機', () => confirmBox('強制關機？', '和直接拔掉電源一樣，還沒存檔的資料會遺失。', '強制關機', power('off')), 'bad'), on && act('強制重新開機', () => confirmBox('強制重新開機？', '和按電腦的重設鍵一樣，還沒存檔的資料會遺失。', '重新開機', power('reset')), 'bad')),
  admin && h('div', { class: 'row' }, act('編輯設定', () => edit(v, d)), act('快照', () => snapshots(v.id)),
    !on && act('複製', () => dialog('複製 ' + v.name, field('新的名稱', input('n', v.name + ' 複本', { required: true, maxlength: 100 }), '會換新的 MAC 位址，不會複製快照'), { ok: '複製', onok: f => job(api('vms/' + v.id + '/clone', { name: f.n.value })) })),
    !on && act('匯出 OVA', async () => { const s = (await api('shares')).filter(x => !x.locked); return dialog('匯出 ' + v.name, [h('p', {}, '匯出的檔案可以在 VMware、VirtualBox 等軟體開啟。'), field('存到共享資料夾', select('s', s.map(x => [x.name, x.name])))], { ok: '匯出', onok: f => job(api('vms/' + v.id + '/export', { share: f.s.value })) }); }),
    !on && act('刪除', () => typeToConfirm('刪除 ' + v.name + '？', '所有磁碟和快照都會刪除，無法復原。', v.name, '刪除', async () => { await del('vms/' + v.id + '?confirm=' + encodeURIComponent(v.name)); toast('已刪除'); }), 'bad')),
  admin && on && h('p', { class: 'small dim' }, '關機後才能複製、匯出或刪除。')]);
}

function snapshots(id) {
  const box = h('div', { class: 'stack' });
  const again = live(box, async () => (await api('vms')).list.find(v => v.id === id), v => [h('div', { class: 'row' }, btn('建立快照', () => dialog('建立快照', [field('說明（可不填）', input('d', '', { maxlength: 60 })), v.state !== 'off' && h('p', { class: 'small' }, '會記下磁碟目前的內容，不含執行中的程式。還原時和重新開機一樣。')], { ok: '建立', onok: async f => { await api('vms/' + id + '/snapshots', { desc: f.d.value }); toast('快照已建立'); } }).then(again), 'main')),
    v.snaps?.length ? table(['時間', '說明', ''], [...v.snaps].reverse().map(s => tr(h('span', { class: 'small num' }, when(s.at)), h('span', { class: 'break' }, s.desc || (s.auto ? '自動' : '')), { act: [btn('還原', () => confirmBox('還原到 ' + when(s.at) + '？', '之後的變更都會消失，無法復原。想保留現在的狀態，請先建立一個快照。', '還原', async () => { await api('vms/' + id + '/snapshots/' + s.name + '/revert', {}); toast('已還原'); }), 'sm'), ' ', btn('刪除', () => confirmBox('刪除這個快照？', '虛擬機目前的內容不受影響。', '刪除', () => del('vms/' + id + '/snapshots/' + s.name)).then(again), 'sm bad')] }))) : empty('還沒有快照。'),
    v.state !== 'off' && h('p', { class: 'small dim' }, '還原前要先關機。')]);
  return dialog('快照', box, { wide: true });
}

// Rows that can be added and removed.
function rows(add, items, cells, max) {
  const box = h('div', { class: 'stack' }), one = x => { const e = h('div', { class: 'row it' }, cells(x), btn('移除', () => { e.remove(); b.hidden = false; }, 'sm')); e.item = x; box.append(e); b.hidden = box.children.length >= max; };
  const b = btn(add, () => one(null), 'sm'); items.forEach(one);
  return { el: [box, h('div', {}, b)], get: fn => [...box.children].map(e => fn(k => e.querySelector('[name=' + k + ']'), e.item)) };
}
const wide = 'flex:1;min-width:120px;width:auto';

async function edit(v, d) {
  const [vols, iso, dev, users] = await Promise.all(['volumes', 'isos', 'pci', 'users'].map(p => api(p)));
  if (!vols.length) return dialog('還不能新增', h('p', {}, '請先建立儲存空間。'));
  const isNew = !v, on = v && v.state !== 'off';
  v ||= { name: '', desc: '', os: 'linux', volume: vols[0].name, cpus: Math.min(2, d.cpus), memMB: 2048, uefi: true, disks: [{ file: '', bus: 'virtio', gb: 32, ssd: true }], nics: [{ net: 'nat', model: 'virtio' }], isos: [], video: 'virtio', weight: 100, keep: 7 };
  const nets = [['nat', 'NAT（可以上網，外面連不進來）'], ...d.shared.map(p => ['bridge:' + p, p + ' 橋接（從路由器取得 IP）']), ...d.ports.map(p => ['direct:' + p, p + ' 直接連線（不能和 NAS 互連）'])];
  for (const n of v.nics) if (!nets.some(x => x[0] === n.net)) nets.push([n.net, n.net + '（目前無法使用）']);
  const disks = rows('加入磁碟', v.disks, x => [input('gb', x?.gb || 32, { type: 'number', min: x?.gb || 1, max: 65536, required: true, 'aria-label': '容量（GB）', style: 'width:100px' }), 'GB', select('bus', buses, x?.bus || (os.value === 'windows' ? 'sata' : 'virtio'), { 'aria-label': '介面', style: wide }), input('io', x?.iops || '', { type: 'number', min: 0, max: 1000000, placeholder: 'IOPS 不限', 'aria-label': 'IOPS 上限', style: 'width:120px' }), select('dv', [...(isNew ? [['', '跟虛擬機放一起']] : []), ...vols.map(k => [k.name, '存在 ' + k.name + '（剩 ' + bytes(k.size - k.used) + '）'])], x?.file ? x.volume || v.volume : isNew ? '' : v.volume, { 'aria-label': '磁碟存放的儲存空間', style: 'width:210px' })], 8);
  const nics = rows('加入網路卡', v.nics, x => [select('net', nets, x?.net || 'nat', { 'aria-label': '網路', style: wide }), select('model', nicModels, x?.model || (os.value === 'windows' ? 'e1000e' : 'virtio'), { 'aria-label': '型號', style: wide }), input('mac', x?.mac || '', { placeholder: 'MAC（自動）', 'aria-label': 'MAC 位址', style: 'width:170px' })], 8);
  const cds = h('div', { class: 'grid2' }), drawCD = () => { const l = [['', '沒有光碟'], ...iso.filter(i => i.volume === vol.value).map(i => [i.name, i.name])]; cds.replaceChildren(...[0, 1].map(n => field('光碟 ' + (n + 1), select('cd' + n, l, v.isos?.[n] || '')))); };
  const vol = select('vol', vols.map(x => [x.name, x.name]), v.volume, { onchange: drawCD, disabled: !isNew });
  const os = select('os', systems, v.os, { onchange: () => { const w = os.value === 'windows'; hint.hidden = !w; if (!isNew) return; f('tpm').checked = f('sec').checked = w; f('mem').value = w ? 4 : 2; for (const e of form.querySelectorAll('[name=bus]')) e.value = w ? 'sata' : 'virtio'; for (const e of form.querySelectorAll('[name=model]')) e.value = w ? 'e1000e' : 'virtio'; for (const e of form.querySelectorAll('[name=gb]')) e.value = w ? 64 : 32; } });
  const hint = h('p', { class: 'small', hidden: v.os !== 'windows' }, 'Windows 沒有內建 VirtIO 驅動程式，所以先用相容的 SATA 和 Intel 網路卡。到「映像檔」下載 VirtIO 驅動光碟並安裝後，可以改用較快的 VirtIO。');
  const own = dev.pci.filter(p => !p.blocked && (p.driver === 'vfio-pci' || p.reserve || v.pci?.includes(p.addr)));
  const f = n => form.querySelector('[name=' + n + ']');
  const form = h('div', { class: 'stack' },
    on && h('p', { class: 'note' }, '虛擬機正在執行。大部分變更要關機再啟動後才會生效。'),
    h('div', { class: 'grid2' }, field('名稱', input('nm', v.name, { required: true, maxlength: 100 })), field('作業系統', os), field('存放在', vol)), hint,
    h('div', { class: 'grid2' }, field('處理器核心', input('cpu', v.cpus, { type: 'number', min: 1, max: d.cpus, required: true }), 'NAS 有 ' + d.cpus + ' 個'), field('記憶體（GB）', input('mem', v.memMB / 1024, { type: 'number', min: 0.125, step: 0.125, required: true }), 'NAS 有 ' + (d.memMB / 1024).toFixed(1) + ' GB')),
    h('span', { class: 'lab' }, '磁碟'), disks.el, h('span', { class: 'lab' }, '光碟'), cds, check('cdb', '優先從光碟開機', v.cdBoot), h('span', { class: 'lab' }, '網路'), nics.el,
    h('details', {}, h('summary', {}, '開機、安全與相容性'), h('div', { class: 'stack', style: 'margin-top:10px' }, check('uefi', 'UEFI 開機（關閉就用傳統 BIOS）', v.uefi, { disabled: !isNew }), check('sec', '安全開機', v.secure), check('tpm', 'TPM 2.0（Windows 11 需要）', v.tpm), check('cmp', '使用通用處理器型號，方便搬到其他主機（比較慢）', v.compat), check('au', 'NAS 開機後自動啟動', v.auto), field('處理器優先權', select('wt', [['50', '低'], ['100', '一般'], ['200', '高']], String([50, 100, 200].includes(v.weight) ? v.weight : 100))), field('顯示卡', select('vid', [['virtio', '標準'], ['vga', '相容（舊系統）'], ['none', '沒有（使用直通的顯示卡）']], v.video)))),
    h('details', {}, h('summary', {}, 'USB 與直通裝置'), h('div', { class: 'stack', style: 'margin-top:10px' }, dev.usb.length || v.usb?.length ? [...dev.usb, ...(v.usb || []).filter(u => !dev.usb.some(x => x.id === u)).map(u => ({ id: u, name: u + '（沒有接上）' }))].map(u => check('usb', u.name, v.usb?.includes(u.id), { value: u.id })) : h('p', { class: 'small dim' }, '沒有接上 USB 裝置。'), own.length ? own.map(p => check('pci', p.name, v.pci?.includes(p.addr), { value: p.addr })) : h('p', { class: 'small dim' }, '要直通顯示卡或網路卡，請先到「裝置直通」保留裝置。'))),
    h('details', {}, h('summary', {}, '自動快照與使用權限'), h('div', { class: 'stack', style: 'margin-top:10px' }, h('div', { class: 'grid2' }, field('自動快照', select('ev', [['0', '不要'], ['1', '每小時'], ['6', '每 6 小時'], ['24', '每天'], ['168', '每週']], String(v.every || 0))), field('保留幾份', input('kp', v.keep || 7, { type: 'number', min: 1, max: 200 }))), h('span', { class: 'lab' }, '可以開關機和使用畫面的人'), (users.users || users).filter(u => !u.admin).map(u => check('who', u.name, v.users?.includes(u.name), { value: u.name })), h('p', { class: 'small dim' }, '管理員可以使用全部虛擬機。'), field('說明', input('ds', v.desc, { maxlength: 300 })))));
  drawCD();
  const all = n => [...form.querySelectorAll('[name=' + n + ']:checked')].map(i => i.value);
  return dialog(isNew ? '新增虛擬機' : '編輯 ' + v.name, form, { wide: true, ok: isNew ? '建立' : '儲存', onok: async () => {
    const q = { ...v, name: f('nm').value, desc: f('ds').value, os: os.value, volume: vol.value, cpus: +f('cpu').value, memMB: Math.round(+f('mem').value * 1024), compat: f('cmp').checked, uefi: f('uefi').checked, secure: f('sec').checked, tpm: f('tpm').checked,
      disks: disks.get((g, x) => ({ file: x?.file || '', volume: x?.file ? x.volume || '' : g('dv').value, to: g('dv').value, ssd: x?.ssd ?? true, bus: g('bus').value, gb: +g('gb').value, iops: +g('io').value || 0 })), nics: nics.get(g => ({ net: g('net').value, model: g('model').value, mac: g('mac').value.trim() })),
      isos: [f('cd0').value, f('cd1').value].filter(Boolean), cdBoot: f('cdb').checked, usb: all('usb'), pci: all('pci'), users: all('who'), video: f('vid').value, weight: +f('wt').value, auto: f('au').checked, every: +f('ev').value, keep: +f('kp').value };
    const gone = (v.disks || []).filter(x => x.file && !q.disks.some(y => y.file === x.file));
    if (gone.length && !await confirmBox('刪除 ' + gone.length + ' 顆磁碟？', '移除的磁碟會連同資料一起刪除，無法復原。', '刪除並儲存', () => true)) throw new Error('已取消，沒有儲存');
    const moves = q.disks.filter(x => x.file && x.to && x.to !== (x.volume || v.volume)).map(x => [x.file, x.to]);
    if (moves.length && v.state && v.state !== 'off') throw new Error('要搬移磁碟，請先把虛擬機關機');
    q.disks.forEach(x => { delete x.to; });
    await api('vms', q); toast(isNew ? '已建立，可以啟動了' : '已儲存');
    (async () => { for (const [file, volume] of moves) await jobBox(api('vms/' + v.id + '/move', { file, volume }), '搬完核對沒問題才會刪除原來的檔案。期間不能啟動這台虛擬機。'); })().catch(e => toast(e.message, true));
  } });
}

async function bring(d) {
  const [vols] = await Promise.all([api('volumes')]);
  const os = select('os', systems, 'linux');
  return dialog('匯入虛擬機', [h('p', { class: 'small' }, '先把檔案放進共享資料夾。支援 OVA、VMDK、VHD、VHDX、VDI、QCOW2 和 RAW（img）。'), field('檔案路徑', input('p', '', { required: true, placeholder: '/資料夾/檔名.ova', autocapitalize: 'off' })), field('名稱', input('nm', '', { required: true, maxlength: 100 })),
    h('div', { class: 'grid2' }, field('作業系統', os), field('存放在', select('vol', vols.map(x => [x.name, x.name]))), field('處理器核心', input('cpu', Math.min(2, d.cpus), { type: 'number', min: 1, max: d.cpus })), field('記憶體（GB）', input('mem', 2, { type: 'number', min: 0.125, step: 0.125 }))), check('uefi', '原本用 UEFI 開機', false), h('p', { class: 'small dim' }, 'OVA 會用檔案裡記錄的處理器和記憶體大小。無法開機時，通常是 UEFI 選錯了，刪除後重新匯入即可。')],
  { ok: '匯入', onok: f => job(api('vms/import', { from: f.p.value.trim(), name: f.nm.value, os: os.value, volume: f.vol.value, cpus: +f.cpu.value, memMB: Math.round(+f.mem.value * 1024), uefi: f.uefi.checked, nics: [{ net: 'nat', model: os.value === 'linux' ? 'virtio' : 'e1000e' }], video: 'virtio', keep: 7 })) });
}

function isos(b) {
  live(b, async () => ({ l: await api('isos'), v: await api('volumes') }), ({ l, v }, again) => {
    const vol = () => field('存放在', select('v', v.map(x => [x.name, x.name])), '虛擬機只能使用同一個儲存空間的映像檔');
    if (!v.length) return empty('請先建立儲存空間。');
    return [head('映像檔', btn('加入', () => dialog('加入映像檔', [field('網址或檔案路徑', input('p', '', { required: true, autocapitalize: 'off', placeholder: 'https://… 或 /資料夾/檔名.iso' })), vol()], { ok: '加入', onok: f => job(api('isos', { from: f.p.value.trim(), volume: f.v.value })) }), 'main'), btn('下載 Windows 驅動光碟', () => dialog('下載 VirtIO 驅動光碟', [h('p', {}, '讓 Windows 使用較快的磁碟和網路，也包含關機用的代理程式。約 700 MB，由 Fedora 專案提供。'), vol()], { ok: '下載', onok: f => job(api('isos', { from: 'virtio-win', volume: f.v.value })) }))),
      l.length ? table(['檔案', '大小', ''], l.map(i => tr([h('b', { class: 'break' }, i.name), h('div', { class: 'small dim' }, i.volume)], bytes(i.size), { act: btn('刪除', () => confirmBox('刪除 ' + i.name + '？', '需要時要重新加入。', '刪除', () => del('isos/' + i.volume + '/' + encodeURIComponent(i.name))).then(again), 'sm bad') }))) : empty('還沒有映像檔。作業系統的安裝光碟通常是 .iso 檔。')];
  });
}

const kinds = { gpu: '顯示卡', audio: '音效', net: '網路卡', usb: 'USB 控制器', storage: '儲存控制器', other: '其他' }, makers = { amd: 'AMD', nvidia: 'NVIDIA', intel: 'Intel' };

function passthrough(b) {
  live(b, () => api('pci'), (d, again) => {
    const boot = '重新開機後生效。';
    return [h('h2', {}, '裝置直通'), h('p', { class: 'small' }, '把整張顯示卡或網路卡交給一台虛擬機。保留後 NAS 和 Docker 就不能再使用它。'),
      !d.ready ? empty('請先安裝虛擬機功能。') : !d.iommu && h('div', { class: 'card' }, h('div', {}, '直通功能（IOMMU）還沒有開啟。請先在主機板的 BIOS 開啟 Intel VT-d 或 AMD-Vi。'), h('div', {}, btn('開啟直通功能', () => confirmBox('開啟直通功能？', '會修改開機參數，重新開機後生效。', '開啟', async () => { await api('pci/iommu', {}); toast('已設定，請重新開機'); })))),
      d.pci.length ? table(['裝置', '狀態', ''], d.pci.map(p => { const more = p.with.map(w => d.pci.find(x => x.addr === w)?.name || w); return tr([h('b', { class: 'break' }, p.name), h('div', { class: 'small dim' }, (kinds[p.class] || p.class) + '，' + p.addr), more.length > 0 && h('div', { class: 'small break' }, '要一起保留：' + more.join('、'))],
        [p.blocked ? h('span', { class: 'small' }, p.blocked) : p.driver === 'vfio-pci' ? tag('已保留', 'ok') : p.reserve ? tag('等待重新開機', 'warn') : tag('NAS 使用'), p.vm && h('div', { class: 'small' }, '虛擬機：' + p.vm)],
        { act: d.ready && d.iommu && !p.blocked && btn(p.reserve ? '還給 NAS' : '保留', () => confirmBox(p.reserve ? '還給 NAS？' : '保留給虛擬機？', p.name + '。' + (p.class === 'gpu' && !p.reserve ? '保留唯一的顯示卡後，NAS 接的螢幕不會有畫面，但網頁不受影響。' : '') + boot, '確定', async () => { await api('pci/' + p.addr + '/reserve', { on: !p.reserve }); toast(boot); }).then(again), 'sm') }); })) : empty('沒有可以直通的裝置。')];
  });
}

export function devices(b) {
  live(b, () => api('pci'), d => {
    const l = d.pci.filter(p => p.class === 'gpu'), has = [...new Set(l.map(p => p.vendor))].filter(v => makers[v]);
    return [h('h2', {}, '顯示卡'), h('p', { class: 'small' }, '給影片轉檔和 AI 辨識使用。驅動程式裝好後，到「應用商店」的「已安裝」替應用程式開啟顯示卡。要交給虛擬機，請到「虛擬機」的「裝置直通」。'),
      l.length ? h('div', { class: 'cards' }, l.map(p => h('div', { class: 'card' }, h('h3', { class: 'break' }, p.name), h('div', { class: 'small dim' }, (makers[p.vendor] || p.vendor) + (p.driver ? '，驅動程式 ' + p.driver : '，沒有驅動程式')),
        (p.busy >= 0 || p.temp > 0 || p.memAll > 0) && h('div', { class: 'small num' }, [p.busy >= 0 && '使用率 ' + p.busy + '%', p.memAll > 0 && '記憶體 ' + bytes(p.memUsed) + '／' + bytes(p.memAll), p.temp > 0 && p.temp + '°C'].filter(Boolean).join('，')), p.note ? h('div', { class: 'small' }, p.note) : p.render && h('div', {}, tag('Docker 可以使用', 'ok'))))) : empty('沒有偵測到顯示卡。'),
      has.length > 0 && h('div', { class: 'row' }, has.map(v => btn('安裝 ' + makers[v] + ' 驅動程式', () => confirmBox('安裝 ' + makers[v] + ' 驅動程式？', v === 'nvidia' ? '會下載約 1 GB，並重新啟動 Docker，容器會中斷一下。裝好後可能要重新開機。' : '驅動程式已在 Ubuntu 核心裡，這裡會補上韌體和影片加速元件。', '安裝', () => { jobBox(api('gpu/' + v + '/install', {})).catch(e => toast(e.message, true)); return true; }))))];
  });
}
