# 版本更新說明

每一版改了什麼、來自哪個 PR。測過和還沒測的項目寫在各個 PR 裡。

## 0.7.12

- **重大漏洞清單**：不再逐頁向 ubuntu.com 查詢，改成讀 Ubuntu 官方每個版本現成的一個檔案，不會再因為 504 查不完。24.04 和 26.04 都一樣。（[#20](https://github.com/wartw/wolfnet-nas/pull/20)）
- **清單的日期**：「更新」頁寫明 Ubuntu 是什麼時候發布這份資料、NAS 什麼時候確認過是最新的。一時連不上時保留上次的清單，連續兩天都讀不到才會顯示原因。（[#20](https://github.com/wartw/wolfnet-nas/pull/20)）
- **舊核心**：清單只算正在使用和最新的核心，留在硬碟上備用的舊核心不再列入。（[#20](https://github.com/wartw/wolfnet-nas/pull/20)）
- **SWAP 自動啟用**：新安裝和更新後的 NAS 都會自動建立，不用設定，重新開機後也在。至少 10 GB，用量持續偏高時自動加大，最多 30 GB，系統硬碟一定保留 10 GB 可用。到上限時會通知。（[#19](https://github.com/wartw/wolfnet-nas/pull/19)）
- **原本的 SWAP 設定**：已經有的保留不動，不足 10 GB 才補上。你自己關閉過的會維持關閉。系統硬碟放不下時，改用壓縮的記憶體。在「設定」的「系統」可以查看和開關。（[#19](https://github.com/wartw/wolfnet-nas/pull/19)）
- **全新安裝的系統硬碟**：至少要 120 GB，ISO 和安裝在現有 Ubuntu 上都一樣。更新、修復和改回上一版不受限制，較小的系統硬碟可以繼續用。（[#19](https://github.com/wartw/wolfnet-nas/pull/19)）
- **系統硬碟的分割**：全新安裝時，放核心的分割區從 2 GB 加大到 10 GB。更換系統鏡像的硬碟時，新硬碟照現有的分割方式，所以舊版安裝的 NAS 也能換。（[#19](https://github.com/wartw/wolfnet-nas/pull/19)）
- **快照改了什麼**：共享資料夾的快照多了「查看修改」，列出新增、修改、刪除、改名或移動的檔案。可以和前一份快照比，或和現在的內容比，也能搜尋檔名。ZFS 和 Btrfs 都可以。（[#21](https://github.com/wartw/wolfnet-nas/pull/21)）
- **快照的占用**：Btrfs 的快照原本是空白，現在會顯示單獨刪除這份快照能空出多少空間，和 ZFS 相同。（[#21](https://github.com/wartw/wolfnet-nas/pull/21)）
- **核心更新前先檢查空間**：安裝新核心前，先確認開機分割區和系統碟放得下。不夠時先移除不再使用的舊核心，還是不夠就只暫停核心更新，其他更新照常安裝，並通知原因和處理方法。（[#24](https://github.com/wartw/wolfnet-nas/pull/24)）
- **清理舊核心**：只留下正在執行的、最新的，和上一個能正常開機的核心。手動安裝或鎖定的核心不會動。下載過的安裝檔裝完就刪除。（[#24](https://github.com/wartw/wolfnet-nas/pull/24)）
- **核心裝到一半卡住**：因為空間不足而中斷，讓所有更新都裝不了時，會自動清出空間再裝完。清不出足夠的空間時，先移除裝到一半的核心，其他更新照常安裝，有空間後再裝。（[#24](https://github.com/wartw/wolfnet-nas/pull/24)）
- **不完整的開機檔**：每次更新後檢查每個核心的開機檔，空間不足時寫到一半的會重新產生；沒辦法重新產生時會通知，請先不要重新開機。（[#24](https://github.com/wartw/wolfnet-nas/pull/24)）
- **Ubuntu 26.04 的補裝套件**：修正一直顯示「補裝後仍然少了 grub-common」。這個套件已經併入 grub2-common，不再另外檢查。（[#24](https://github.com/wartw/wolfnet-nas/pull/24)）
- **系統碟也可以存資料**：全新安裝時，系統用 80 GB 以上，剩下的空間先留著不用。之後可以在「儲存空間」拿來存資料，或交給系統。系統是鏡像時，資料也會有鏡像。（[#22](https://github.com/wartw/wolfnet-nas/pull/22)）
- **存資料前的風險說明**：建立前要逐項確認資料可能消失、硬碟會更快老化、系統可能一起壞掉。建立後在儲存空間上會一直顯示，SSD 壽命用掉 70% 就提醒。（[#22](https://github.com/wartw/wolfnet-nas/pull/22)）
- **重新安裝時保留系統碟上的資料**：用這一版以後的 ISO 重新安裝，只會清空系統，裝好後可以加回來。0.7.11 以前的 ISO 仍然會整顆清空。（[#22](https://github.com/wartw/wolfnet-nas/pull/22)）
- **用 ISO 重新安裝 RAID 1**：原本的鏡像只找到一顆硬碟、還沒啟動時，安裝會停在「建立鏡像」，說分割區被占用。現在會先把它停下再安裝。（[#22](https://github.com/wartw/wolfnet-nas/pull/22)）
- **重新安裝後把 RAID 1 的資料加回來**：一顆保留、一顆換成新硬碟重新安裝時，系統碟上原本的資料鏡像不會自己啟動，「加回來」找不到它。現在會用保留的那顆啟動，加回來後再複製到新硬碟。（[#22](https://github.com/wartw/wolfnet-nas/pull/22)）
- **已經裝好的 NAS**：系統用了整顆系統碟，不能安全地縮小，所以沒有這個選項，頁面上會說明可以怎麼做。（[#22](https://github.com/wartw/wolfnet-nas/pull/22)）
- **電腦上的「NAS 備份」多了選單**：打開下載的或已安裝的 EXE，會依電腦的狀況顯示安裝或重新安裝、修復、測試、解除安裝。Windows「已安裝的應用程式」裡多了「修改」。Linux 和 Windows 都能用 `nas-agent test`、`repair`、`uninstall`。（[#23](https://github.com/wartw/wolfnet-nas/pull/23)）
- **測試**：檢查權限、連線、金鑰、背景服務、磁碟、快照功能和空間，以及 NAS 的空間，每一項寫出結果和怎麼處理。不更改資料，也不真的備份。（[#23](https://github.com/wartw/wolfnet-nas/pull/23)）
- **修復**：補回遺失、停止或設定不對的服務、程式檔、設定和已安裝清單的項目，電腦在 NAS 上的身分和備份都不變。金鑰已經失效時會說明怎麼處理。（[#23](https://github.com/wartw/wolfnet-nas/pull/23)）
- **完整的解除安裝**：先停止進行中的備份並刪除它的快照，再移除服務、程式、設定和清單項目，只剩一半時也能移除。NAS 上的備份會保留。（[#23](https://github.com/wartw/wolfnet-nas/pull/23)）
- **診斷資料**：備份失敗、金鑰失效或斷線後又連上時，電腦自動把系統、服務、網路、磁碟、快照和備份程式的記錄傳給 NAS，在「其他電腦」查看和下載。不含金鑰、密碼和檔案名稱。（[#23](https://github.com/wartw/wolfnet-nas/pull/23)）
- **金鑰被拒絕的通知**：多寫出對方電腦的系統和備份程式版本。（[#23](https://github.com/wartw/wolfnet-nas/pull/23)）

## 0.7.11

- **首頁**：只放最常用的圖示，其他的都在「全部程式」，可以自己加到首頁或移除。跟著帳號，換電腦或用手機看都一樣。（[#18](https://github.com/wartw/wolfnet-nas/pull/18)）
- **應用商店**：S3 伺服器、區塊儲存、虛擬機、Docker 容器、無伺服器和 Tailscale 改成需要時才安裝，沒安裝就不顯示也不執行。更新前已經在用的會自動保留，設定和資料不變。解除安裝時預設保留資料。（[#18](https://github.com/wartw/wolfnet-nas/pull/18)）
- **雲端硬碟**：「儲存空間」可以連接 Google 雲端硬碟、OneDrive 和 Dropbox，在網頁登入就好，不用另外執行指令。登入失效時會通知。外部 S3 也移到這裡。（[#18](https://github.com/wartw/wolfnet-nas/pull/18)）
- **小工具**：處理器、記憶體和 SWAP、網路、每個儲存空間、容量、備份狀態和最近事件，各有自己的開關，可以移動和改大小。原本的系統監控小工具會留在原來的位置。（[#18](https://github.com/wartw/wolfnet-nas/pull/18)）
- **Ubuntu 26.04 上的外部 S3**：升級到 26.04 後，外部 S3 的資料夾會被系統的安全規則擋住而連不上，現在可以正常連接，雲端硬碟也一樣。（[#18](https://github.com/wartw/wolfnet-nas/pull/18)）

## 0.7.10

沒有單獨發布，包含在 0.7.11。

- **搜尋記錄**：「記錄」的事件和系統記錄可以用關鍵字、帳號、IP、日期和等級搜尋，會找 NAS 保留的全部記錄，並顯示符合的筆數。（[#14](https://github.com/wartw/wolfnet-nas/pull/14)）
- **記錄的分類**：事件分成登入與安全、儲存空間、備份、更新等 8 類，每一類顯示筆數。更新前的舊記錄也會分好。（[#14](https://github.com/wartw/wolfnet-nas/pull/14)）
- **操作記錄**：新的一頁，只列出每個帳號做了什麼，可以選帳號。（[#14](https://github.com/wartw/wolfnet-nas/pull/14)）
- **S3 連線**：先選服務商。選 AWS S3、Cloudflare R2 或 Vultr 時，端點這類固定的值會自動帶入，只要填區域或帳戶 ID 和兩個金鑰。其他服務選「其他（手動填寫）」。以前建立的連線照常能用。（[#15](https://github.com/wartw/wolfnet-nas/pull/15)）
- **測試 S3 連線**：儲存前就能測試，連不上時用中文說明原因，例如金鑰不正確、區域不對。（[#15](https://github.com/wartw/wolfnet-nas/pull/15)）
- **只開放特定儲存桶的金鑰**：用這種金鑰連 AWS S3 或 Cloudflare R2，也能做版本備份了，儲存桶要先在服務商那裡建立。以前建立的連線要打開編輯並儲存一次才會改用新的方式。（[#15](https://github.com/wartw/wolfnet-nas/pull/15)）
- **系統監控的硬碟**：按組好 RAID 或 ZFS 之後的每個儲存空間分開顯示讀寫速度、曲線和已用容量，不再加成一個數字。系統碟和沒組成儲存空間的硬碟單獨列，每顆實體硬碟的速度在詳細頁。（[#16](https://github.com/wartw/wolfnet-nas/pull/16)）
- **SWAP**：系統監控的記憶體加上 SWAP 的使用量，沒有 SWAP 時寫「未啟用」。（[#16](https://github.com/wartw/wolfnet-nas/pull/16)）
- **系統監控小工具**：放不下時先列有問題的和最忙的儲存空間，並註明還有幾個，拉高小工具就會多列幾個。降級、重建和無法使用會直接標出來。（[#16](https://github.com/wartw/wolfnet-nas/pull/16)）
- **上傳檔案和資料夾**：兩種都能選，也能一起拖進來，資料夾的層級會保留。（[#17](https://github.com/wartw/wolfnet-nas/pull/17)）
- **背景上傳**：關掉檔案視窗也會繼續。電腦在右下角看進度，手機在最上面看，可以取消或重試。登入過期後重新登入，會自動接著傳。（[#17](https://github.com/wartw/wolfnet-nas/pull/17)）
- **同名檔案**：整批只問一次，可以全部取代、全部略過，或只取代不同的。（[#17](https://github.com/wartw/wolfnet-nas/pull/17)）
- **上傳更新檔**：會等其他檔案傳完才更新 NAS。（[#17](https://github.com/wartw/wolfnet-nas/pull/17)）

## 0.7.9

沒有單獨發布，包含在 0.7.11。

0.7.8 在 Ubuntu 26.04 上會更新失敗，並自動改回舊版。請直接更新到 0.7.11。換成 7.0 核心的 Ubuntu 24.04 也一樣。

- **線上更新**：修正 Ubuntu 26.04 無法更新 NAS 主程式。更新程式要裝的一個核心套件在新核心已經沒有了，現在沒有就略過。（[#12](https://github.com/wartw/wolfnet-nas/pull/12)）
- **更新失敗的原因**：顯示真正的錯誤，不再只寫「Reading state information...」。更新記錄也不會再漏掉主程式的更新結果。（[#12](https://github.com/wartw/wolfnet-nas/pull/12)）
- **登入狀態**：更新 NAS 主程式或重新開機後，不用重新登入。從 0.7.8 以前的版本更新這一次，仍然要重新登入。（[#12](https://github.com/wartw/wolfnet-nas/pull/12)）
- **檔案**：修正資料夾和檔案不能雙擊打開。（[#12](https://github.com/wartw/wolfnet-nas/pull/12)）
- **從更新來源安裝**：先寫明從哪一版更新到哪一版，確認後才開始。（[#12](https://github.com/wartw/wolfnet-nas/pull/12)）
- **版本更新說明**：每一版的發布頁寫明改了什麼、來自哪個 PR，以前的版本也補上。（[#12](https://github.com/wartw/wolfnet-nas/pull/12)）
- **更新說明視窗**：更新完成後第一次打開桌面，會列出這次改了什麼，跨好幾版就全部列出。更新失敗並改回舊版時，會告訴管理員原因。（[#13](https://github.com/wartw/wolfnet-nas/pull/13)）
- **有新版時提醒**：自動更新關閉時，有新版會跳出視窗，先看改了什麼，再選「現在更新」或「稍後」。每個帳號每一版只跳一次。（[#13](https://github.com/wartw/wolfnet-nas/pull/13)）
- **隨時看更新說明**：左上角的選單和「更新」頁，都能看每一版改了什麼，包括還沒安裝的新版。（[#13](https://github.com/wartw/wolfnet-nas/pull/13)）
- **自動改回**：新版一直無法執行而自動改回後，不會又自動裝回同一版。（[#13](https://github.com/wartw/wolfnet-nas/pull/13)）

## 0.7.8

已知問題：在 Ubuntu 26.04 上會更新失敗，並自動改回舊版。請直接更新到 0.7.11。

- **桌面圖示**：可以拖動排序，順序跟著帳號，換電腦或用手機看都一樣。（[#7](https://github.com/wartw/wolfnet-nas/pull/7)）
- **從外面連線**：沒有對外 IP 也能用內建的 Tailscale 連回家，頁面會先檢查有沒有對外 IP。（[#8](https://github.com/wartw/wolfnet-nas/pull/8)）
- **重大漏洞清單**：ubuntu.com 逾時的時候，保留已經查到的部分，之後接著查，並寫明是什麼時候的資料。（[#9](https://github.com/wartw/wolfnet-nas/pull/9)）
- **升級 Ubuntu 的進度**：顯示目前階段、進度、經過時間和最新記錄。重新開機後顯示結果。（[#10](https://github.com/wartw/wolfnet-nas/pull/10)）
- **電腦備份**：金鑰失效時只拒絕那一台，不再封鎖整個 IP，並寫明是哪台電腦和怎麼修。（[#11](https://github.com/wartw/wolfnet-nas/pull/11)）

## 0.7.7

沒有單獨發布，包含在 0.7.8。

- **無伺服器環境（實驗性）**：在網頁寫 JavaScript 或 TypeScript，用網址、定時或新檔案觸發，有 KV、D1 和 R2。（[#6](https://github.com/wartw/wolfnet-nas/pull/6)）
- **修正**：加密資料夾解鎖一陣子後鎖不起來；「改回上一版」漏掉外部儲存的元件。（[#6](https://github.com/wartw/wolfnet-nas/pull/6)）

## 0.7.6

沒有單獨發布，包含在 0.7.8。

- **定時開關機**：可以指定日期，只執行一次。過期或執行過的會標示出來。（[#5](https://github.com/wartw/wolfnet-nas/pull/5)）
- **修正**：系統時間突然往後跳時，不再補做中間的關機；新的開機時間設定失敗時，會清掉主機板裡舊的時間。（[#5](https://github.com/wartw/wolfnet-nas/pull/5)）

## 0.7.5

- **系統監控小工具**：可以移動、調整大小和縮小，每個瀏覽器各自記住位置。（[#4](https://github.com/wartw/wolfnet-nas/pull/4)）

## 0.7.4

- **外部 S3 當資料夾**：Amazon S3、Cloudflare R2、MinIO 等可以顯示成共享資料夾裡的一個資料夾，唯讀或可讀寫。（[#3](https://github.com/wartw/wolfnet-nas/pull/3)）
- **版本備份**：先做快照再讀取，備份途中有人改檔也不影響內容。（[#3](https://github.com/wartw/wolfnet-nas/pull/3)）
- **S3 金鑰**：每個儲存桶可以設唯讀或可讀寫，可以停用、設到期日，登入失敗會列入自動封鎖。（[#3](https://github.com/wartw/wolfnet-nas/pull/3)）
- **UPS**：沒有設定時會關閉服務，不再顯示啟動失敗。（[#3](https://github.com/wartw/wolfnet-nas/pull/3)）

## 0.7.3

- **檔案**：右鍵選單、多選、斷線續傳、壓縮和解壓縮、即時更新。（[#2](https://github.com/wartw/wolfnet-nas/pull/2)）
- **首頁**：即時系統監控、左上角選單、首次設定引導、定時開關機。（[#2](https://github.com/wartw/wolfnet-nas/pull/2)）
- **虛擬機**：每顆磁碟可以選儲存空間，之後也能搬移。安裝時有進度視窗。（[#2](https://github.com/wartw/wolfnet-nas/pull/2)）
- **更新**：每小時檢查，自動補裝缺少的套件，可以升級到 Ubuntu 26.04。ISO 改用 26.04。（[#2](https://github.com/wartw/wolfnet-nas/pull/2)）
- **通知**：可以用 Telegram、LINE、Discord 和 Slack。（[#2](https://github.com/wartw/wolfnet-nas/pull/2)）
- **Windows 備份**：下載 EXE 安裝，可以選磁碟。修復分割區太滿時不再失敗。（[#2](https://github.com/wartw/wolfnet-nas/pull/2)）

## 0.7.2

- **防火牆**：ISO 補上少了的 nftables，防火牆會真的擋連線。新增「只允許我的 IP」按鈕。（[#1](https://github.com/wartw/wolfnet-nas/pull/1)）
- **安裝畫面**：顯示網頁安裝的網址。沒有 DHCP 時可以先設定固定 IP。（[#1](https://github.com/wartw/wolfnet-nas/pull/1)）
- **DDNS**：同一個名稱可以放所有網卡的公開 IP。（[#1](https://github.com/wartw/wolfnet-nas/pull/1)）
