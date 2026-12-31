# 接手文件：wolfnet-nas 0.7.12

整理時間：2026-12-31（台北時間）。這份文件給接手開發的 AI 或工程師看，寫到目前為止的進度、剩下的工作和做事規則。

這個分支（`handoff`）**只放文件和補丁，不要合併到 `main`**。0.7.12 用快轉合併，`main` 多出任何 commit 都會讓下面的分支要重新 rebase。

## 1. 先看這裡

- 已發布的最新版是 **v0.7.11**，`main` = `a513e22`。
- 0.7.12 有六個草稿 PR，全部暫停，**都還不能合併**。
- 六個 PR 最後要疊成一直線，只合併最上面那一個，發布一次。
- 第一件事是把 SWAP（#19）的虛擬機測試做完，其他幾項都疊在它上面。

「檢查通過」指 GitHub Actions 的單元測試、建置和 ISO。六個 PR 最後的 commit 都已通過（2026-12-31 在 GitHub 查看）；rebase 或加上新 commit 後要重新跑。以下測試結果來自前一位開發者的工作記錄，懷疑時請重跑。

## 2. 六個 PR，由下往上疊

| 順序 | PR | 分支 | 最後的 commit | 目前疊在 | 狀態 |
|---|---|---|---|---|---|
| 1 | [#20](https://github.com/wartw/wolfnet-nas/pull/20) 漏洞清單 504 | `claude/nas-cve-source` | `34bd770` | `main` | 完成，檢查和 ISO 通過 |
| 2 | [#19](https://github.com/wartw/wolfnet-nas/pull/19) SWAP、120 GB、分割 | `nas-swap` | `28d00c1` | #20 | 程式完成，檢查和 ISO 通過，關鍵的虛擬機測試沒跑完，另有補丁 |
| 3 | [#21](https://github.com/wartw/wolfnet-nas/pull/21) 快照修改和占用 | `nas-snap-changes` | `7f66643` | #19 | 程式完成，檢查和 ISO 通過 |
| 4 | [#24](https://github.com/wartw/wolfnet-nas/pull/24) 核心更新前檢查容量 | `nas-kernel-space` | `5ba8503` | `main` | 檢查和 ISO 通過，虛擬機測試到一半，要 rebase，另有補丁 |
| 5 | [#22](https://github.com/wartw/wolfnet-nas/pull/22) 系統碟存資料 | `nas-system-data` | `a502dd1` | **舊的** #19（`e333855`） | 檢查和 ISO 通過，虛擬機測試到一半，要 rebase |
| 6 | [#23](https://github.com/wartw/wolfnet-nas/pull/23) 備份程式的模式和診斷 | `agent-modes` | `a6a7c41` | `main` | 完成，檢查通過，只差 rebase 和 CHANGELOG |

試合併到 #21 上的結果（2026-12-31）：#24 只有 `CHANGELOG.md` 衝突，#23 沒有衝突。#22 因為底下是舊的 SWAP，會在 `swap.go`、`swap_test.go`、`installer.go`、`installer_test.go`、`sysdisk.go`、`nasd.service`、`README.md`、`CHANGELOG.md` 衝突，所以**只搬它自己那一個 commit**：

```
git rebase --onto <#24 的最後 commit> e333855 nas-system-data
```

## 3. 還沒存進分支的程式（補丁）

暫停時有兩小段修改還沒推送，已照工作記錄重建，放在這個分支的 `handoff/`：

1. **`handoff/swap-zram-retry.patch`**：套在 `nas-swap`。Ubuntu 24.04 更新後第一次啟動時，zram 模組比 nasd 晚裝好，出現「SWAP 沒有啟用：zramctl: no free zram device found」，之後也不會再試。補丁改成每 10 分鐘重試，成功後清掉通知。重建後只確認過能套用，單元測試和虛擬機都還沒跑。
2. **`handoff/kernel-test-disk.patch`**：套在 `nas-kernel-space`。在 `test/kernel_test.py` 加上 `disk` 步驟，測 `/boot` 在系統碟、系統碟快滿的情況。還沒跑過。

```
git checkout nas-swap
git show origin/handoff:handoff/swap-zram-retry.patch | git apply
```

## 4. 每一項的需求、做法和剩下的工作

### #20 重大漏洞清單不再 504

- **需求：** 逐頁查 ubuntu.com 常常 504，要徹底解決。
- **做法：** 改讀 `security-metadata.canonical.com/oval/com.ubuntu.<代號>.pkg.json.xz`（`ubuntu-pro-client` 用的同一份），用 ETag，6 小時看一次，失敗後每小時重試，連續兩天失敗才在頁面顯示。只算正在使用和最新的核心。程式在 `cmd/nasd/cve.go`。
- **已驗證：** 26.04 的 51 筆和舊查法相同；24.04 舊清單的 133 筆都在。
- **剩下：** 沒有。發布後要確認真的 NAS 連得到這個主機。

### #19 SWAP、系統碟 120 GB、分割

- **需求：** SWAP 預設自動啟用，最少 10 GB，按使用量自動增加。全新安裝的系統碟最少 120 GB。放核心的分割區（`/boot`）最少 10 GB。
- **做法：** `cmd/nasd/swap.go`。SWAP 是檔案，從 10 GB 起每次加 5 GB，最多 30 GB，系統碟保留 10 GB，不會自動縮小。放不下時用 zram。原本手動關閉的維持關閉。ZFS 鏡像的 `/boot` 是 42 GiB，SWAP 放在 `/boot/nas-swap/`。
- **現有的 NAS：** 不重新分割，不受 120 GB 限制，更新、修復、退版和更換硬碟都要照常能用。更換鏡像硬碟時照抄現有硬碟的分割表。
- **踩過的坑：** SWAP 檔原本叫 `/boot/swap.img`，`needrestart` 會把 `/boot/*.img` 整個讀進記憶體，記憶體用完後 NAS 進入救援模式。`28d00c1` 已改位置，並在 `nasd.service` 加上 `OOMPolicy=continue`，**但還沒實測**。
- **剩下，依這個順序：**
  1. 套用 `swap-zram-retry.patch`，跑單元測試。
  2. ZFS 鏡像全新安裝，實際執行 `needrestart`，確認記憶體正常、不進救援模式。
  3. 真的施加記憶體壓力：SWAP 會增加、到上限會通知、重新開機後還在、子程式被結束時 nasd 不受影響。
  4. Ubuntu 26.04 從 0.7.11 更新到新版並重新開機。這是合併前的最低要求。
  5. Ubuntu 24.04 從 0.7.11 更新。前一次在小硬碟上更新成功，但遇到上面的 zram 問題；另一台測試中途受干擾，沒有結果。
  6. `28d00c1` 的檢查和 ISO 已通過；套用補丁後的新 commit 要再確認一次。

### #21 快照查看修改、占用欄位

- **需求：** 快照要能看到改了哪些檔案，「占用」欄位是空的要修好。
- **做法：** `cmd/nasd/snapdiff.go`、`web/snaps.js`。ZFS 用 `zfs diff`，Btrfs 用 `btrfs send --no-data`；`zfs diff` 超過 8 秒就同時直接比對檔案清單。Btrfs 占用用 FIEMAP 計算，沒有開啟配額。
- **已驗證：** 26.04 虛擬機上 ZFS 和 Btrfs 全部通過，單元測試通過。
- **剩下：**
  1. 查一個問題：加密的 ZFS 資料夾剛新增又刪除 3 萬個檔案後，刪除資料夾會說還在使用。先確認 0.7.11 是不是本來就這樣，再決定要不要在這裡修。
  2. #19 有新 commit 時 rebase，再確認檢查和 ISO（`7f66643` 的已通過）。

### #24 核心更新前檢查容量

- **需求：** 更新核心前要檢查空間是否足夠，避免之後更新不了。
- **做法：** `cmd/nasd/kernelroom.go`。用套件的實際大小計算，每個檔案系統分開看，也看 inode。不夠時移除舊核心，保留正在使用的、最新的和之前成功開機的一個；還是不夠就只暫停核心更新並說明原因。裝到一半卡住的核心會先清空間再修好。`unattended-upgrades` 不再自己裝核心。
- **一併修正：** 26.04 一直顯示「補裝後仍然少了 grub-common」。
- **已驗證：** 只暫停核心（24.04、26.04）、修復卡住的核心（24.04）。
- **剩下：** 用 `test/kernel_test.py` 跑以下步驟：
  1. `drop`：移除舊核心再裝新的。26.04 已看到移除成功，安裝結果沒看到；24.04 剛開始。
  2. 重新開機後的 `done`，24.04 和 26.04 都要。
  3. 26.04 的 `stuck`，以及兩個版本的 `node`。
  4. 套用 `kernel-test-disk.patch` 後跑 `disk`。
  5. `unattended-upgrade --dry-run`。
  6. rebase 到 #21 上，解決 `CHANGELOG.md`，重跑檢查。

### #22 系統碟剩餘空間存資料

- **需求：** 系統碟也可以存資料，但要告知風險。三點都要寫，而且建立時和建立後都看得到：資料可能遺失、加快硬碟損耗、硬碟壞掉時系統也會一起停擺。
- **做法：** `cmd/nasd/sysdata.go`。全新安裝時在系統碟最後多一個 `nas-data` 分割區。系統區 80 GiB 或硬碟的 20%（取大，最多 200 GiB；ZFS 為 48 GiB 起），剩餘 10 GiB 以上才提供。也可以把剩餘空間交給系統。重新安裝會保留 `nas-data`。
- **現有的 NAS 不提供：** 系統已占滿整顆硬碟，不能安全縮小。頁面會說明改用加硬碟，虛擬機就加虛擬硬碟。
- **一併修正：** 有自動版本的 Btrfs 資料夾刪不掉（`shares.go`）。
- **已驗證：** 單碟全部（Btrfs、ZFS、寫滿、重裝保留、刪除、交給系統）；RAID 1 換成小 50 MB 的硬碟，資料一起複製；ZFS 換硬碟中斷後自動接著複製。
- **剩下（等 #19 的 ZFS 測試通過、rebase 到 #24 後）：**
  1. ZFS 鏡像：不中斷地更換硬碟、在 ZFS 系統上建 Btrfs 儲存空間、交給系統。
  2. RAID 1：拔掉一顆再修復、複製資料中途重新開機、一顆保留一顆全新的重裝、交給系統。
  3. 有這種儲存空間時的救援模式。
  4. 更新 PR 內文。

### #23 「NAS 備份」的測試、修復、解除安裝和診斷

- **需求：** EXE 要有解除安裝、修復和測試模式。出錯時把完整的系統診斷資料送到 NAS，才能找出原因。
- **做法：** `cmd/nas-agent` 的 `check.go`、`repair.go`、`dialog_windows.go`，NAS 端是 `POST /diag`。不傳金鑰、密碼和檔案名稱。金鑰不對的電腦標示「未確認」，並限制大小和次數；完全不認得的不收。
- **已驗證：** `agent.yml` 在 Windows Server 2022、2025 和 Ubuntu 通過，建置和 ISO 通過。
- **剩下：** rebase 到最上面，在 `CHANGELOG.md` 的 0.7.12 加上 #23 的條目（測試、修復、解除安裝、診斷資料、被拒絕通知裡的系統資訊），重跑檢查，改成可審查。
- **還沒測：** Windows 10、11 的桌面、防毒軟體的反應、搭配真的 NAS 備份。

## 5. 疊好之後怎麼合併和發布

1. 確認最上面的 PR 是 `main` 的一直線：`git merge-base --is-ancestor origin/main <commit>`，而且 `git log --merges origin/main..<commit>` 是空的。
2. 確認版本是 0.7.12、`CHANGELOG.md` 每一條都有 PR 編號、檢查和 ISO 都通過。
3. 由專案擁有者自己合併和推標籤。給他 PowerShell 指令，把 `<編號>` 換成最上面那個 PR：

```
New-Item -ItemType Directory -Force $HOME\source | Out-Null
cd $HOME\source
Remove-Item -Recurse -Force wolfnet-nas -ErrorAction SilentlyContinue
git clone -c http.version=HTTP/1.1 https://github.com/wartw/wolfnet-nas.git
cd wolfnet-nas
git fetch origin pull/<編號>/head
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
- 先前沒有 KVM，只能用 QEMU 的軟體模擬，一次安裝要很久。有硬體加速的環境會快很多。先前的測試虛擬機沒有保留，要重新建立。
- `TestGatewayCheck` 用固定連接埠，偶爾因連接埠被占用而失敗，重跑就好。
- 測試機建議用 120 GB 以上的稀疏磁碟映像，不要為了測試放寬 120 GB 的檢查。

## 8. 0.7.11 以前已發布但還沒實測的項目

- 真的 Google 雲端硬碟、OneDrive、Dropbox 帳號（Google 需要自己申請用戶端 ID）。
- 真的 AWS S3、Cloudflare R2、Vultr 帳號，以及真的 Tailscale 帳號。
- 真的瀏覽器和手機觸控、Safari、Firefox。
- 實體主機，包括定時開機和系統鏡像的監控畫面。
- 虛擬機模組實際啟動一台虛擬機，以及應用商店的 11 個 Docker 應用。
- 沒有對外 IP 時只做了 Tailscale，沒有做透過雲端主機的 WireGuard 中繼。

另外有一條 0.8.0 的開發線在別處進行，這個 repo 裡還看不到它的分支。它發布前要先併入最新的 `main`，不需要再發布 0.7.1。
