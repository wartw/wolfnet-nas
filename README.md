# NAS 系統 0.1.0

裝在 Ubuntu Server 24.04 上的 NAS 系統，用瀏覽器管理，電腦和手機都能用。功能以群暉 DSM 為目標，並參考飛牛 fnOS。

這是第一版，只在虛擬機測過，還沒在實體主機上跑過。**請先用沒有重要資料的硬碟試用，重要資料一定要另外有備份。**

## 安裝

需要：

- x86_64 主機，建議 4 GB 以上記憶體
- 一顆系統碟，加上一顆以上的資料碟（系統碟不能當資料碟）
- 全新安裝的 Ubuntu Server 24.04，並且能上網

```
sha256sum -c nas-0.1.0-amd64.tar.gz.sha256
tar xzf nas-0.1.0-amd64.tar.gz
cd nas-0.1.0-amd64
sudo ./install.sh
```

完成後畫面會顯示網址，例如 `https://192.168.1.10:5001`。瀏覽器會警告憑證不受信任，因為是自簽憑證。第一次開啟時會請你建立管理員，所以裝好後請馬上開啟，不要讓別人搶先。

更新時下載新版，再執行一次 `sudo ./install.sh`，資料和設定會保留。忘記管理員密碼時，在主機上執行 `sudo /opt/nas/bin/nasd reset-password 帳號`。

不要把 5001 埠直接開放到網際網路，在外面請用 VPN 連回家（應用中心有 WireGuard）。

## 第一次設定

1. 「儲存空間」：選硬碟建立儲存空間。選到的硬碟會被清空。
2. 「使用者」：新增家人或同事。
3. 「共享資料夾」：建立資料夾並設定誰能讀寫。
4. 「檔案服務」：頁面會顯示各種裝置的連線位址。
5. 「備份與排程」：加上快照和異地備份。RAID 不是備份。

## 功能

「已測試」是指在虛擬機實際跑過並核對結果。「未測試」是指程式已寫好，但還沒有實際驗證。

| 功能 | 對應群暉 | 狀態 |
|---|---|---|
| ZFS：鏡像、RAID-Z1／Z2／Z3、RAID 10 | （DSM 沒有 ZFS） | RAID-Z1 已測試，其他等級未測試 |
| RAID 0／1／5／6／10，搭配 Btrfs、ext4、XFS | Storage Manager | RAID 1、5 已測試（擴充、壞碟更換），其他未測試 |
| ZFS 的 SSD 讀取快取與熱備援 | SSD Cache、Hot Spare | 未測試 |
| 混合 RAID，不同容量硬碟混用 | SHR | 已測試（單碟容錯） |
| 硬碟健康 SMART、定期檢查儲存空間 | Storage Manager | 未測試（需要實體硬碟） |
| 使用者、群組、資料夾權限、容量上限、資源回收筒 | 控制台 | 已測試 |
| 兩步驟驗證、登入失敗封鎖 | 控制台 | 有單元測試，未用手機 App 驗證 |
| 加密資料夾（只限 ZFS） | 加密共享資料夾 | 已測試 |
| SMB、NFS、FTPS、SFTP、WebDAV | 檔案服務 | 已測試；Time Machine 未測試 |
| 網頁檔案管理、分享連結 | File Station | 已測試 |
| 快照與還原、Windows「以前的版本」 | Snapshot Replication | ZFS 已測試；不含複製到另一台 |
| S3 伺服器（儲存桶、版本、金鑰） | （DSM 沒有內建） | 已用 AWS 官方 SDK 測試 |
| 連接 S3 與其他雲端，自動上傳或下載（不含雙向同步） | Cloud Sync | 用自己的 S3 測過，未逐家測試 |
| 加密、去除重複的版本備份 | Hyper Backup | 已測試備份與還原 |
| iSCSI LUN 與多路徑 | SAN Manager | 已測試，切斷一條線路時資料完整 |
| 光纖通道 LUN（QLogic 2500 系列以後） | SAN Manager（部分機種） | **未測試，需要實體 HBA 卡** |
| UPS：USB 或跟隨另一台 NAS | 控制台 | 停電通知和自動關機用模擬 UPS 測過；跟隨另一台未測試 |
| Docker：應用中心、自訂容器、Compose 編輯、映像檔、記錄 | Container Manager | 部署流程已測試；應用中心的 11 個範本未逐一安裝 |
| 系統監控、記錄、Email 與 Webhook 通知 | 資源監控、通知 | 監控和記錄已測試，通知未測試 |

應用中心：Immich（照片）、Jellyfin（影音）、Navidrome（音樂）、Nextcloud（文件協作）、qBittorrent（下載）、Syncthing（同步）、Vaultwarden（密碼）、Home Assistant、Frigate（監視器）、AdGuard Home、WireGuard。

## 還沒有的功能

- 雙控制器（高可用性）
- 虛擬機管理（Virtual Machine Manager）
- 把快照複製到另一台 NAS
- 傳統 RAID 的 SSD 快取（ZFS 有）
- LDAP／AD 網域
- 在網頁上改 IP、防火牆、網卡綁定（目前要在 Ubuntu 設定）
- 不用設定就能從外面連線（QuickConnect、FN Connect）
- 專屬手機 App；照片與影音可先用 Immich 和 Jellyfin 的 App
- 可直接安裝的 ISO

## iSCSI 多路徑

1. NAS 至少要有兩個網路埠，各自設固定 IP，並放在不同網段、不同交換器。
2. 在「區塊儲存」的「連線路徑」勾選這些 IP。
3. 建立 LUN，再新增可以連線的主機（填主機的 IQN）。
4. 主機端啟用多路徑：Windows 用 MPIO，VMware 用 Round Robin，Linux 用 multipath-tools。

測試中切斷一條線路後，寫入停頓約 20 秒再繼續。停頓長短由主機端的逾時設定決定。

一個 LUN 同時給多台主機用時，主機上要用叢集檔案系統（例如 VMFS），否則資料會毀損。

## 開發

主程式是 Go（`cmd/nasd`），網頁是不需要建置工具的 JavaScript（`cmd/nasd/web`）。執行 `./build.sh` 會產生安裝檔，`go test ./...` 跑單元測試。`test/` 裡是針對虛擬機的整合測試，**會清空硬碟，不要對正式的 NAS 執行**。

用到的主要元件：OpenZFS、mdadm、LVM、Samba、vsftpd、versitygw、rclone、restic、LIO、NUT、Docker。
