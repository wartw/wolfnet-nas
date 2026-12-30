// Settings of the machine: network, time, dynamic DNS and certificates.
import { h, api, del, btn, input, select, field, check, dialog, confirmBox, toast, job, jobBox, when, bytes } from './core.js';
import { live, head, table, tr, tag, empty } from './views.js';

const v4 = [['dhcp', '自動取得（DHCP）'], ['static', '固定 IP'], ['off', '不使用']], v6 = [['auto', '自動'], ['static', '固定 IP'], ['off', '不使用']];
const bondNames = { 'active-backup': '備援（一條斷線就換另一條，任何交換器都能用）', '802.3ad': 'LACP（交換器也要設定）', 'balance-alb': '自動分流（不需要設定交換器）' };

export function network(b, ctx) {
  const draw = live(b, () => api('network'), ({ conf, ports, now, trial }, again) => {
    const c = structuredClone(conf); c.dns ||= [];
    const members = new Set(c.ifs.flatMap(i => i.members || []));
    const save = async () => {
      await api('network', c);
      toast('網路設定套用中，請稍候');
      confirmNet(c);
    };
    const edit = (i, isNew) => ifDialog(i, c, ports).then(r => { if (!r) return; if (isNew) c.ifs.push(r); else Object.assign(i, r); return review(c, save); }).then(again);
    const live = n => now.find(x => x.name === n);
    return [head('網路', btn('合併網路埠', () => edit({ kind: 'bond', name: 'bond' + c.ifs.filter(i => i.kind === 'bond').length, mode: 'dhcp', mode6: 'auto', members: [], bond: 'active-backup', mtu: 0 }, true)), btn('新增 VLAN', () => edit({ kind: 'vlan', name: '', mode: 'dhcp', mode6: 'auto', parent: c.ifs.find(i => !members.has(i.name))?.name, vlan: 0, mtu: 0 }, true))),
      trial > 0 && h('div', { class: 'note warn' }, h('p', {}, '新的網路設定正在試用，' + trial + ' 秒內沒有確認就會改回原本的設定。'), h('div', { style: 'margin-top:8px' }, btn('保留新設定', async () => { await api('network/keep', {}); toast('已保留'); again(); }, 'main'))),
      h('div', { class: 'cards' }, c.ifs.map(i => { const l = live(i.name), m = c.ifs.find(x => x.members?.includes(i.name)); return h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', {}, i.name), tag(l?.up ? '已連線' : '沒有連線', l?.up ? 'ok' : 'warn')),
        h('div', { class: 'small dim' }, i.kind === 'bond' ? '合併 ' + i.members.join('＋') : i.kind === 'vlan' ? i.parent + ' 的 VLAN ' + i.vlan : (l?.mac || '') + (l?.speed > 0 ? '，' + l.speed + ' Mbps' : '')),
        m ? h('div', { class: 'small' }, '屬於 ' + m.name) : [h('div', { class: 'small' }, 'IPv4：' + v4.find(x => x[0] === i.mode)[1] + (i.gateway && i.mode === 'static' ? '，閘道 ' + i.gateway : '')), h('div', { class: 'small break num' }, (l?.ips || []).join('、') || '目前沒有 IP'), i.share && h('div', { class: 'small' }, '虛擬機可以共用這個網路')],
        h('div', { class: 'row' }, !m && btn('編輯', () => edit(i), 'sm'), i.kind !== 'port' && btn('刪除', () => { const d = structuredClone(c); d.ifs = d.ifs.filter(x => x.name !== i.name); return review(d, async () => { await api('network', d); confirmNet(d); }).then(again); }, 'sm bad'))); })),
      h('div', { class: 'card' }, h('h3', {}, 'DNS 伺服器'), h('div', {}, c.dns.join('、') || '由路由器提供'), h('div', {}, btn('更改', () => dialog('DNS 伺服器', field('IP，用逗號分開', input('d', c.dns.join(', '), { placeholder: '1.1.1.1, 8.8.8.8' }), '留空就用路由器提供的'), { ok: '下一步', onok: f => { c.dns = f.d.value.split(/[\s,，、]+/).filter(Boolean); return true; } }).then(r => r && review(c, save)).then(again), 'sm'))),
      h('p', { class: 'small dim' }, '更改後有 2 分鐘的試用時間。連不上或沒有確認時，會自動改回原本的設定。')];
  });
  ctx.every(10000, draw);
}
const review = (c, save) => confirmBox('套用網路設定？', '連線會中斷幾秒。IP 改變時，網頁會試著帶你到新的位址，請在 2 分鐘內按「保留新設定」。', '套用', save);
function ifDialog(i, c, ports) {
  const st = h('div', { class: 'stack' }, field('IP 位址', input('ad', i.addr || '', { placeholder: '192.168.1.10/24' }), '斜線後是網段長度，一般家用是 /24'), field('閘道', input('gw', i.gateway || '', { placeholder: '192.168.1.1' }), '只有連到網際網路的那個介面要填')), s6 = h('div', { class: 'stack' }, field('IPv6 位址', input('a6', i.addr6 || '', { placeholder: '2001:db8::10/64' })), field('IPv6 閘道', input('g6', i.gate6 || '')));
  const m = select('mo', v4, i.mode, { onchange: () => sync() }), n = select('m6', v6, i.mode6, { onchange: () => sync() }), sync = () => { st.hidden = m.value !== 'static'; s6.hidden = n.value !== 'static'; }; sync();
  const used = new Set(c.ifs.filter(x => x !== i && x.name !== i.name).flatMap(x => x.members || []));
  return dialog(i.kind === 'bond' ? '合併網路埠' : i.kind === 'vlan' ? 'VLAN' : i.name, [
    i.kind === 'bond' && [h('div', {}, h('span', { class: 'lab' }, '要合併的網路埠（至少兩個）'), ports.filter(p => !used.has(p)).map(p => check('mb', p, i.members.includes(p), { value: p }))), field('模式', select('bo', Object.entries(bondNames), i.bond))],
    i.kind === 'vlan' && h('div', { class: 'grid2' }, field('網路介面', select('pa', c.ifs.filter(x => x.kind !== 'vlan' && !c.ifs.some(y => y.members?.includes(x.name))).map(x => [x.name, x.name]), i.parent)), field('VLAN 編號', input('vl', i.vlan || '', { type: 'number', min: 1, max: 4094, required: true }))),
    field('IPv4', m), st, h('details', {}, h('summary', {}, 'IPv6 與 MTU'), h('div', { class: 'stack', style: 'margin-top:10px' }, field('IPv6', n), s6, field('MTU', input('mt', i.mtu || '', { type: 'number', min: 1280, max: 9216, placeholder: '1500' }), '巨型框架填 9000，交換器和對方也要支援'), field('靜態路由', h('textarea', { name: 'ro', rows: 2, placeholder: '10.8.0.0/16 192.168.1.2' }, (i.routes || []).map(r => r.to + ' ' + r.via).join('\n')), '一行一條：目的網段，空一格，再填下一站的 IP'))),
    i.kind === 'port' && check('wo', '網路喚醒（Wake-on-LAN）：關機後可以從區域網路開機。主機板也要在 BIOS 開啟', i.wol),
    !c.ifs.some(x => x.members?.includes(i.name)) && check('sh', '讓虛擬機共用這個網路，從路由器取得自己的 IP（橋接）', i.share)],
  { ok: '下一步', onok: f => { const r = { ...i, mode: m.value, addr: st.hidden ? '' : f.ad.value.trim(), gateway: st.hidden ? '' : f.gw.value.trim(), mode6: n.value, addr6: s6.hidden ? '' : f.a6.value.trim(), gate6: s6.hidden ? '' : f.g6.value.trim(), mtu: +f.mt.value || 0, wol: !!f.elements.namedItem('wo')?.checked, share: !!f.elements.namedItem('sh')?.checked, routes: f.ro.value.split('\n').map(l => l.trim().split(/\s+/)).filter(l => l[0]).map(([to, via]) => ({ to, via: via || '' })) };
    if (i.kind === 'bond') { r.members = [...f.querySelectorAll('[name=mb]:checked')].map(x => x.value); r.bond = f.bo.value; if (r.members.length < 2) throw new Error('至少要選兩個網路埠'); for (const x of c.ifs) if (r.members.includes(x.name)) { x.mode = x.mode6 = 'off'; x.addr = x.gateway = x.addr6 = x.gate6 = ''; } }
    if (i.kind === 'vlan') { r.parent = f.pa.value; r.vlan = +f.vl.value; r.name = r.parent.slice(0, 10) + '.' + r.vlan; }
    if (r.mode === 'static' && !r.addr.includes('/')) throw new Error('IP 後面要加網段長度，例如 /24');
    return r; } });
}
// The page keeps asking at the old and the new address until one answers.
async function confirmNet(c) {
  const fixed = c.ifs.filter(i => i.mode === 'static' && i.addr).map(i => i.addr.split('/')[0]), end = Date.now() + 110e3;
  await new Promise(r => setTimeout(r, 5000));
  while (Date.now() < end) {
    try {
      const r = await api('network');
      if (!r.trial) return;
      await dialog('保留新的網路設定？', h('p', {}, '這個網頁還連得上 NAS。沒有按保留的話，會自動改回原本的設定。'), { ok: '保留新設定', cancel: '稍後', onok: async () => { await api('network/keep', {}); toast('網路設定已保留'); document.dispatchEvent(new Event('job-done')); } });
      return;
    } catch {}
    if (fixed.length && !fixed.includes(location.hostname) && /^[\d.]+$/.test(location.hostname)) {
      const to = 'https://' + fixed[0] + ':' + location.port + '/';
      await dialog('NAS 換了 IP', [h('p', {}, '請開啟新的位址，登入後到「設定」的「網路」按「保留新設定」。'), h('a', { href: to }, to)]);
      return;
    }
    await new Promise(r => setTimeout(r, 3000));
  }
}

export function time(b) {
  live(b, async () => ({ t: await api('time'), z: await api('time/zones') }), ({ t, z }, again) => {
    const f = h('form', { class: 'stack', onsubmit: e => e.preventDefault() }, field('時區', select('zo', z.map(x => [x, x.replace(/_/g, ' ')]), t.zone)), check('ntp', '自動校正時間', t.ntp, { onchange: () => sync() }), field('時間伺服器（選填，用逗號分開）', input('sv', t.servers.join(', '), { placeholder: 'time.google.com, tock.stdtime.gov.tw' })), field('手動設定時間', input('se', '', { type: 'datetime-local' })));
    const sync = () => { f.se.closest('label, div').hidden = f.ntp.checked; }; sync();
    return [head('時間', tag(!t.ntp ? '手動' : t.synced ? '已校正' : '尚未校正', !t.ntp ? '' : t.synced ? 'ok' : 'warn')), h('p', {}, 'NAS 的時間是 ', h('b', { class: 'num' }, t.now.replace('T', ' ')), '。'), f,
      h('div', {}, btn('儲存', async () => { await api('time', { zone: f.zo.value, ntp: f.ntp.checked, servers: f.sv.value.split(/[\s,，、]+/).filter(Boolean), set: f.ntp.checked ? '' : f.se.value }); toast('已儲存'); again(); }, 'main')),
      h('p', { class: 'small dim' }, '改時間不會影響檔案上鎖的期限。排程會照新的時區執行。')];
  });
}

export function ddns(b) {
  live(b, () => api('ddns'), ({ list, kinds, ips, multi }, again) => {
    const ports = [...new Set(ips.map(i => i.if))], open = ips.filter(i => i.public);
    const froms = x => {
      const l = [['', '自動（建議）'], ...ports.map(p => ['if:' + p, '網卡 ' + p + '：' + (open.filter(i => i.if === p).map(i => i.ip).join('、') || '沒有公開 IP')]), ...(open.length > 1 ? open.map(i => ['ip:' + i.ip, '固定用 ' + i.ip]) : []), ['web', '向外查詢（NAS 在路由器後面時）']];
      return !x || l.some(([v]) => v === x) ? l : [...l, [x, x.slice(3) + '（目前不在）']];
    };
    const name = id => kinds.find(k => k.id === id)?.name;
    const edit = (x = { provider: 'cloudflare', host: '', user: '', v4: true }) => {
      const p = select('pr', kinds.map(k => [k.id, k.name]), x.provider, { onchange: () => sync() }), us = input('us', x.user), se = input('se', '', { type: 'password', autocomplete: 'off', placeholder: x.id ? '不改請留空' : '' }), ur = input('ur', x.url, { placeholder: 'https://…' }), hint = h('p', { class: 'small dim' });
      const U = field('帳號', us), S = field('密碼', se), R = field('更新網址', ur), sync = () => { const k = kinds.find(k => k.id === p.value); U.hidden = !k.user; S.querySelector('.lab, span').textContent = k.secret; if (k.user) U.querySelector('.lab, span').textContent = k.user; R.hidden = !['custom', 'dyndns2'].includes(k.id); hint.textContent = [k.hint, open.length > 1 && !multi.includes(k.id) && '這個服務一個名稱只能有一個 IP，會用其中一個，也可以在下面指定'].filter(Boolean).join('。'); }; sync();
      return dialog(x.id ? '編輯 DDNS' : '新增 DDNS', [field('服務', p), hint, field('主機名稱', input('ho', x.host, { required: true, autocapitalize: 'off', placeholder: 'nas.example.com' })), U, S, R, h('div', {}, field('使用哪個 IP', select('fr', froms(x.from), x.from || ''), '自動：網卡上所有的公開 IP，跳過內網 IP。都沒有時向外查詢'), check('v4', '更新 IPv4（A 記錄）', x.v4), check('v6', '更新 IPv6（AAAA 記錄）', x.v6), check('on', '啟用', !x.off))], { ok: '儲存', onok: f => api('ddns', { id: x.id || '', provider: p.value, host: f.ho.value.trim(), user: us.value.trim(), secret: se.value, url: ur.value.trim(), v4: f.v4.checked, v6: f.v6.checked, off: !f.on.checked, from: f.fr.value }) }).then(r => r && setTimeout(again, 4000)).then(again);
    };
    return [head('DDNS', btn('新增', () => edit(), 'main')), h('p', { class: 'small' }, '對外 IP 改變時，自動把網域名稱指到新的 IP。每 5 分鐘檢查一次。' + (open.length ? '網卡上的公開 IP：' + open.map(i => i.ip + '（' + i.if + '）').join('、') + '。' : '')),
      list.length ? table(['主機名稱', '狀態', ''], list.map(x => tr([h('b', { class: 'break' }, x.host), h('div', { class: 'small dim' }, name(x.provider))], [x.off ? tag('已停用') : x.error ? tag('失敗', 'bad') : x.last4 || x.last6 ? tag('正常', 'ok') : tag('更新中', 'warn'), h('div', { class: 'small break num' }, x.error || [x.last4, x.last6].filter(Boolean).join(',').split(',').join('、')), when(x.at) && h('div', { class: 'small dim' }, when(x.at))], { act: [btn('編輯', () => edit(x), 'sm'), ' ', btn('刪除', () => confirmBox('刪除 ' + x.host + '？', '之後不會再更新這個名稱。', '刪除', () => del('ddns/' + x.id)).then(again), 'sm bad')] }))) : empty('還沒有 DDNS。')];
  });
}

const common = { cloudflare: 'Cloudflare', duckdns: 'DuckDNS', alidns: '阿里雲', tencentcloud: '騰訊雲 DNSPod', route53: 'AWS Route 53', gcloud: 'Google Cloud', azuredns: 'Azure', godaddy: 'GoDaddy', namecheap: 'Namecheap', porkbun: 'Porkbun', gandiv5: 'Gandi', ovh: 'OVH', digitalocean: 'DigitalOcean', hetzner: 'Hetzner', linode: 'Linode', vultr: 'Vultr', dynu: 'Dynu', desec: 'deSEC', huaweicloud: '華為雲' };
const cas = [['letsencrypt', "Let's Encrypt（免費）"], ['zerossl', 'ZeroSSL（要填 EAB）'], ['googletrust', 'Google Trust Services（要填 EAB）'], ['letsencrypt-staging', "Let's Encrypt 測試用（瀏覽器不信任）"], ['', '其他（自己填網址）']];
export function certs(b) {
  live(b, () => api('certs'), (l, again) => {
    const edit = async x => {
      const isNew = !x; x ||= { domains: [], email: '', server: 'letsencrypt', method: 'dns', provider: 'cloudflare' };
      const list = await api('certs/dns'), first = Object.keys(common).filter(k => list.includes(k)), known = cas.some(c => c[0] === x.server);
      const env = h('div', { class: 'stack' }), pr = select('pr', [...first, ...list.filter(k => !first.includes(k))].map(k => [k, common[k] || k]), x.provider || 'cloudflare', { onchange: () => load() });
      const load = async () => { env.replaceChildren(...(await api('certs/dns?code=' + pr.value)).map(k => field(k.key, input('env:' + k.key, '', { type: 'password', autocomplete: 'off', placeholder: isNew ? '' : '不改請留空' }), k.text))); };
      const D = h('div', { class: 'stack' }, field('DNS 服務商', pr), h('p', { class: 'small dim' }, '填服務商給的金鑰。有好幾種登入方式時，只要填其中一種。'), env), H = h('p', { class: 'small' }, '網域要先指到你家的對外 IP，路由器也要把 80 埠轉到這台 NAS。每次更新憑證時都會用到。');
      const me = select('me', [['dns', 'DNS 驗證（不用開放連接埠，可用 *.網域）'], ['http', 'HTTP 驗證（要開放 80 埠）']], x.method, { onchange: () => sync() }), ca = select('ca', cas, known ? x.server : '', { onchange: () => sync() }), other = field('憑證機構網址', input('cu', known ? '' : x.server, { placeholder: 'https://…/directory' })), eab = h('div', { class: 'grid2' }, field('EAB KID', input('ek', x.eabKid)), field('EAB HMAC', input('eh', '', { type: 'password', autocomplete: 'off' })));
      const sync = () => { D.hidden = me.value !== 'dns'; H.hidden = !D.hidden; other.hidden = !!ca.value; eab.hidden = ca.value.startsWith('letsencrypt'); }; sync(); load().catch(e => toast(e.message, true));
      return dialog(isNew ? '申請免費憑證' : '更改憑證', [field('網域名稱，用逗號分開', input('do', x.domains.join(', '), { required: true, autocapitalize: 'off', placeholder: 'nas.example.com, *.nas.example.com' })), field('電子郵件', input('em', x.email, { type: 'email', required: true })), field('憑證機構', ca), other, eab, field('驗證方式', me), D, H, h('p', { class: 'small dim' }, '按下申請表示你同意憑證機構的服務條款。之後會自動更新。')], { wide: true, ok: '申請', onok: f => job(api('certs', { id: x.id || '', domains: f.do.value.split(/[\s,，、]+/).filter(Boolean), email: f.em.value.trim(), server: ca.value || f.cu.value.trim(), eabKid: eab.hidden ? '' : f.ek.value.trim(), eabHmac: eab.hidden ? '' : f.eh.value.trim(), method: me.value, provider: pr.value, env: Object.fromEntries([...env.querySelectorAll('input')].filter(i => i.value || !isNew).map(i => [i.name.slice(4), i.value])) })) });
    };
    const up = () => dialog('上傳憑證', [field('憑證（PEM）', h('textarea', { name: 'c', required: true, spellcheck: 'false', placeholder: '-----BEGIN CERTIFICATE-----' })), field('私密金鑰（PEM）', h('textarea', { name: 'k', required: true, spellcheck: 'false', placeholder: '-----BEGIN PRIVATE KEY-----' })), field('中繼憑證（選填）', h('textarea', { name: 'i', spellcheck: 'false' }))], { wide: true, ok: '上傳', onok: f => api('certs/upload', { cert: f.c.value, key: f.k.value, chain: f.i.value }) }).then(again);
    const kind = { acme: '自動申請', upload: '上傳', self: '自簽' };
    return [head('憑證', btn('申請免費憑證', () => edit().then(again), 'main'), btn('上傳', up)), h('p', { class: 'small' }, '有受信任的憑證時，用網域名稱連線就不會再看到警告。預設憑證用在網頁、FTP 和 S3。'),
      l.map(x => { const days = Math.floor((new Date(x.until) - Date.now()) / 864e5); return h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', { class: 'break' }, (x.ready ? x.names : x.domains)?.join('、') || '自簽憑證'), h('span', {}, x.default && tag('預設', 'ok'), ' ', tag(kind[x.kind]))),
        x.ready ? h('div', { class: 'small' }, (x.issuer ? x.issuer + '，' : '') + (days < 0 ? '已經過期' : '還有 ' + days + ' 天到期') + (x.kind === 'acme' ? '，會自動更新' : '')) : h('div', { class: 'small' }, tag('還沒有憑證', 'warn')), x.error && h('p', { class: 'note bad break' }, x.error),
        x.id && h('div', { class: 'row' }, !x.default && x.ready && btn('設為預設', async () => { await api('certs/default', { id: x.id }); toast('已更改'); again(); }, 'sm'), x.kind === 'acme' && btn('更改', () => edit(x).then(again), 'sm'), x.kind === 'acme' && x.ready && btn('立即更新', () => job(api('certs/' + x.id + '/renew', {})), 'sm'), x.default ? btn('改用自簽憑證', () => confirmBox('改用自簽憑證？', '瀏覽器會再次出現警告。', '更改', () => api('certs/default', { id: '' })).then(again), 'sm') : btn('刪除', () => confirmBox('刪除這張憑證？', '刪除後不會再自動更新。', '刪除', () => del('certs/' + x.id)).then(again), 'sm bad'))); })];
  });
}

export function domain(b) {
  live(b, async () => ({ d: await api('domain'), u: await api('users') }), ({ d, u }, again) => {
    if (d.kind) {
      const n = u.filter(x => x.from && !x.gone).length;
      return [head('網域', tag(d.error ? '同步有問題' : '已加入', d.error ? 'warn' : 'ok')), h('div', { class: 'card' }, h('h3', { class: 'break' }, d.kind === 'ad' ? d.realm : d.uri), h('div', { class: 'small' }, (d.kind === 'ad' ? 'Active Directory（' + d.short + '）' : 'LDAP，' + d.base) + (d.group ? '，只有群組 ' + d.group : '') + '，' + n + ' 個帳號'), d.kind === 'ad' && h('p', { class: 'small dim' }, '從已加入網域的電腦，用 NAS 自己的帳號連線時，帳號前面要加上 NAS 名稱，例如 NAS\\bob。'), when(d.synced) && h('div', { class: 'small dim' }, '上次同步：' + when(d.synced) + '。每 15 分鐘同步一次'),
        d.error && h('p', { class: 'note bad break' }, d.error), d.skipped?.length > 0 && h('details', {}, h('summary', {}, d.skipped.length + ' 個帳號或群組沒有加入'), h('p', { class: 'small' }, '名稱和 NAS 原有的帳號相同，或有不能用的字元。'), h('div', { class: 'small break' }, d.skipped.join('、'))),
        h('div', { class: 'row' }, btn('立即同步', async () => { await api('domain/sync', {}); toast('已同步'); again(); }, 'sm'), btn('離開網域', () => dialog('離開網域', [h('p', {}, '網域帳號會從 NAS 移除，它們的資料夾權限、S3 金鑰和分享連結也會刪除。檔案會保留。'), d.kind === 'ad' && [field('網域管理員帳號（選填）', input('us', '', { autocapitalize: 'off' }), '填了會一併刪除網域裡這台 NAS 的電腦帳號'), field('密碼', input('pw', '', { type: 'password' }))]], { ok: '離開', danger: true, onok: f => api('domain/leave', { user: f.us?.value.trim() || '', pass: f.pw?.value || '' }) }).then(again), 'sm bad')))];
    }
    const ad = () => dialog('加入 Active Directory', [field('網域名稱', input('re', '', { required: true, autocapitalize: 'off', placeholder: 'corp.example.com' })), field('網域控制站的 IP', input('dn', '', { placeholder: '192.168.1.5' }), 'NAS 的 DNS 查得到網域時可以留空'), h('div', { class: 'grid2' }, field('帳號', input('us', '', { required: true, autocapitalize: 'off', placeholder: 'Administrator' }), '要有把電腦加入網域的權限。不會儲存'), field('密碼', input('pw', '', { type: 'password', required: true }))),
      h('details', {}, h('summary', {}, '進階'), h('div', { class: 'stack', style: 'margin-top:10px' }, field('NetBIOS 名稱', input('sh', ''), '留空時用網域名稱的第一段'), field('只加入這個群組的人', input('gr', '')))) ], { ok: '加入', onok: f => job(api('domain/join', { kind: 'ad', realm: f.re.value.trim(), dns: f.dn.value.trim(), user: f.us.value.trim(), pass: f.pw.value, short: f.sh.value.trim(), group: f.gr.value.trim().toLowerCase() })) });
    const ldap = () => dialog('連接 LDAP', [field('伺服器', input('ur', '', { required: true, autocapitalize: 'off', placeholder: 'ldaps://ldap.example.com' }), '一定要加密。ldap:// 會使用 StartTLS'), field('Base DN', input('ba', '', { required: true, autocapitalize: 'off', placeholder: 'dc=example,dc=com' })), field('查詢帳號的 DN（可匿名查詢時留空）', input('bd', '', { autocapitalize: 'off', placeholder: 'cn=reader,dc=example,dc=com' })), field('查詢帳號的密碼', input('bp', '', { type: 'password' })), field('只加入這個群組的人（選填）', input('gr', '')), field('CA 憑證（選填，PEM）', h('textarea', { name: 'ca', spellcheck: 'false' }), '伺服器使用自簽憑證時才要填'),
      h('p', { class: 'note' }, 'LDAP 帳號要先登入這個網頁一次，才能用同一組密碼開啟網路資料夾（SMB）。在 LDAP 改密碼後也要再登入一次。')], { wide: true, ok: '連接', onok: f => job(api('domain/join', { kind: 'ldap', uri: f.ur.value.trim(), base: f.ba.value.trim(), bindDN: f.bd.value.trim(), bindPW: f.bp.value, group: f.gr.value.trim(), ca: f.ca.value.trim() })) });
    return [head('網域'), h('p', {}, '公司已經有網域時，可以直接用網域的帳號和群組登入 NAS，不用另外建立。'), h('div', { class: 'cards' }, h('div', { class: 'card' }, h('h3', {}, 'Active Directory'), h('p', { class: 'small' }, 'Windows Server 或 Samba 的網域。'), h('div', {}, btn('加入', ad, 'main'))), h('div', { class: 'card' }, h('h3', {}, 'LDAP'), h('p', { class: 'small' }, 'OpenLDAP、群暉 Directory Server 等。帳號要有 posixAccount。'), h('div', {}, btn('連接', ldap))))];
  });
}

// ---- machine: what used to need the command line ----
const days = ['日', '一', '二', '三', '四', '五', '六'], two = x => String(x).padStart(2, '0');
const dayText = l => l.length === 7 ? '每天' : '星期' + [...l].sort().map(d => days[d]).join('、');
const acts = { off: '關機', on: '開機', reboot: '重新開機' };
// Dates and times are those of the NAS. They are only written out here, never moved to the time zone of the browser.
const nasTime = (t, o) => new Date(t + 'Z').toLocaleString('zh-TW', { timeZone: 'UTC', month: 'numeric', day: 'numeric', weekday: 'short', ...o }), clock = { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' };
const ruleText = p => (p.date ? nasTime(p.date + 'T00:00', { year: 'numeric' }) : dayText(p.days)) + ' ' + two(p.hour) + ':' + two(p.min);
const over = (p, s) => s === 'wait' ? tag('等工作完成', 'warn') : s === 'done' ? tag('已執行') : s === 'past' && tag(p.act === 'on' ? '時間已過' : '已過期，沒有執行');
// Its own app. It has nothing to do with the restarts after an update.
export function schedule(b) {
  live(b, () => api('system/power'), ({ rules, state, next, now, alarm }, again) => {
    const save = async l => { await api('system/power', { rules: l }); toast('已儲存'); again(); };
    const rule = p => {
      const kind = select('ki', [['week', '每週重複'], ['date', '指定日期，只執行一次']], p?.date ? 'date' : 'week', { onchange: () => sync() });
      const day = input('da', p?.date || '', { type: 'date', min: now.slice(0, 10), max: '9999-12-31' }), W = h('div', {}, h('span', { class: 'lab' }, '日子'), h('div', { class: 'row' }, days.map((d, i) => check('dy', d, p && !p.date ? p.days.includes(i) : true, { value: i })))), D = field('日期', day);
      // A field that nobody sees must not hold up the form.
      const sync = () => { const one = kind.value === 'date'; W.hidden = one; D.hidden = !one; day.disabled = !one; day.required = one; }; sync();
      return dialog(p ? '編輯排程' : '新增排程', [field('動作', select('ac', Object.entries(acts), p?.act || 'off')), field('重複', kind), W, D, field('時間', input('at', p ? two(p.hour) + ':' + two(p.min) : '23:30', { type: 'time', required: true }), '以 NAS 的時間為準，現在是 ' + nasTime(now, clock))],
        { ok: '儲存', onok: f => { const [hour, min] = f.at.value.split(':').map(Number), r = { act: f.ac.value, hour, min, days: [] }; if (kind.value === 'date') r.date = day.value; else r.days = [...f.querySelectorAll('[name=dy]:checked')].map(x => +x.value); return save(p ? rules.map(x => x === p ? r : x) : [...rules, r]); } });
    };
    // What is over goes to the end.
    const list = rules.map((p, i) => [p, state[i]]).sort((a, b) => ['done', 'past'].includes(a[1]) - ['done', 'past'].includes(b[1]));
    return [head('定時開關機', btn('新增', () => rule(), 'main')),
      alarm && h('p', { class: 'note warn break' }, alarm),
      next.length > 0 && h('div', { class: 'card' }, h('h3', {}, '接下來'), next.map(n => h('div', { class: 'num' }, nasTime(n.local, { ...(n.local.slice(0, 4) !== now.slice(0, 4) && { year: 'numeric' }), ...clock }) + '　' + acts[n.act]))),
      rules.length ? h('div', { class: 'stack' }, list.map(([p, s]) => h('div', { class: 'card' }, h('div', { class: 'row between' }, h('span', {}, h('b', {}, acts[p.act]), '　' + ruleText(p) + ' ', over(p, s)), h('div', { class: 'row' }, btn('編輯', () => rule(p), 'sm'), btn('刪除', () => save(rules.filter(x => x !== p)), 'sm bad')))))) : h('p', { class: 'note' }, '還沒有排程。可以設定每天或某幾天自動關機、開機或重新開機，也可以指定某一天只執行一次。'),
      h('p', { class: 'small dim' }, '有工作在執行時，會等它完成才關機或重新開機。指定日期只會執行一次，時間到的時候 NAS 沒有開著，之後不會補做。定時開機需要主機板支援，有些主機板只能設定一天、一個月或一年內的時間，虛擬機裡的 NAS 通常不行。更新後的重新開機在「設定」的「更新」另外設定，互不影響。')];
  });
}

export function machine(b) {
  live(b, () => api('system'), ({ conf, memMB, swap: sw }, again) => {
    const c = { ...conf, docker: conf.docker || [], power: conf.power || [], hosts: conf.hosts || [] };
    const save = async d => { await job(api('system', { ...c, ...d })); again(); };
    const card = (title, now, text, body, read) => h('div', { class: 'card' }, h('h3', {}, title), h('p', { class: 'small dim' }, text), h('div', { class: 'break' }, now), h('div', {}, btn('更改', () => dialog(title, body(), { ok: '儲存', onok: f => save(read(f)) }), 'sm')));
    const swap = async on => { await jobBox(api('system/swap', { on })); again(); };
    const where = { file: '放在系統碟', zram: '壓縮後放在記憶體，因為' + (sw.why || '重新開機後才會改放系統碟') + '。不會自動增加', other: '這台 NAS 原有的' };
    return [head('系統'), h('div', { class: 'cards' },
      h('div', { class: 'card' }, h('h3', {}, 'SWAP'), h('p', { class: 'small dim' }, '記憶體快用完時，把暫時用不到的內容移到系統碟，避免服務被強制結束。至少 10 GB，用量持續偏高時自動增加，最多 ' + bytes(sw.max) + '，不會自動縮小。系統碟至少保留 10 GB 可用。'),
        h('div', { class: 'break' }, sw.size ? [bytes(sw.size) + '，已用 ' + bytes(sw.used), h('div', { class: 'small dim' }, sw.off ? '只用原有的，NAS 不會增加' : where[sw.kind])] : '未啟用'),
        h('div', {}, sw.off || !sw.size ? btn('開啟', () => swap(true), 'sm') : btn('關閉', () => confirmBox('關閉 SWAP？', '記憶體用完時，容器、虛擬機或 NAS 的服務可能會被強制結束。更新 NAS 後也會維持關閉。', '關閉', () => swap(false)), 'sm'))),
      card('硬碟休眠', c.sleep ? '閒置 ' + (c.sleep < 60 ? c.sleep + ' 分鐘' : c.sleep / 60 + ' 小時') + '後停轉' : '不休眠', '傳統硬碟沒有使用時停轉，比較安靜省電。再次使用時要等幾秒。頻繁啟停會增加磨損。',
        () => field('閒置多久後停轉', select('sl', [[0, '不休眠'], [10, '10 分鐘'], [20, '20 分鐘'], [30, '30 分鐘'], [60, '1 小時'], [120, '2 小時'], [180, '3 小時'], [300, '5 小時']].map(x => [String(x[0]), x[1]]), String(c.sleep))), f => ({ sleep: +f.sl.value })),
      card('ZFS 快取', c.arc ? '最多用 ' + c.arc + ' MB 記憶體' : '自動', 'ZFS 用記憶體加快讀取，其他程式需要時會讓出來。跑很多容器或虛擬機時，可以限制用量。這台有 ' + memMB + ' MB。',
        () => field('上限（MB）', input('ar', c.arc || '', { type: 'number', min: 256, placeholder: '自動' }), '留空就是自動'), f => ({ arc: +f.ar.value || 0 })),
      card('代理伺服器', c.proxy ? c.proxy.replace(/\/\/.*@/, '//') : '直接連線', 'NAS 要經過代理伺服器才能上網時使用。更新、Docker 下載和雲端備份都會經過它。更改後 Docker 會重新啟動。',
        () => [field('代理伺服器', input('px', c.proxy, { placeholder: 'http://192.168.1.5:3128', autocapitalize: 'off' }), '留空就直接連線。需要帳號時寫成 http://帳號:密碼@主機:連接埠'), field('不經代理的主機', input('np', c.noProxy, { placeholder: 'example.com, 100.64.0.0/10', autocapitalize: 'off' }), '用逗號分開。區域網路一律直接連線')], f => ({ proxy: f.px.value.trim(), noProxy: f.np.value.trim() })),
      card('Ubuntu 套件來源', c.mirror || 'Ubuntu 官方', '官方來源太慢時，可以換成附近的鏡像站。安全修補一律從官方下載。會先測試，不能用就改回來。',
        () => field('鏡像站網址', input('mi', c.mirror, { type: 'url', placeholder: 'http://tw.archive.ubuntu.com/ubuntu' }), '留空就用官方來源'), f => ({ mirror: f.mi.value.trim() })),
      card('Docker 映像來源', c.docker.join('、') || 'Docker Hub', '從鏡像站下載 Docker Hub 的映像檔。鏡像站沒有時，會改從 Docker Hub 下載。',
        () => field('鏡像站網址', h('textarea', { name: 'dk', rows: 3, placeholder: 'https://mirror.gcr.io', autocapitalize: 'off' }, c.docker.join('\n')), '一行一個。只用你信任的來源'), f => ({ docker: f.dk.value.split(/\s+/).filter(Boolean) })),
      card('主機對照表', c.hosts.length ? h('div', { class: 'num small' }, c.hosts.map(x => h('div', {}, x.ip + '　' + x.names))) : '沒有設定', '沒有 DNS 紀錄的主機，可以在這裡指定名稱對應的 IP。',
        () => field('IP 和名稱', h('textarea', { name: 'ho', rows: 5, placeholder: '192.168.1.20 db.lan', autocapitalize: 'off' }, c.hosts.map(x => x.ip + ' ' + x.names).join('\n')), '一行一台：IP，空一格，再填名稱'), f => ({ hosts: f.ho.value.split('\n').map(l => l.trim()).filter(Boolean).map(l => { const [ip, ...n] = l.split(/\s+/); return { ip, names: n.join(' ') }; }) })),
      card('記錄', [h('div', {}, c.syslog ? '同時送到 ' + c.syslog : '只留在這台 NAS'), h('div', { class: 'small dim' }, c.journal ? '最多保留 ' + c.journal + ' MB' : '保留量自動')], '可以把系統記錄同時送到另一台記錄伺服器（syslog）。',
        () => [field('記錄伺服器', input('sy', c.syslog, { placeholder: 'udp://192.168.1.9:514', autocapitalize: 'off' }), '可以用 udp、tcp 或 tls。留空就不送'), field('最多保留（MB）', input('jo', c.journal || '', { type: 'number', min: 50, placeholder: '自動' }))], f => ({ syslog: f.sy.value.trim(), journal: +f.jo.value || 0 })),
      h('div', { class: 'card' }, h('h3', {}, '診斷報告'), h('p', { class: 'small dim' }, '把硬碟、網路、服務的狀態和系統記錄打包下載，找人協助時使用。不含密碼設定，但會有檔案名稱、IP 和硬碟序號，請只給信任的人。'), h('div', {}, h('a', { class: 'btn sm', href: '/api/system/report', download: '' }, '下載'))))];
  });
}

// ---- care of the volumes ----
const careTag = { ok: ['資料完整', 'ok'], fixed: ['需要留意', 'warn'], bad: ['有資料損壞', 'bad'], skipped: ['沒有完成', 'warn'] };
export function care(b, ctx) {
  const draw = live(b, async () => { const [a, t] = await Promise.all([api('care'), api('health')]); return { ...a, t }; }, ({ conf: c, names, results, t }, again) => {
    const wd = () => days.map((d, i) => [String(i), '星期' + d]), hr = [...Array(24).keys()].map(i => [String(i), two(i) + ':00']);
    return [head('檢查與最佳化', btn('立即檢查全部', () => job(api('care/check', {})), 'main'), btn('立即最佳化', () => job(api('care/tidy', {})))),
      names.length ? h('div', { class: 'cards' }, names.map(n => { const r = results[n] || {}, t = r.running ? ['檢查中', 'warn'] : careTag[r.state] || ['還沒檢查過', '']; return h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', {}, n), tag(...t)),
        !r.running && r.msg && h('p', { class: 'small break' }, r.msg), h('div', { class: 'small dim' }, r.running ? '開始：' + when(r.start) : r.end && when(r.end) ? '上次檢查：' + when(r.end) : ''),
        !r.running && r.files?.length > 0 && h('details', { open: true }, h('summary', {}, '損壞的檔案（' + r.files.length + '）'), h('div', { class: 'small break' }, r.files.map(f => h('div', {}, f)))),
        r.tidied && when(r.tidied) && h('div', { class: 'small dim break' }, '上次最佳化：' + when(r.tidied) + '。' + r.tidyMsg),
        r.running && h('div', {}, btn('停止檢查', async () => { await api('care/stop', { name: n }); toast('正在停止'); again(); }, 'sm'))); })) : empty('還沒有儲存空間。'),
      h('div', { class: 'cards' }, h('div', { class: 'card' }, h('h3', {}, '自動檢查'), h('p', { class: 'small dim' }, '讀出全部資料，核對校驗碼和同位元，能修的自動修復。發現問題會通知你。檢查時仍可使用，只是比較慢，大容量硬碟可能要一天以上。'),
        h('div', {}, c.noCheck ? '已關閉' : (c.every === 1 ? '每個月' : '每 ' + c.every + ' 個月') + '第一個星期' + days[c.checkDow] + ' ' + two(c.checkHour) + ':00')),
      h('div', { class: 'card' }, h('h3', {}, '自動最佳化'), h('p', { class: 'small dim' }, '回收 SSD 的空閒區塊（TRIM）、整理 Btrfs 的空間配置、調整 RAID 快取，並為每顆硬碟做 SMART 快速檢測。不會搬動或改寫你的檔案內容。'), h('div', {}, c.noTidy ? '已關閉' : '每星期' + days[c.tidyDow] + ' ' + two(c.tidyHour) + ':00'))),
      h('div', { class: 'card' }, h('h3', {}, '硬碟風險門檻'), h('p', { class: 'small' }, '變更硬碟或模式會大量讀寫，體質不好的硬碟容易在這時故障。所以變更前會重新讀取 SMART 並做快速檢測，達到門檻就不能開始。'),
        h('ul', { class: 'small' }, ['有讀不出來、無法修正的磁區或讀取錯誤：1 個就不行', '壞磁區在 30 天內還在增加：不行', '已替換的壞磁區：' + t.realloc + ' 個以上不行，少於這個數會警告。新加入的硬碟 1 個都不行', '溫度：' + t.temp + '°C 警告，' + (t.temp + 10) + '°C 不行', 'SSD 壽命：用掉 ' + t.wear + '% 警告，用完就不行'].map(x => h('li', {}, x))),
        h('p', { class: 'small dim' }, '仍有一部分硬碟會毫無預兆地故障，所以變更前一定要有備份。'), h('div', {}, btn('更改門檻', () => dialog('硬碟風險門檻', [field('已替換的壞磁區達到幾個就不准變更', input('re', t.realloc, { type: 'number', min: 1, max: 1000, required: true })), field('溫度警告（°C）', input('te', t.temp, { type: 'number', min: 40, max: 70, required: true })), field('SSD 壽命警告（%）', input('we', t.wear, { type: 'number', min: 50, max: 100, required: true }))], { ok: '儲存', onok: f => api('health', { realloc: +f.re.value, temp: +f.te.value, wear: +f.we.value }) }).then(again), 'sm'))),
      h('div', {}, btn('更改時間', () => dialog('自動檢查與最佳化', [check('ck', '自動檢查（建議開啟）', !c.noCheck), h('div', { class: 'grid2' }, field('多久一次', select('ev', [['1', '每個月'], ['2', '每 2 個月'], ['3', '每 3 個月'], ['6', '每 6 個月']], String(c.every))), field('當月第一個', select('cd', wd(), String(c.checkDow))), field('時間', select('ch', hr, String(c.checkHour)))),
        check('td', '自動最佳化（建議開啟）', !c.noTidy), h('div', { class: 'grid2' }, field('每週', select('tw', wd(), String(c.tidyDow))), field('時間', select('th', hr, String(c.tidyHour))))],
        { ok: '儲存', onok: f => api('care', { noCheck: !f.ck.checked, every: +f.ev.value, checkDow: +f.cd.value, checkHour: +f.ch.value, noTidy: !f.td.checked, tidyDow: +f.tw.value, tidyHour: +f.th.value }) }).then(again)))];
  });
  ctx.every(5000, draw);
}

// ---- replacing broken hardware ----
export function recovery(b) {
  live(b, async () => { const [r, v] = await Promise.all([api('recovery'), api('volumes')]); return { ...r, any: v.length }; }, (r, again) => {
    const vols = r.volumes || [], sh = r.shares || [];
    const make = () => dialog(r.on ? '建立新的復原金鑰' : '建立復原金鑰', [h('p', {}, '金鑰只會顯示這一次，NAS 不會保留。請存在 NAS 以外的地方，例如隨身碟或印出來。拿到金鑰和硬碟的人，就能讀取你的資料。'),
      r.on && h('p', { class: 'note' }, '建立後，舊的金鑰就會失效。'), r.on && sh.some(x => x.kept) && field('目前的復原金鑰（選填）', input('old', '', { autocomplete: 'off', autocapitalize: 'characters', spellcheck: 'false' }), '不填的話，要重新輸入每個加密資料夾的密碼'),
      field('你的登入密碼', input('pw', '', { type: 'password', required: true, autocomplete: 'current-password' }))], { ok: '建立', onok: async f => { const { key } = await api('recovery', { password: f.pw.value, old: f.old?.value || '' }); setTimeout(() => show(key)); } }).then(again);
    const show = key => {
      const text = 'NAS 復原金鑰\r\n\r\n' + key + '\r\n\r\n建立時間：' + new Date().toLocaleString() + '\r\nNAS：' + location.hostname + '\r\n\r\n主機或系統硬碟壞掉時，把資料硬碟接到新的 NAS，到「儲存空間」選「整台接回」，輸入這把金鑰。\r\n請存在 NAS 以外的地方，不要給別人。\r\n';
      return dialog('請存好這把金鑰', [h('p', { class: 'note bad' }, '關閉後就看不到了。'), h('p', { class: 'num break', style: 'font-size:1.15em;user-select:all' }, key), h('div', {}, h('a', { class: 'btn', href: URL.createObjectURL(new Blob(['\ufeff' + text], { type: 'text/plain' })), download: 'nas-recovery-key.txt' }, '下載成檔案')), check('ok', '我已經存在 NAS 以外的地方', false, { required: true })], { ok: '完成', onok: async () => {} });
    };
    const pass = (x, change) => dialog(change ? '更改「' + x.name + '」的加密密碼' : '把「' + x.name + '」納入復原金鑰', [field('目前的加密密碼', input('o', '', { type: 'password', required: true, autocomplete: 'off' })), change && field('新的加密密碼', input('n', '', { type: 'password', required: true, minlength: 8, autocomplete: 'new-password' }))], { ok: '儲存', onok: f => api('shares/' + encodeURIComponent(x.name) + '/passphrase', { old: f.o.value, new: change ? f.n.value : '' }) }).then(again);
    return [head('更換硬體', btn(r.on ? '建立新的復原金鑰' : '建立復原金鑰', make, r.on ? '' : 'main')),
      h('p', {}, '主機板、系統硬碟或整台主機壞掉時，把資料硬碟接到新的 NAS 就能接回。資料沒有綁定這台主機，加密資料夾用原本的密碼就能解鎖。'),
      vols.some(x => x.system) && h('p', { class: 'note warn' }, vols.filter(x => x.system).map(x => x.name).join('、') + ' 和系統放在同一組硬碟，系統硬碟全部壞掉時會一起消失，不能用這個方法接回。' + (vols.every(x => x.system) ? '帳號和設定的備份也只存在那裡，請另外備份重要資料。' : '')),
      !r.on && h('p', { class: 'note' }, '還沒有復原金鑰。現在換主機的話，檔案可以接回，但帳號、權限和設定要重新設定。忘記加密密碼時，加密資料夾也救不回來。'),
      h('div', { class: 'cards' },
        h('div', { class: 'card' }, h('div', { class: 'row between' }, h('h3', {}, '復原金鑰'), tag(r.on ? '已建立' : '還沒建立', r.on ? 'ok' : 'warn')), h('p', { class: 'small' }, '帳號、權限、設定、憑證和加密資料夾的密碼，會加密後存在每個儲存空間裡，只有復原金鑰能解開。'), r.on && h('div', { class: 'small dim' }, '建立時間：' + when(r.made)),
          r.on && vols.map(x => h('div', { class: 'small' }, x.name + '：' + (when(x.at) ? '設定備份於 ' + when(x.at) : '還沒備份'))), r.on && !vols.length && h('div', { class: 'small' }, '建立儲存空間後，會自動開始備份設定。')),
        sh.length > 0 && h('div', { class: 'card' }, h('h3', {}, '加密資料夾'), sh.map(x => h('div', { class: 'row between' }, h('span', { class: 'break' }, x.name + ' ', r.on && tag(x.kept ? '復原金鑰可解鎖' : '只能用密碼解鎖', x.kept ? 'ok' : 'warn')), h('div', { class: 'row' }, r.on && !x.kept && btn('納入', () => pass(x, false), 'sm'), btn('更改密碼', () => pass(x, true), 'sm'))))),
        h('div', { class: 'card' }, h('h3', {}, '壞掉的是什麼？'), h('ul', { class: 'small' }, ['資料硬碟：換上新的，到「儲存空間」修復。加密的儲存空間也一樣，不用密碼。', '其中一顆系統硬碟（鏡像）：到「儲存空間」下方的「系統硬碟」更換。放在系統碟上的資料會一起複製過去。', '主機板、電源、記憶體或網路卡：換好後直接開機，不用重新安裝。', '系統硬碟全部壞掉，或換整台主機：在新硬碟安裝 NAS，接上所有資料硬碟，再到「儲存空間」選「整台接回」。放在系統碟上的資料無法這樣接回。'].map(x => h('li', {}, x))), h('p', { class: 'small dim' }, '換硬體不會縮短檔案上鎖的期限。硬碟同時壞掉的數量超過 RAID 能承受的範圍時，只能從備份還原。')))];
  });
}
