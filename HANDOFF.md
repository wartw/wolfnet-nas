# 接手文件：wolfnet-nas 0.7.12

整理時間：2026-12-31（台北時間），同日第二位開發者更新。這份文件給接手開發的 AI 或工程師看，寫到目前為止的進度、剩下的工作和做事規則。

這個分支（`handoff`）**只放文件和補丁，不要合併到 `main`**。0.7.12 用快轉合併，`main` 多出任何 commit 都會讓下面的分支要重新 rebase。

## 1. 先看這裡

- 已發布的最新版是 **v0.7.11**，`main` = `a513e22`。
- 0.7.12 的六個 PR 已經疊成一直線（`main` → #20 → #19 → #21 → #24 → #22 → #23），沒有合併 commit。**只要合併最上面的 #23**，發布一次。
- 程式和測試都做完了，剩下的是擁有者合併和推標籤（第 5 節），以及第 4 節「還沒測」的項目。
- 2026-12-31 第二位開發者接手，套上補丁、補完虛擬機測試，測試中找到並修好五個問題（zram 太早用、快照比對時刪不掉資料夾、核心卡住時開機檔不完整、RAID 1 用 ISO 重裝時鏡像被占用、重裝後 RAID 1 的資料加不回來）。

「檢查通過」指 GitHub Actions 的單元測試、建置和 ISO。下表每個分支最後的 commit 都已通過（2026-12-31）。之後再 rebase 或加 commit 要重新跑。

## 2. 六個 PR，由下往上疊

| 順序 | PR | 分支 | 最後的 commit | 疊在 | 狀態 |
|---|---|---|---|---|---|
| 1 | [#20](https://github.com/wartw/wolfnet-nas/pull/20) 漏洞清單 504 | `claude/nas-cve-source` | `34bd770` | `main` | 完成 |
| 2 | [#19](https://github.com/wartw/wolfnet-nas/pull/19) SWAP、120 GB、分割 | `nas-swap` | `6f1b35f` | #20 | 完成，虛擬機測試通過 |
| 3 | [#21](https://github.com/wartw/wolfnet-nas/pull/21) 快照修改和占用 | `nas-snap-changes` | `83672e0` | #19 | 完成，修好刪除時的「還在使用」 |
| 4 | [#24](https://github.com/wartw/wolfnet-nas/pull/24) 核心更新前檢查容量 | `nas-kernel-space` | `bbcd9f3` | #21 | 完成，加上開機檔完整檢查 |
| 5 | [#22](https://github.com/wartw/wolfnet-nas/pull/22) 系統碟存資料 | `nas-system-data` | `959924a` | #24 | 完成，修好 RAID 1 用 ISO 重裝和加回來 |
| 6 | [#23](https://github.com/wartw/wolfnet-nas/pull/23) 備份程式的模式和診斷 | `agent-modes` | `422a695` | #22 | 完成，可審查 |

`handoff/` 裡的兩個補丁都已套用（`nas-swap` 的 `910ecea`、`nas-kernel-space` 的 `test/kernel_test.py`），不用再套。

## 3. 虛擬機測試放在哪裡

- **`vm-tests` 分支**（疊在 #23 上，**不要合併**）：`.github/workflows/vm.yml` 在 GitHub 的主機上用 KVM 跑，推到這個分支就會執行。`test/vm/` 是建立虛擬機、從 ISO 安裝、換硬碟、斷電、救援的工具，`test/swap_iso_test.py` 是全新 ISO 安裝後的 SWAP 測試。
- 要測的分支寫在 `test/vm/target`。
- 為了用 SSH 操作，測試用的 ISO 會拿掉 root 鎖定、放入臨時的測試金鑰，只在這個工作流程裡做，**正式 ISO 不受影響**。
- 更新、核心和記憶體壓力這類要跑很久或要改系統檔的測試，是在 QEMU 軟體模擬（沒有 KVM）的雲端主機上跑，用 Ubuntu 官方的雲端映像，測試機沒有保留。

## 4. 每一項做了什麼、測了什麼

### #20 重大漏洞清單不再 504

- **做法：** 改讀 `security-metadata.canonical.com` 的 OVAL 檔，用 ETag，6 小時看一次，連續兩天失敗才在頁面顯示。程式在 `cmd/nasd/cve.go`。
- **已驗證：** 26.04 的 51 筆和舊查法相同；24.04 舊清單的 133 筆都在。
- **還沒測：** 發布後要確認真的 NAS 連得到這個主機。

### #19 SWAP、系統碟 120 GB、分割

- **做法：** `cmd/nasd/swap.go`。SWAP 檔從 10 GB 起每次加 5 GB，最多 30 GB，系統碟保留 10 GB。放不下時用 zram。ZFS 鏡像放在 `/boot/nas-swap/`，`needrestart` 不會讀到。`nasd.service` 有 `OOMPolicy=continue`。
- **這次的修正：** zram 改成每 10 分鐘重試（補丁）；24.04 上 zram 模組剛載入時 `zramctl` 會回「Device or resource busy」，改成先 `udevadm settle` 再重試三次（`6f1b35f`）。
- **已驗證：**
  - 26.04 從 0.7.11 更新到 0.7.12、重新開機：SWAP 10 GB 建立並保留，沒有失敗的服務。
  - 記憶體壓力：SWAP 從 10 GB 加到 15 GB 並通知；系統碟放不下時通知「SWAP 快用完了」；nasd 底下的程式被 OOM 結束時 nasd 沒有重啟；重新開機後兩個 SWAP 檔都在。
  - `needrestart -v` 會讀 `/boot/swap.img`，不會讀 `/boot/nas-swap/`。
  - 24.04 小硬碟：重現 zram 太早使用的問題，修正後 zram 正常啟用。
  - GitHub：ZFS 鏡像全新 ISO 安裝，SWAP ≥ 10 GB、記憶體壓力後增加、重新開機後保留，沒有進救援模式。
- **還沒測：** 透過網頁的「更新」（有簽章的更新檔）從 0.7.11 更新，這次是用新的 `install.sh` 更新。實體主機。

### #21 快照查看修改、占用欄位

- **這次的修正：** 加密的 ZFS 資料夾「還在使用」的原因找到了：0.7.11 沒有這個問題，是「查看修改」的 `zfs diff` 還在跑時刪除資料夾。現在刪除和上鎖前最多等 2 分鐘讓比對停下，`zfs destroy` 遇到 busy 會重試（`83672e0`）。
- **已驗證：** 26.04 上 0.7.11 和 0.7.12 沒有快照時都能刪除；比對進行中刪除，修正前失敗、修正後成功。之前 ZFS 和 Btrfs 的功能測試都通過。

### #24 核心更新前檢查容量

- **這次的修正：**
  - rebase 時 `reKernelPkg` 和 `cve.go` 重複宣告，改名為 `reKernelImage`。
  - 26.04 的 `stuck` 測試發現：空間不足時 `update-initramfs` 寫出不完整的開機檔，修好核心後重新開機會 kernel panic。現在每次更新後檢查每個核心的開機檔（cpio 加上壓縮部分的完整性），不完整就清空間重新產生，做不到就通知「請先不要重新開機」。修復時清不出空間，就先移除裝到一半的核心，其他更新照常裝（`bbcd9f3`）。
- **已驗證：**
  - 24.04：`drop`、重新開機後的 `done`、`node`、`disk`（`/boot` 在系統碟）、`stuck`、`unattended-upgrade --dry-run`（不會自己裝核心）都通過。
  - 26.04：`node` 通過；`stuck` 找到上面的問題，修正後 nasd 偵測到不完整的開機檔並重新產生，重新開機進入新核心，`done` 通過。
- **還沒測：** 26.04 的 `drop`。測試機上的舊核心是人工做的套件，dpkg 因相依關係不肯移除，NAS 正確地暫停了核心更新，但沒辦法用真實情況重現移除後再安裝。

### #22 系統碟剩餘空間存資料

- **已驗證（GitHub，KVM）：**
  - ZFS 鏡像：在 ZFS 系統上建 Btrfs 儲存空間、不中斷地更換硬碟、救援模式的檢查和修復、交給系統，全部通過。
  - RAID 1：建立、拔掉一顆再換新硬碟修復、複製到一半斷電後自己接著做完、一顆保留一顆全新的重新安裝、加回來並複製到新硬碟、救援模式的檢查和修復、刪除、交給系統，全部通過（GitHub run 52970511933）。
- **這次的修正：** RAID 1 換過硬碟後用 ISO 重新安裝，停在「建立鏡像」：「mdadm: super1.x cannot open /dev/vda3: Device or resource busy」。安裝光碟開機時，舊鏡像只找到一顆硬碟就不啟動，`lsblk` 把它標成 `md` 而不是 `raid1`，安裝程式沒停下它。0.7.2 起就有，只在安裝程式比系統自動啟動鏡像早動手時發生，所以前一次測試剛好通過。在 Ubuntu 24.04 上用 loop 裝置重現過，修正在 `61db150`。
- **這次的修正（二）：** 上面修好後，重裝完「加回來」列不出系統碟上的資料。原本兩顆都在的資料鏡像，重裝後只剩保留的那顆，開機時一直等另一顆，系統沒有自動啟動它（等了 5 分鐘仍是 `inactive`，也沒有 `mdadm-last-resort` 計時器）。之前一次測試會通過，是因為那時鏡像本來就少一顆。現在列出之前的儲存空間時，先用現有的硬碟啟動系統碟上 `nas-data` 的鏡像（`959924a`）。其他硬碟上、少一顆的舊 RAID 沒有改，之後可以考慮同樣處理。
- **測試用 ISO：** 拿掉 root 鎖定、放測試金鑰（見第 3 節）。
- **還沒測：** 實體主機、SSD 壽命提醒（虛擬硬碟沒有這項資料）。

### #23 「NAS 備份」的測試、修復、解除安裝和診斷

- **已驗證：** `agent.yml` 在 Windows Server 2022、2025 和 Ubuntu 24.04 通過，建置和 ISO 通過。CHANGELOG 已補上。
- **還沒測：** Windows 10、11 的桌面、防毒軟體的反應、搭配真的 NAS 備份。

## 5. 疊好之後怎麼合併和發布

1. 確認最上面的 PR（#23）是 `main` 的一直線：`git merge-base --is-ancestor origin/main <commit>`，而且 `git log --merges origin/main..<commit>` 是空的。
2. 確認版本是 0.7.12、`CHANGELOG.md` 每一條都有 PR 編號、檢查和 ISO 都通過。
3. 由專案擁有者自己合併和推標籤。給他 PowerShell 指令，最上面是 #23：

```
New-Item -ItemType Directory -Force $HOME\source | Out-Null
cd $HOME\source
Remove-Item -Recurse -Force wolfnet-nas -ErrorAction SilentlyContinue
git clone -c http.version=HTTP/1.1 https://github.com/wartw/wolfnet-nas.git
cd wolfnet-nas
git fetch origin pull/23/head
git merge --ff-only FETCH_HEAD
git push origin HEAD:main
```

合併完成後推標籤：

```
New-Item -ItemType Directory -Force $HOME\source | Out-Null
cd $HOME\source
Remove-Item -Recurse -Force wolfnet-nas -ErrorAction SilentlyContinue
git clone -c http.version=HTTP/1.1 https://github.com/wartw/wolfnet-nas.git
cd wolfnet-nas
git tag v0.7.12
git push origin v0.7.12
```

推標籤後，`release.yml` 會建置並發布。發布後核對安裝檔齊全、檢查碼相符。

## 6. 做事規則（專案擁有者的要求）

- 一律用繁體中文和台灣用詞，包括介面、PR 和說明。
- 修改用 PR 送出，由擁有者合併和發布。不要自己合併或推標籤。
- 每一版在 `CHANGELOG.md` 寫清楚改了什麼、來自哪個 PR。多個版本可以一起發布，但說明要分開寫好。
- 這是公開的 repo：程式、測試、commit、PR 都不能有真實的 IP、電腦名稱、帳號或金鑰。範例用 `192.0.2.x`、`203.0.113.x`。
- 不要用 base64 打包的指令檔，會被防毒軟體擋下。
- 進度要看得到，做完一步就更新。
- 沒測過的要明講，不要寫成已完成。
- 較大的畫面改動，先做試用頁給擁有者看過再寫程式。

## 7. 開發和測試須知

- `go test ./...` 跑單元測試，`./build.sh` 產生安裝檔。`test/*.mjs` 需要 npm 的 `jsdom`。
- `test/*.py` 是虛擬機整合測試，**會清空硬碟，不要對正式的 NAS 執行**。
- 雲端主機沒有 KVM，只能用 QEMU 的軟體模擬，一次安裝要很久。要從 ISO 安裝的測試放在 `vm-tests` 分支，在 GitHub 上用 KVM 跑（見第 3 節）。測試機沒有保留。
- `TestGatewayCheck` 用固定連接埠，偶爾因連接埠被占用而失敗，重跑就好。
- `agent.yml` 在 Windows Server 2022 上的視窗測試偶爾等不到「修好了」的視窗，重跑就好（2026-12-31 遇過一次）。
- 測試機建議用 120 GB 以上的稀疏磁碟映像，不要為了測試放寬 120 GB 的檢查。

## 8. 0.7.11 以前已發布但還沒實測的項目

- 真的 Google 雲端硬碟、OneDrive、Dropbox 帳號（Google 需要自己申請用戶端 ID）。
- 真的 AWS S3、Cloudflare R2、Vultr 帳號，以及真的 Tailscale 帳號。
- 真的瀏覽器和手機觸控、Safari、Firefox。
- 實體主機，包括定時開機和系統鏡像的監控畫面。
- 虛擬機模組實際啟動一台虛擬機，以及應用商店的 11 個 Docker 應用。
- 沒有對外 IP 時只做了 Tailscale，沒有做透過雲端主機的 WireGuard 中繼。

另外有一條 0.8.0 的開發線在別處進行，這個 repo 裡還看不到它的分支。它發布前要先併入最新的 `main`，不需要再發布 0.7.1。
