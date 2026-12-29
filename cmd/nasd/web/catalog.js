// How the programs in the store look, and where they stand in it. The NAS
// tells which there are and what state they are in.
export const cats = [['', '全部'], ['store', '儲存服務'], ['dev', '虛擬化與開發'], ['net', '網路'], ['media', '影音與相片'], ['file', '檔案與同步'], ['home', '居家與安全']];
const looks = {
  s3: ['store', 'bucket', '#a8432b', '讓支援 Amazon S3 的程式和備份軟體，把資料存到這台 NAS', 'minio 儲存桶 bucket 物件儲存'],
  san: ['store', 'san', '#7a5c12', '用 iSCSI 或光纖通道，把空間當成硬碟給伺服器使用', 'iscsi lun san 光纖 區塊'],
  vms: ['dev', 'vm', '#2f6b6f', '在 NAS 上執行 Windows、Linux 等完整的電腦', 'vm kvm virtual machine manager 虛擬電腦'],
  docker: ['dev', 'box', '#2b62a8', '管理容器、映像檔和自訂 Compose。安裝下面的應用時會一起裝好', 'container manager compose image 映像檔'],
  fns: ['dev', 'fn', '#5a4fa3', '不用架伺服器就能執行小程式，用網址、定時或新檔案啟動', 'serverless workers function 函式'],
  tail: ['net', 'route', '#3d4a5c', '沒有對外 IP 也能從外面安全連回家', 'vpn 遠端 外面 連回家'],
  wireguard: ['net', 'key', '#7d2f3a'], adguard: ['net', 'shield', '#3f7a4a'],
  immich: ['media', 'image', '#4a56a8'], jellyfin: ['media', 'film', '#6c3f91'], navidrome: ['media', 'music', '#1f6fa0'],
  nextcloud: ['file', 'cloud', '#24679e'], syncthing: ['file', 'sync', '#22736f'], qbittorrent: ['file', 'down', '#36618f'],
  vaultwarden: ['home', 'lock', '#4f5663'], homeassistant: ['home', 'home', '#1d7494'], frigate: ['home', 'camera', '#82521f'],
};
export function look(id) {
  const [cat = 'dev', icon = 'box', color = '#4a6572', desc = '', words = ''] = looks[id] || [];
  return { cat, icon, color, desc, words };
}
