// Settings of the machine: network, time, dynamic DNS and certificates.
import { h, api, del, btn, input, select, field, check, dialog, confirmBox, toast, job, when } from './core.js';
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
    field('IPv4', m), st, h('details', {}, h('summary', {}, 'IPv6 與 MTU'), h('div', { class: 'stack', style: 'margin-top:10px' }, field('IPv6', n), s6, field('MTU', input('mt', i.mtu || '', { type: 'number', min: 1280, max: 9216, placeholder: '1500' }), '巨型框架填 9000，交換器和對方也要支援'))),
    !c.ifs.some(x => x.members?.includes(i.name)) && check('sh', '讓虛擬機共用這個網路，從路由器取得自己的 IP（橋接）', i.share)],
  { ok: '下一步', onok: f => { const r = { ...i, mode: m.value, addr: st.hidden ? '' : f.ad.value.trim(), gateway: st.hidden ? '' : f.gw.value.trim(), mode6: n.value, addr6: s6.hidden ? '' : f.a6.value.trim(), gate6: s6.hidden ? '' : f.g6.value.trim(), mtu: +f.mt.value || 0, share: !!f.sh?.checked };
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
  live(b, () => api('ddns'), ({ list, kinds }, again) => {
    const name = id => kinds.find(k => k.id === id)?.name;
    const edit = (x = { provider: 'cloudflare', host: '', user: '', v4: true }) => {
      const p = select('pr', kinds.map(k => [k.id, k.name]), x.provider, { onchange: () => sync() }), us = input('us', x.user), se = input('se', '', { type: 'password', autocomplete: 'off', placeholder: x.id ? '不改請留空' : '' }), ur = input('ur', x.url, { placeholder: 'https://…' }), hint = h('p', { class: 'small dim' });
      const U = field('帳號', us), S = field('密碼', se), R = field('更新網址', ur), sync = () => { const k = kinds.find(k => k.id === p.value); U.hidden = !k.user; S.querySelector('.lab, span').textContent = k.secret; if (k.user) U.querySelector('.lab, span').textContent = k.user; R.hidden = !['custom', 'dyndns2'].includes(k.id); hint.textContent = k.hint; }; sync();
      return dialog(x.id ? '編輯 DDNS' : '新增 DDNS', [field('服務', p), hint, field('主機名稱', input('ho', x.host, { required: true, autocapitalize: 'off', placeholder: 'nas.example.com' })), U, S, R, h('div', {}, check('v4', '更新 IPv4（A 記錄）', x.v4), check('v6', '更新 IPv6（AAAA 記錄）', x.v6), check('on', '啟用', !x.off))], { ok: '儲存', onok: f => api('ddns', { id: x.id || '', provider: p.value, host: f.ho.value.trim(), user: us.value.trim(), secret: se.value, url: ur.value.trim(), v4: f.v4.checked, v6: f.v6.checked, off: !f.on.checked }) }).then(r => r && setTimeout(again, 4000)).then(again);
    };
    return [head('DDNS', btn('新增', () => edit(), 'main')), h('p', { class: 'small' }, '家裡的對外 IP 改變時，自動把網域名稱指到新的 IP。每 5 分鐘檢查一次。'),
      list.length ? table(['主機名稱', '狀態', ''], list.map(x => tr([h('b', { class: 'break' }, x.host), h('div', { class: 'small dim' }, name(x.provider))], [x.off ? tag('已停用') : x.error ? tag('失敗', 'bad') : x.last4 || x.last6 ? tag('正常', 'ok') : tag('更新中', 'warn'), h('div', { class: 'small break num' }, x.error || [x.last4, x.last6].filter(Boolean).join('、')), when(x.at) && h('div', { class: 'small dim' }, when(x.at))], { act: [btn('編輯', () => edit(x), 'sm'), ' ', btn('刪除', () => confirmBox('刪除 ' + x.host + '？', '之後不會再更新這個名稱。', '刪除', () => del('ddns/' + x.id)).then(again), 'sm bad')] }))) : empty('還沒有 DDNS。')];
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
      return [head('網域', tag(d.error ? '同步有問題' : '已加入', d.error ? 'warn' : 'ok')), h('div', { class: 'card' }, h('h3', { class: 'break' }, d.kind === 'ad' ? d.realm : d.uri), h('div', { class: 'small' }, (d.kind === 'ad' ? 'Active Directory（' + d.short + '）' : 'LDAP，' + d.base) + (d.group ? '，只有群組 ' + d.group : '') + '，' + n + ' 個帳號'), when(d.synced) && h('div', { class: 'small dim' }, '上次同步：' + when(d.synced) + '。每 15 分鐘同步一次'),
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
