// The way home from outside: can the NAS be reached, and Tailscale.
import { h, api, btn, input, field, check, dialog, confirmBox, toast, when, secretRow } from './core.js';
import { live, head, table, tr, tag, empty } from './views.js';

const viaTail = () => /^100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\./.test(location.hostname) || location.hostname.endsWith('.ts.net') || location.hostname.startsWith('[fd7a:115c:a1e0:');
const a = (href, ...t) => h('a', { href, target: '_blank', rel: 'noopener' }, ...t);

// [tag, colour, what it means, what to do]
const says = r => ({
  port: ['有對外 IPv4', 'ok', 'NAS 的網卡上就是公開 IP，從外面可以直接連進來。請確認防火牆已經開啟。', 'Tailscale 和應用商店的 WireGuard 都能用。'],
  router: ['有對外 IPv4', 'ok', '公開 IP 在路由器上，在路由器設定轉埠就能從外面連進來。', '不想動路由器，就用 Tailscale。想完全自己管理，就用應用商店的 WireGuard，並在路由器把 UDP 51820 轉到 NAS。'],
  shared: ['沒有對外 IPv4', 'warn', '電信商讓很多用戶共用一個 IP，所以在路由器轉埠沒有用，外面連不進來。', '建議用 Tailscale。'],
  likely: ['可能沒有對外 IPv4', 'warn', '往外的路線經過電信商的共用網路，很可能是很多用戶共用一個 IP，在路由器轉埠沒有用。', '建議用 Tailscale。'],
  nested: ['路由器沒有對外 IPv4', 'warn', '你的路由器拿到的是內部 IP，上面還有一層。可能是電信商的數據機也在分享網路，也可能是電信商沒有給公開 IP。', '建議用 Tailscale。只在自己的路由器轉埠是不夠的。'],
  none: ['可能沒有對外 IPv4', 'warn', '路由器回答它沒有對外 IP，所以在路由器轉埠很可能沒有用。', '建議用 Tailscale。'],
  unsure: ['不確定', '', r.outside ? '路由器沒有回答它的對外 IP。你可以自己核對：到路由器的管理網頁看 WAN 的 IP，和 ' + r.outside + ' 相同就是有對外 IP，不同就是沒有。' : '查不到足夠的資料來判斷。', '不管有沒有對外 IP，Tailscale 都能用。'],
  offline: ['沒有連上網際網路', 'bad', 'NAS 現在連不到外面，請先檢查網路。', ''],
}[r.v4]);

function reachCard(b) {
  const box = h('div', { class: 'card' }), load = async again => {
    box.replaceChildren(h('h3', {}, '這台 NAS 有沒有對外 IP'), h('p', { class: 'small dim', role: 'status' }, '檢查中，需要幾秒…'));
    try {
      const r = await api('reach' + (again ? '?again=1' : '')), [t, c, why, todo] = says(r);
      box.replaceChildren(h('div', { class: 'row between' }, h('h3', {}, '這台 NAS 有沒有對外 IP'), tag(t, c)), h('p', {}, why), todo && h('p', {}, h('b', {}, todo)) || '',
        r.v6 ? h('p', { class: 'small' }, '另外有公開的 IPv6（' + r.v6 + '）。路由器允許連入，而且你在外面用的網路也有 IPv6 時，可以直接連這個位址。') : '',
        h('div', { class: 'row between' }, h('span', { class: 'small dim num' }, [r.router && '路由器回答：' + r.router, r.outside && '外面看到的 IP：' + r.outside, when(r.at)].filter(Boolean).join('，')), btn('重新檢查', () => load(true), 'sm')));
    } catch (e) { box.replaceChildren(h('p', { class: 'note bad' }, e.message), btn('再試一次', () => load(true), 'sm')); }
  };
  b.append(box); load();
}

function settings(t) {
  const nets = [...t.nets, ...t.routes.filter(r => !t.nets.some(n => n.net === r)).map(r => ({ net: r, gone: true }))];
  return dialog(t.on ? 'Tailscale 設定' : '開啟 Tailscale', [
    !t.on && h('p', {}, '開啟後會出現登入連結。登入你自己的 Tailscale 帳號，再把手機和電腦也登入同一個帳號，就能從外面連到這台 NAS。'),
    h('div', {}, h('span', { class: 'lab' }, '也讓外面的裝置連到家裡網路'), nets.map(n => check('rt', n.net + (n.gone ? '（目前沒有接上）' : '（' + n.if + '）'), t.routes.includes(n.net), { value: n.net })), !nets.length && h('p', { class: 'small dim' }, '沒有找到家裡的網段。'),
      h('p', { class: 'small dim' }, '不勾就只能連到這台 NAS。勾選後，外面的裝置可以用原本的 IP 連到家裡的印表機、監視器和其他電腦，還要在 Tailscale 的管理網頁核准一次。')),
    h('details', { open: !!t.server }, h('summary', {}, '進階：自己架設的控制伺服器'), h('div', { class: 'stack', style: 'margin-top:10px' }, field('Headscale 的網址', input('sv', t.server || '', { type: 'url', placeholder: 'https://headscale.example.com', autocapitalize: 'off' }), '沒有自己架設就留空，使用 Tailscale 官方的服務。更改後要重新登入'))),
    !t.on && !t.server && h('p', { class: 'small dim' }, 'Tailscale 是另一家公司的服務。連線內容是端對端加密，他們看不到，但會知道你有哪些裝置、何時上線和各自的 IP。NAS 不會把執行記錄傳給他們。')],
  { ok: t.on ? '儲存' : '開啟', onok: f => {
    const server = f.sv.value.trim();
    return api('tailscale', { on: true, server, routes: [...f.querySelectorAll('[name=rt]:checked')].map(x => x.value) });
  } });
}

const cut = () => viaTail() ? '你現在就是經由 Tailscale 連線，按下後這個網頁會立刻斷線，要回到家裡才能再開啟。' : '';
const states = { starting: ['連線中', 'warn'], login: ['等待登入', 'warn'], approve: ['等待核准', 'warn'], stopped: ['已暫停', 'warn'], foreign: ['已另外安裝', 'warn'] };

export function remote(b, ctx) {
  reachCard(b);
  if (!ctx.me.mods.includes('tail')) b.append(h('div', { class: 'card' }, h('h3', {}, 'Tailscale 還沒有安裝'), h('p', { class: 'small' }, '由 NAS 主動往外連，所以不用對外 IP，路由器也不用轉埠。安裝後就能用手機和電腦從外面連回來。'), h('div', {}, btn('到應用商店安裝', () => ctx.open('apps'), 'main'))));
  else live(b, () => api('tailscale'), (t, again) => {
    const official = !t.server, admin = p => official ? a('https://login.tailscale.com/admin/machines', p) : 'Headscale';
    const set = btn(t.on ? '設定' : '開啟', () => settings(t).then(again), t.on || t.state === 'foreign' ? '' : 'main');
    const relogin = btn('重新登入', async () => { await api('tailscale/login', {}); again(); }, 'sm');
    const st = t.state === 'up' ? t.url ? ['等待重新登入', 'warn'] : t.online ? ['已連線', 'ok'] : ['連不上控制伺服器', 'warn'] : states[t.state];
    const waiting = t.routes.filter(r => !t.approved.includes(r)), port = location.port ? ':' + location.port : '';
    const soon = t.expiry && Date.parse(t.expiry) - Date.now() < 14 * 864e5;
    return [head('Tailscale', st && tag(...st), t.state !== 'foreign' && set),
      h('p', { class: 'small' }, '由 NAS 主動往外連，所以不用對外 IP，路由器也不用轉埠。手機和電腦裝上 Tailscale、登入同一個帳號就能連回來。'),
      t.state === 'foreign' && h('p', { class: 'note warn' }, '這台主機已經另外安裝了 Tailscale。要改由這裡管理，請先移除它：sudo apt remove tailscale'),
      t.state === 'login' && h('div', { class: 'card' }, h('h3', {}, t.joined ? '登入已失效，請重新登入' : '登入 Tailscale'), t.url ? [h('p', {}, official ? '在新的分頁登入你的 Tailscale 帳號，再按 Connect。完成後這裡會自動更新。' : '開啟下面的連結，照 Headscale 顯示的方式把這台 NAS 加進去。完成後這裡會自動更新。'),
        h('div', { class: 'row' }, h('a', { class: 'btn main', style: 'text-decoration:none', href: t.url, target: '_blank', rel: 'noopener' }, '開啟登入網頁')), secretRow('或在其他裝置開啟', t.url)] : [h('p', {}, '正在取得登入連結。等很久沒有出現時，請確認 NAS 能上網，再按重新登入。'), h('div', {}, relogin)]),
      t.state === 'approve' && h('p', { class: 'note warn' }, '你的 Tailscale 網路要求新裝置先核准。請到', admin('管理網頁'), '核准這台 NAS。'),
      t.state === 'up' && [h('div', { class: 'card' }, h('h3', {}, '從外面這樣連'), h('div', {}, '網頁：', t.ips.filter(i => !i.includes(':')).map(i => a('https://' + i + port, 'https://' + i + port))), t.name && h('div', { class: 'break' }, '名稱：', a('https://' + t.name + port, t.name)), t.ips[0] && h('div', { class: 'break' }, 'Windows 資料夾：', h('code', {}, '\\\\' + t.ips[0])),
        h('p', { class: 'small dim' }, '這些位址只有登入 ' + (t.net || '同一個帳號') + ' 的裝置連得到。')),
      h('div', { class: 'card' }, h('h3', {}, '連到家裡網路'), !t.routes.length ? h('p', {}, '沒有開啟，外面的裝置只能連到這台 NAS。') : [t.routes.map(r => h('div', { class: 'row between' }, h('span', { class: 'num' }, r), t.approved.includes(r) ? tag('可以連線', 'ok') : tag('等待核准', 'warn'))),
        waiting.length > 0 && h('p', { class: 'note warn' }, official ? ['還差一步：到', admin('Tailscale 的管理網頁'), '，在這台 NAS 的「⋯」選 Edit route settings，勾選上面的網段後儲存。'] : '還差一步：請在 Headscale 核准上面的網段。'),
        h('p', { class: 'small dim' }, '電腦是 Linux 時，還要執行 sudo tailscale set --accept-routes 才會使用家裡的網段。')]),
      t.expiry ? h('div', { class: soon ? 'note warn' : 'small dim' }, '登入會在 ' + when(t.expiry) + ' 到期，到期後就不能從外面連回來。', official ? ['不想每次重新登入，可以到', admin('管理網頁'), '，在這台 NAS 的「⋯」選 Disable key expiry。'] : '', soon && h('div', { style: 'margin-top:8px' }, relogin)) : h('p', { class: 'small dim' }, '這台 NAS 的登入不會到期。'),
      t.url && h('p', { class: 'note' }, '請到', a(t.url, '登入網頁'), '完成重新登入。'),
      t.devices.length ? table(['裝置', '狀態', '連線方式'], t.devices.slice(0, 100).map(d => tr([h('b', { class: 'break' }, d.name), h('div', { class: 'small dim num' }, [d.ip, d.os].filter(Boolean).join('，'))], [tag(d.online ? '上線' : '離線', d.online ? 'ok' : ''), !d.online && when(d.seen) && h('div', { class: 'small dim' }, when(d.seen))], { direct: '直接連線', relay: '經由中繼，速度較慢' }[d.way] || '目前沒有使用'))) : empty('還沒有其他裝置。請在手機或電腦安裝 Tailscale，登入同一個帳號。')],
      t.on && t.state !== 'up' && t.health.length > 0 && h('details', {}, h('summary', {}, '詳細狀態'), h('pre', {}, t.health.join('\n'))),
      t.on && h('div', { class: 'row' }, btn('關閉', () => confirmBox('關閉 Tailscale？', (cut() || '外面的裝置會連不回來。') + '登入會保留，之後可以直接再開啟。', '關閉', () => api('tailscale', { on: false, server: t.server || '', routes: t.routes })).then(again), 'sm'), btn('登出', () => confirmBox('登出 Tailscale？', (cut() || '外面的裝置會連不回來。') + '下次開啟要重新登入。', '登出', async () => { await api('tailscale/logout', {}); toast('已登出'); }).then(again), 'sm bad'), t.version && h('span', { class: 'small dim' }, '版本 ' + t.version))];
  });
  b.append(h('h2', {}, '其他方式'), h('p', { class: 'small' }, '應用商店的 WireGuard 不經過任何第三方，但要有對外 IP，路由器也要把 UDP 51820 轉到 NAS。', h('br'), '不要把 NAS 網頁的 5001 埠直接開放到網際網路。'), h('div', {}, btn('打開應用商店', () => ctx.open('apps'), 'sm')));
}
