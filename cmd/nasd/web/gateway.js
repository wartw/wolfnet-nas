// The firewall, blocked addresses, the reverse proxy and port forwarding.
import { h, api, del, btn, input, select, field, check, dialog, confirmBox, toast, when } from './core.js';
import { live, head, table, tr, tag, empty } from './views.js';

const words = s => s.split(/[\s,，、]+/).filter(Boolean);
const codes = 'TW HK MO CN JP KR SG MY TH VN PH ID US CA GB DE FR NL RU UA IN AU AD AE AF AG AI AL AM AO AQ AR AS AT AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BW BY BZ CD CF CG CH CI CK CL CM CO CR CU CV CW CY CZ DJ DK DM DO DZ EC EE EG ER ES ET FI FJ FK FM FO GA GD GE GF GG GH GI GL GM GN GP GQ GR GT GU GW GY HN HR HT HU IE IL IM IQ IR IS IT JE JM JO KE KG KH KI KM KN KP KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MP MQ MR MS MT MU MV MW MX MZ NA NC NE NF NG NI NO NP NR NU NZ OM PA PE PF PG PK PL PM PR PS PT PW PY QA RE RO RS RW SA SB SC SD SE SI SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TG TJ TK TL TM TN TO TR TT TV TZ UG UY UZ VA VC VE VG VI VU WF WS XK YE YT ZA ZM ZW'.split(' ');
const dn = new Intl.DisplayNames(['zh-Hant'], { type: 'region' }), country = c => { try { return dn.of(c); } catch { return c; } };
const lan = ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', 'fc00::/7', 'fe80::/10'];
const isLan = l => l.length === lan.length && lan.every(x => l.includes(x));

const isTail = ip => /^100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\.|^fd7a:115c:a1e0:/.test(ip);

const onlyName = '只允許這些 IP';
// The other rules stay in the list, switched off, so that this can be undone.
export const lockTo = (conf, ips) => ({ ...conf, on: true, deny: true, ping: false, rules: [{ off: false, name: onlyName, allow: true, services: [], src: ips, countries: [], proto: 'tcp', ports: '', if: '' },
  ...(conf.rules || []).filter(r => r.name !== onlyName).map(r => ({ ...r, off: true }))] });

export function firewall(b) {
  live(b, () => api('firewall'), ({ conf, services, ifs, you, tail, autoBlock, blocks }, again) => {
    conf.rules ||= [];
    const svc = id => services.find(s => s.id === id)?.name || id;
    const save = async c => { await api('firewall', c); toast('防火牆已更新'); };
    const change = fn => { const c = structuredClone(conf); fn(c); return save(c).then(again); };
    const where = r => [r.src?.length ? (isLan(r.src) ? '區域網路' : r.src.join('、')) : '', ...(r.countries || []).map(country), ].filter(Boolean).join('、') || '任何來源';
    const what = r => [...(r.services || []).map(svc), r.ports && (r.proto === 'both' ? 'TCP＋UDP' : r.proto.toUpperCase()) + ' ' + r.ports].filter(Boolean).join('、') || '所有服務';
    const edit = i => ruleDialog(i < 0 ? { name: '', allow: true, services: [], src: lan, countries: [], proto: 'tcp', ports: '' } : conf.rules[i], services, ifs, r => { const c = structuredClone(conf); if (i < 0) c.rules.push(r); else c.rules[i] = r; return save(c); }).then(again);
    const me = you.split('%')[0];
    const only = () => dialog('封鎖全部，只允許我', [h('p', {}, '只有下面的 IP 連得到 NAS，其他連線全部封鎖，包含區域網路、Docker 應用和 ping。已經連上的裝置，中斷後才連不回來。'),
      field('允許的 IP 或網段', input('ip', me, { required: true }), '已填入你現在的 IP。要加其他電腦，用逗號分開'),
      tail && h('p', { class: 'small' }, isTail(me) ? '你現在經由 Tailscale 連線，上面填的是你在 Tailscale 裡的 IP。Tailscale 本來就不會被擋，所以請改填家裡網段，例如 192.168.1.0/24，否則家裡的電腦會連不進來。' : '從 Tailscale 連進來的裝置不受影響，在外面仍然連得回來。'),
      h('p', { class: 'small dim' }, '如果你的 IP 會變動，換了之後就連不上，要到 NAS 的螢幕關閉防火牆。' + (conf.rules.length ? '原本的規則會停用，不會刪除。' : ''))],
    { ok: '封鎖全部', danger: true, onok: f => save(lockTo(conf, words(f.ip.value))) }).then(again);
    const start = () => dialog('開啟防火牆', [h('p', {}, '還沒有規則，先選一種開始。之後都可以改。'),
      ...[['lan', '只允許區域網路（建議）', '區域網路的設備可以使用所有服務，網際網路連不進來。用路由器轉埠或 DDNS 的服務要另外加規則。'], ['open', '全部允許，只擋我指定的', '先不擋任何連線，再加規則封鎖特定的 IP 或國家。']].map(([v, t, s], n) => h('label', { class: 'c pick' }, h('input', { type: 'radio', name: 'k', value: v, checked: !n }), h('span', {}, h('b', {}, t), h('div', { class: 'small dim' }, s))))],
    { ok: '開啟', onok: f => save(f.k.value === 'lan' ? { on: true, deny: true, ping: true, rules: [{ name: '區域網路', allow: true, services: [], src: lan, countries: [], proto: 'tcp', ports: '' }] } : { on: true, deny: false, ping: true, rules: [] }) }).then(again);
    const move = (i, d) => change(c => { const [x] = c.rules.splice(i, 1); c.rules.splice(i + d, 0, x); });
    return [head('防火牆', conf.on ? btn('新增規則', () => edit(-1), 'main') : null, btn('只允許我的 IP', only), btn(conf.on ? '關閉防火牆' : '開啟防火牆', () => conf.on ? confirmBox('關閉防火牆？', '規則會保留，但不再擋任何連線。', '關閉', () => save({ ...conf, on: false })).then(again) : conf.rules.length ? change(c => { c.on = true; }) : start(), conf.on ? '' : 'main')),
      h('p', { class: 'small' }, '由上往下比對，第一條符合的規則決定允許或封鎖。Docker 容器開放的連接埠也受這些規則管制。'),
      conf.rules.length ? table(['規則', '來源和服務', ''], conf.rules.map((r, i) => tr([h('b', { class: 'break' }, r.name), h('div', {}, r.off ? tag('已停用') : r.allow ? tag('允許', 'ok') : tag('封鎖', 'bad'))], [h('div', { class: 'break' }, where(r)), h('div', { class: 'small dim break' }, what(r) + (r.if ? '，介面 ' + r.if : ''))], { act: [i > 0 && btn('上移', () => move(i, -1), 'sm'), ' ', btn('編輯', () => edit(i), 'sm'), ' ', btn('刪除', () => confirmBox('刪除規則「' + r.name + '」？', '刪除後立刻生效。', '刪除', () => { const c = structuredClone(conf); c.rules.splice(i, 1); return save(c); }).then(again), 'sm bad')] }))) : conf.on && empty('還沒有規則。'),
      conf.on && h('div', { class: 'card' }, h('div', { class: 'row between' }, h('div', {}, '不符合任何規則的連線：', h('b', {}, conf.deny ? '封鎖' : '允許')), btn(conf.deny ? '改成允許' : '改成封鎖', () => change(c => { c.deny = !c.deny; }), 'sm')), tail && conf.deny && h('div', { class: 'small dim' }, '從 Tailscale 連進來的裝置除外，要擋它們請新增規則，網路介面選 tailscale0。'), h('div', { class: 'row between' }, h('div', {}, '回應 ping：', h('b', {}, conf.ping ? '是' : '否')), btn('更改', () => change(c => { c.ping = !c.ping; }), 'sm'))),
      h('p', { class: 'small dim' }, '你現在的 IP 是 ' + you + '。會把你擋在外面的設定不會套用。真的連不上時，在 NAS 接上螢幕和鍵盤：已鎖定 root 就用畫面上的選單關閉防火牆，沒有鎖定就登入後執行 sudo /opt/nas/bin/nasd firewall-off。'),
      head('自動封鎖', btn(autoBlock.on ? '更改' : '開啟', () => blockDialog(autoBlock).then(again)), autoBlock.on && btn('關閉', async () => { await api('firewall/autoblock', { ...autoBlock, on: false }); toast('自動封鎖已關閉'); again(); })),
      h('p', { class: 'small' }, autoBlock.on ? autoBlock.minutes + ' 分鐘內登入失敗 ' + autoBlock.tries + ' 次的 IP，' + (autoBlock.hours ? '封鎖 ' + autoBlock.hours + ' 小時' : '永久封鎖') + '。包含網頁、SSH、SMB 和 FTP。' + (autoBlock.allow.length ? '不會封鎖：' + autoBlock.allow.join('、') + '。' : '') : '登入失敗太多次的 IP，會被擋掉所有連線。目前沒有開啟，網頁本身仍會在失敗 5 次後暫停該 IP 登入 30 分鐘。'),
      head('封鎖的 IP', btn('封鎖 IP', () => dialog('封鎖 IP', [field('IP', input('ip', '', { required: true, inputmode: 'text', placeholder: '203.0.113.5' })), field('時間', select('hr', [['24', '1 天'], ['168', '1 週'], ['720', '30 天'], ['0', '永久']], '24'))], { ok: '封鎖', danger: true, onok: f => api('firewall/block', { ip: f.ip.value.trim(), hours: +f.hr.value }) }).then(again))),
      blocks.length ? table(['IP', '原因', ''], blocks.map(x => tr(h('b', { class: 'num break' }, x.ip), [x.why, h('div', { class: 'small dim' }, when(x.until) ? '到 ' + when(x.until) : '永久')], { act: btn('解除', async () => { await api('firewall/unblock', { ip: x.ip }); toast('已解除封鎖'); again(); }, 'sm') }))) : empty('目前沒有封鎖任何 IP。')];
  });
}

function blockDialog(a) {
  return dialog('自動封鎖', [h('div', { class: 'grid2' }, field('失敗次數', input('tr', a.tries, { type: 'number', min: 3, max: 1000, required: true })), field('在幾分鐘內', input('mi', a.minutes, { type: 'number', min: 1, max: 1440, required: true }))), field('封鎖幾小時', input('ho', a.hours, { type: 'number', min: 0, max: 87600, required: true }), '0 是永久封鎖'),
    field('永遠不封鎖', input('al', a.allow.join(', '), { placeholder: '192.168.1.0/24' }), 'IP 或網段，用逗號分開。建議填你自己的電腦')],
  { ok: '儲存', onok: f => api('firewall/autoblock', { on: true, tries: +f.tr.value, minutes: +f.mi.value, hours: +f.ho.value, allow: words(f.al.value) }) });
}

function ruleDialog(r, services, ifs, save) {
  const kind = !r.src?.length && !r.countries?.length ? 'any' : r.countries?.length ? 'geo' : isLan(r.src) ? 'lan' : 'ip';
  const ip = field('IP 或網段，用逗號分開', input('ip', kind === 'ip' || kind === 'geo' ? (r.src || []).join(', ') : '', { placeholder: '192.168.1.20, 10.0.0.0/24' }));
  const picked = new Set(r.countries || []), chips = h('div', { class: 'row' }), add = select('cc', [['', '加入國家或地區…'], ...codes.map(c => [c, country(c)])], '', { onchange: () => { if (add.value) picked.add(add.value); add.value = ''; show(); } });
  const show = () => chips.replaceChildren(...[...picked].map(c => btn(country(c) + ' ×', () => { picked.delete(c); show(); }, 'sm'))); show();
  const geo = h('div', { class: 'stack' }, field('國家或地區', add), chips, h('p', { class: 'small dim' }, '依 IP 的登記資料判斷，不會百分之百準確。資料每週更新。'));
  const from = select('fr', [['any', '任何來源'], ['lan', '區域網路'], ['ip', '指定的 IP 或網段'], ['geo', '國家或地區']], kind, { onchange: () => sync() });
  const all = !r.services?.length && !r.ports, to = select('to', [['all', '所有服務'], ['some', '選擇服務或連接埠']], all ? 'all' : 'some', { onchange: () => sync() });
  const some = h('div', { class: 'stack' }, h('div', {}, services.map(s => check('sv', h('span', {}, s.name + ' ', h('small', { class: 'dim num' }, s.ports.map(p => p.split(':')[1]).filter((p, i, l) => l.indexOf(p) === i).map(p => p.replace(/^(\d+)-\1$/, '$1')).join('、'))), r.services?.includes(s.id), { value: s.id }))),
    h('div', { class: 'grid2' }, field('其他連接埠', input('po', r.ports || '', { placeholder: '8080, 9000-9010' })), field('種類', select('pr', [['tcp', 'TCP'], ['udp', 'UDP'], ['both', 'TCP 和 UDP']], r.proto || 'tcp'))));
  const sync = () => { ip.hidden = from.value !== 'ip'; geo.hidden = from.value !== 'geo'; some.hidden = to.value !== 'some'; }; sync();
  return dialog('防火牆規則', [field('名稱', input('na', r.name, { required: true, maxlength: 60 })), field('動作', select('ac', [['1', '允許'], ['', '封鎖']], r.allow ? '1' : '')), field('來源', from), ip, geo, field('服務', to), some,
    h('details', {}, h('summary', {}, '進階'), h('div', { class: 'stack', style: 'margin-top:10px' }, field('網路介面', select('in', [['', '全部'], ...ifs.map(x => [x, x])], r.if || '')))), check('on', '啟用', !r.off)],
  { ok: '儲存', wide: true, onok: f => {
    const q = { off: !f.on.checked, name: f.na.value.trim(), allow: !!f.ac.value, src: { any: [], lan, ip: words(f.ip.value), geo: [] }[from.value], countries: from.value === 'geo' ? [...picked] : [], services: some.hidden ? [] : [...f.querySelectorAll('[name=sv]:checked')].map(x => x.value), ports: some.hidden ? '' : f.po.value.trim(), proto: f.pr.value, if: f.in.value };
    if (from.value === 'ip' && !q.src.length) throw new Error('請填 IP 或網段');
    if (from.value === 'geo' && !q.countries.length) throw new Error('請選擇國家或地區');
    if (!some.hidden && !q.services.length && !q.ports) throw new Error('請選擇服務或填連接埠');
    return save(q); } });
}

// ---- proxy ----

const target = t => t.startsWith('container:') ? '容器 ' + t.slice(10) : t;
export function gateway(b) {
  live(b, () => api('gateway'), ({ conf, errors, certs, targets }, again) => {
    const rules = conf.rules || [], fwds = conf.forwards || [], bad = p => (errors || {})[p];
    const web = rules.length > 0 && [bad('tcp:' + conf.https), conf.http && bad('tcp:' + conf.http)].find(Boolean);
    const port = conf.https === 443 ? '' : ':' + conf.https;
    const fwErr = f => { for (let p = f.from; p <= f.to; p++) { const e = bad('tcp:' + p) || bad('udp:' + p); if (e) return e; } };
    return [head('HTTPS 代理', btn('新增', () => proxyDialog(null, targets).then(again), 'main'), btn('連接埠', () => dialog('代理的連接埠', [h('div', { class: 'grid2' }, field('HTTPS', input('s', conf.https, { type: 'number', min: 1, max: 65535, required: true })), field('HTTP', input('p', conf.http || '', { type: 'number', min: 0, max: 65535 }), '留空就不開')), h('p', { class: 'small dim' }, 'HTTP 只用來轉到 HTTPS，以及 HTTP 方式的憑證驗證。')], { ok: '儲存', onok: f => api('gateway/ports', { https: +f.s.value, http: +f.p.value || 0 }) }).then(again))),
      h('p', { class: 'small' }, '用不同的網域名稱連到 NAS 上的各個服務和 Docker 應用，全部經過同一個 HTTPS 連接埠。要從外面連線時，路由器只要把 ' + conf.https + ' 埠轉到這台 NAS。'),
      web && h('p', { class: 'note bad' }, web),
      rules.length ? table(['網域名稱', '連到', ''], rules.map(r => tr([r.host.startsWith('*') ? h('b', { class: 'break' }, r.host) : h('a', { class: 'break', href: 'https://' + r.host + port, target: '_blank', rel: 'noopener' }, r.host), h('div', {}, r.off ? tag('已停用') : certs[r.host] ? tag('憑證有效', 'ok') : tag('沒有適用的憑證', 'warn'))], [h('div', { class: 'break' }, r.self ? 'NAS 網頁' : target(r.to)), h('div', { class: 'small dim num' }, r.scheme.toUpperCase() + ' ' + r.port + (r.allow?.length ? '，限定來源' : ''))], { act: [btn('編輯', () => proxyDialog(r, targets).then(again), 'sm'), ' ', btn('刪除', () => confirmBox('刪除 ' + r.host + '？', '之後不能再用這個名稱連線，服務本身不受影響。', '刪除', () => del('gateway/rules/' + r.id)).then(again), 'sm bad')] }))) : empty('還沒有代理規則。'),
      rules.some(r => !certs[r.host]) && h('p', { class: 'small' }, '沒有適用的憑證時，瀏覽器會出現警告。可以到「憑證」申請免費憑證，一張 *.網域 的憑證就能給所有名稱使用。'),
      head('TCP／UDP 轉發', btn('新增', () => fwdDialog(null, targets).then(again), 'main')), h('p', { class: 'small' }, '把 NAS 的連接埠直接轉到 Docker 容器或其他主機，適合遊戲伺服器、資料庫、VPN 這類不是網頁的服務。'),
      fwds.length ? table(['名稱', '轉發', ''], fwds.map(f => { const e = !f.off && fwErr(f); return tr([h('b', { class: 'break' }, f.name), h('div', {}, f.off ? tag('已停用') : e ? tag('沒有啟動', 'bad') : tag('執行中', 'ok')), e && h('div', { class: 'small' }, e)], [h('div', { class: 'num' }, { tcp: 'TCP', udp: 'UDP', both: 'TCP＋UDP' }[f.proto] + ' ' + f.from + (f.to > f.from ? '-' + f.to : '')), h('div', { class: 'small dim break' }, '轉到 ' + target(f.host) + ' 的 ' + f.port + (f.to > f.from ? '-' + (f.port + f.to - f.from) : '') + (f.allow?.length ? '，限定來源' : ''))], { act: [btn('編輯', () => fwdDialog(f, targets).then(again), 'sm'), ' ', btn('刪除', () => confirmBox('刪除轉發「' + f.name + '」？', '連線會立刻中斷。', '刪除', () => del('gateway/forwards/' + f.id)).then(again), 'sm bad')] }); })) : empty('還沒有轉發規則。')];
  });
}

const uniq = l => l.filter((x, i) => l.findIndex(y => y.to === x.to && y.port === x.port) === i);
const allowField = r => field('只允許這些來源（選填）', input('al', (r.allow || []).join(', '), { placeholder: '192.168.1.0/24' }), 'IP 或網段，用逗號分開。留空就是任何人');

function proxyDialog(r, targets) {
  const isNew = !r; r ||= { host: '', scheme: 'http', to: '', port: '', self: false };
  const list = uniq(targets.filter(t => t.proto !== 'udp')), key = t => t.to + '|' + t.port;
  const now = r.self ? 'self' : list.some(t => key(t) === key(r)) ? key(r) : isNew && list.length ? key(list[0]) : 'other';
  const sel = select('tg', [...list.map(t => [key(t), t.name + (t.port ? '（' + t.port + '）' : '')]), ['self', 'NAS 網頁'], ['other', '其他主機或自己填']], now, { onchange: () => pick() });
  const sc = select('sc', [['http', 'HTTP'], ['https', 'HTTPS']], r.scheme), to = input('to', r.to, { autocapitalize: 'off', placeholder: '192.168.1.30' }), po = input('po', r.port || '', { type: 'number', min: 1, max: 65535 });
  const own = h('div', { class: 'stack' }, field('位址', to), h('div', { class: 'grid2' }, field('連接埠', po), field('種類', sc)));
  const heads = h('textarea', { name: 'hd', spellcheck: 'false', placeholder: 'X-Frame-Options: SAMEORIGIN' }); heads.value = (r.headers || []).map(x => x.name + ': ' + x.value).join('\n');
  const pick = () => { const t = list.find(t => key(t) === sel.value); own.hidden = !!t && t.port > 0 || sel.value === 'self'; if (t) { to.value = t.to; po.value = t.port || ''; if (key(t) !== key(r)) sc.value = t.scheme; } }; pick();
  const q = f => ({ id: r.id || '', off: !f.on.checked, host: f.ho.value.trim(), self: sel.value === 'self', scheme: sc.value, to: to.value.trim(), port: +po.value, plain: f.pl.checked, verify: f.ve.checked, hsts: f.hs.checked, ownHost: f.oh.checked, timeout: +f.ti.value || 0, allow: words(f.al.value), headers: heads.value.split('\n').filter(x => x.trim()).map(x => { const i = x.indexOf(':'); return { name: (i < 0 ? x : x.slice(0, i)).trim(), value: i < 0 ? '' : x.slice(i + 1).trim() }; }) });
  return dialog(isNew ? '新增代理規則' : '編輯代理規則', [field('網域名稱', input('ho', r.host, { required: true, autocapitalize: 'off', placeholder: 'photos.example.com' }), '名稱要先指到你的對外 IP，或在家裡的 DNS 指到 NAS。可以用 *.example.com'), field('連到', sel), own,
    h('div', {}, btn('測試連線', async e => { if (sel.value === 'self') return toast('連得上'); await api('gateway/test', { to: to.value.trim(), port: +po.value }); toast('連得上'); }, 'sm')), allowField(r),
    h('details', {}, h('summary', {}, '進階'), h('div', { class: 'stack', style: 'margin-top:10px' }, check('pl', '不加密的 HTTP 也可以連線', r.plain), check('hs', '要求瀏覽器之後只用 HTTPS（HSTS）', r.hsts), check('ve', '檢查目標的憑證（目標是 HTTPS 時）', r.verify), check('oh', '把目標的名稱傳給服務，不傳訪客輸入的名稱', r.ownHost), field('等待回應的秒數', input('ti', r.timeout || '', { type: 'number', min: 1, max: 86400, placeholder: '300' })), field('自訂標頭，一行一個', heads, '會加在傳給服務的請求上。只寫名稱就是移除該標頭'))), check('on', '啟用', !r.off)],
  { ok: '儲存', wide: true, onok: f => api('gateway/rules', q(f)) });
}

function fwdDialog(r, targets) {
  const isNew = !r; r ||= { name: '', proto: 'tcp', from: '', to: '', host: '', port: '' };
  const list = uniq(targets), key = t => t.to + '|' + t.port, cur = r.host + '|' + r.port;
  const sel = select('tg', [['', '自己填'], ...list.map(t => [key(t), t.name + (t.port ? '（' + t.port + (t.proto === 'udp' ? '/UDP' : '') + '）' : '')])], list.some(t => key(t) === cur) ? cur : '', { onchange: () => { const t = list.find(t => key(t) === sel.value); if (t) { ho.value = t.to; po.value = t.port || ''; if (t.proto) pr.value = t.proto; } } });
  const ho = input('ho', r.host, { required: true, autocapitalize: 'off', placeholder: '192.168.1.30' }), po = input('po', r.port, { type: 'number', min: 1, max: 65535, required: true }), pr = select('pr', [['tcp', 'TCP'], ['udp', 'UDP'], ['both', 'TCP 和 UDP']], r.proto);
  return dialog(isNew ? '新增轉發' : '編輯轉發', [field('名稱', input('na', r.name, { required: true, maxlength: 60 })), h('div', { class: 'grid2' }, field('NAS 的連接埠', input('fr', r.from ? r.from + (r.to > r.from ? '-' + r.to : '') : '', { required: true, pattern: '\\d+(\\s*-\\s*\\d+)?', placeholder: '25565 或 5000-5010' })), field('種類', pr)), field('轉到', sel), h('div', { class: 'grid2' }, field('目標位址', ho), field('目標連接埠', po, '範圍從這個連接埠開始依序對應')), allowField(r),
    h('details', {}, h('summary', {}, '進階'), h('div', { class: 'stack', style: 'margin-top:10px' }, check('te', '用 PROXY protocol 告訴服務訪客的 IP', r.tell), h('p', { class: 'small dim' }, '服務也要開啟支援，否則會無法連線。只用在 TCP。'))), check('on', '啟用', !r.off)],
  { ok: '儲存', wide: true, onok: f => { const [a, z] = f.fr.value.split('-').map(x => +x.trim()); return api('gateway/forwards', { id: r.id || '', off: !f.on.checked, name: f.na.value.trim(), proto: pr.value, from: a, to: z || a, host: ho.value.trim(), port: +po.value, allow: words(f.al.value), tell: f.te.checked }); } });
}
