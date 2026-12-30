package main

import (
	"net"
	"regexp"
	"slices"
	"strings"
)

// Every event belongs to one category. New events carry it; for those that an
// older version wrote it is worked out from the text when they are read. The
// file itself is never rewritten, because an update that fails goes back to a
// program that only knows the text.

const (
	catSecurity = "security"
	catStorage  = "storage"
	catShare    = "share"
	catBackup   = "backup"
	catUpdate   = "update"
	catApp      = "app"
	catNet      = "net"
	catSystem   = "system"
)

var logCats = []string{catSecurity, catStorage, catShare, catBackup, catUpdate, catApp, catNet, catSystem}

// How the text begins. The longest match counts, so the order does not matter.
// What people named themselves stands between 「 and 」 and is left out first.
var catStarts = startsOf(map[string]string{
	catSecurity: "鎖定 root|沒有鎖定 root|把自己的帳號|把帳號|把群組|儲存帳號|刪除帳號|儲存群組|刪除群組|加入網域|離開網域|已加入網域|已離開網域|網域帳號|舊 NAS 有加入網域|" +
		"變更所有人的服務權限|變更防火牆|防火牆|變更自動封鎖|封鎖 |解除封鎖|關閉勒索偵測|開啟勒索偵測|疑似勒索軟體|檔案內容的勒索偵測|建立第一個管理員|" +
		"在 NAS 的螢幕前重設了管理員|在 NAS 的螢幕前關閉了防火牆|在救援模式重設了管理員|帳號 ",
	catStorage: "建立儲存空間|在系統碟建立儲存空間|把系統碟的剩餘空間|把剩餘空間交給系統|刪除儲存空間|加回儲存空間|變更加密密碼|變更自動檢查|檢查資料|檢查所有資料|最佳化|定期檢查資料|定期最佳化|繼續檢查|更換系統硬碟|系統硬碟|" +
		"變更硬碟風險門檻|硬碟 |更換硬碟|加入熱備援|加入 SSD 快取|開機分割區|升級成|降級成|擴充成|新增副本|新增硬碟|新增一組|移除副本|移除硬碟|移除一組|搬到新硬碟|繼續變更",
	catShare: "建立共享資料夾|修改共享資料夾|刪除共享資料夾|套用「」的權限|套用檔案服務設定|變更檔案服務設定|變更 S3 |S3 金鑰|變更儲存桶|外部資料夾|開始登入雲端硬碟|登入雲端硬碟|雲端連線|分享 |上鎖 |" +
		"「」自動上鎖|「」無法保留檔案的先前版本|「」的操作記錄|變更 SAN |建立 LUN|刪除 LUN|儲存 SAN |查看 SAN |移除 SAN |啟動區塊儲存",
	catBackup: "排程「」|還原備份|還原快照|備份|刪除「」的備份|刪除「」和它的全部備份|還原「」的磁碟檔|還原「」的快照|還原電腦|電腦「」|有電腦用「」的代號連接備份|有程式用失效的網址要求備份|" +
		"有一台 NAS 不認得的電腦|整理電腦|儲存電腦|刪除電腦|下載電腦|重新產生備份電腦|產生還原整台電腦|變更啟動備份的網址|儲存排程|查看備份密碼|建立新的復原金鑰|" +
		"「」的密碼沒有存進復原資料|NAS 的設定沒有備份|接回舊 NAS|已接回舊 NAS",
	catUpdate: "變更自動更新設定|開始升級|從更新來源安裝|上傳 NAS 主程式|從 USB |改回上一版|沒有改回上一版|NAS 主程式|開始更新|更新 |更新沒有完成|檢查更新|已更新 |Ubuntu |升級前已把套件來源|" +
		"查不到 Ubuntu|為了讓系統核心|在救援模式把 NAS 主程式|在救援模式安裝了|完成救援模式安裝的更新|在 NAS 的螢幕前選擇從 USB 更新|系統少了 NAS 需要的套件|已自動補裝|補裝缺少的套件|這些套件有重大漏洞|已移除舊核心|核心更新|核心 ",
	catApp: "安裝 |安裝模組|解除安裝|「」已安裝，但沒有接回|模組「」|安裝應用程式|應用程式 |修改並重新部署|重新部署|部署容器|在容器 |下載映像檔|加入映像檔|啟動 |停止 |重新啟動 |移除 |函式「」|儲存函式|啟動函式|停止函式|更換函式|刪除函式|還原函式|" +
		"虛擬機|安裝虛擬機|儲存虛擬機|匯入虛擬機|匯出虛擬機|複製虛擬機|搬移虛擬機|搬移「」的磁碟|建立虛擬機|還原虛擬機|刪除虛擬機|開啟裝置直通|變更裝置|安裝顯示卡|NVIDIA |開啟虛擬機",
	catNet: "變更網路設定|確認網路設定|套用網路設定|調整網路設定|新的網路設定|網路埠|把網路改回|在 NAS 的螢幕前把網路改回|在救援模式把網路改回|變更代理|儲存代理|刪除代理|儲存連接埠轉發|刪除連接埠轉發|" +
		"儲存 DDNS|刪除 DDNS|DDNS |開啟 Tailscale|關閉 Tailscale|重新登入 Tailscale|登出 Tailscale|Tailscale|NAS 已連上 Tailscale|申請憑證|上傳憑證|更新憑證|變更預設憑證|刪除憑證|憑證 ",
	catSystem: "重新開機|關機|系統啟動|變更定時開關機|定時|到了設定的|無法記下|還在「」|變更系統設定|套用系統設定|變更時間設定|變更 UPS |UPS |讀不到 UPS|停電|電力已恢復|製作救援 USB|" +
		"救援模式沒有設定完成|無法把記錄送到|診斷報告|SWAP |開啟 SWAP|關閉 SWAP",
})

// What else tells, for texts that begin with a name. The first match counts.
var catHints = []struct{ word, cat string }{
	{" 次，已自動封鎖", catSecurity}, {"失敗，已封鎖", catSecurity}, {" 登入", catSecurity}, {" 鎖定了 root", catSecurity}, {" 的網路資料夾密碼沒有設定成功", catSecurity},
	{"錯誤備份金鑰", catBackup}, {" 把 NAS 主程式改回上一版", catUpdate}, {" 下載了診斷報告", catSystem}, {" 建立 S3 金鑰", catShare},
	{" 的顯示卡設定", catApp}, {" 的直通保留", catApp}, {" 的硬碟", catStorage}, {" 的磁碟陣列", catStorage},
	{" 已恢復正常", catStorage}, {" 正在重建", catStorage}, {" 已降級", catStorage}, {" 已使用超過 ", catStorage}, {" 檢查完成：", catStorage}, {" 沒有完成檢查：", catStorage},
	{" 少了硬碟", catStorage}, {"新的系統硬碟", catStorage}, {" 缺少的硬碟", catStorage}, {"又少了硬碟", catStorage}, {" 沒有掛載成功", catStorage}, {" 變更完成", catStorage}, {" 的變更：", catStorage}, {" 的擴充：", catStorage}, {" 無法使用：", catStorage},
}

// The conditions that alert reports. Some have a text that is only an error of
// another program, so the key decides.
var alertCats = startsOf(map[string]string{
	catSecurity: "domain|content|rootlock",
	catStorage:  "vol:|full:|smart:|boot|sysdisk",
	catShare:    "cloud-|login-|clock:|lock:|oplog:|ver:|s3key-",
	catBackup:   "host-|hostold-|hosttidy-|hostport|settings:",
	catUpdate:   "update|selfupdate|release|cve|pkgs|room|initrd",
	catApp:      "fn-|fnwatch-|vmsnap:",
	catNet:      "gateway|cert:|tail",
	catSystem:   "rtc|off|syslog|swap",
})

type catStart struct{ text, cat string }

func startsOf(m map[string]string) []catStart {
	l := []catStart{}
	for c, t := range m {
		for _, s := range strings.Split(t, "|") {
			l = append(l, catStart{s, c})
		}
	}
	slices.SortFunc(l, func(a, b catStart) int {
		if d := len(b.text) - len(a.text); d != 0 {
			return d
		}
		return strings.Compare(a.text, b.text)
	})
	return l
}

func startCat(l []catStart, s string) string {
	for _, x := range l {
		if strings.HasPrefix(s, x.text) {
			return x.cat
		}
	}
	return ""
}

// withoutNames empties what stands between 「 and 」. A name can hold such
// marks itself, so an opening one inside belongs to the name.
func withoutNames(s string) string {
	if !strings.Contains(s, "「") {
		return s
	}
	var b strings.Builder
	deep := 0
	for _, r := range s {
		switch {
		case r == '「':
			if deep++; deep == 1 {
				b.WriteString("「」")
			}
		case r == '」' && deep > 0:
			deep--
		case deep == 0:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// textCat works out the category from a text without the account in front. It
// returns "" when nothing fits.
func textCat(msg string) string {
	s := withoutNames(msg)
	if c := startCat(catStarts, s); c != "" {
		return c
	}
	if t, ok := strings.CutPrefix(s, "開始"); ok { // the title of a job
		if c := startCat(catStarts, t); c != "" {
			return c
		}
	}
	for _, h := range catHints {
		if strings.Contains(s, h.word) {
			return h.cat
		}
	}
	return ""
}

var (
	reWho  = regexp.MustCompile(`^([a-z0-9][a-z0-9._-]{0,63})（([0-9A-Fa-f.:]{2,45}(?:%[A-Za-z0-9._-]{1,20})?)）(.*)$`)
	reFrom = regexp.MustCompile(`^([a-z0-9][a-z0-9._-]{0,63}) 從 ([0-9A-Fa-f.:]{2,45}(?:%[A-Za-z0-9._-]{1,20})?) 登入$`)
	reDid  = regexp.MustCompile(`^([a-z][a-z0-9._-]{0,63}) (?:下載了診斷報告|鎖定了 root|把 NAS 主程式改回上一版 .*)$`)
)

// fill adds what an older version did not write down.
func (e *Event) fill() {
	what := e.Msg
	if e.User == "" {
		if m := reWho.FindStringSubmatch(e.Msg); m != nil && isIP(m[2]) {
			e.User, e.IP, what = m[1], m[2], m[3]
		} else if m := reFrom.FindStringSubmatch(e.Msg); m != nil && isIP(m[2]) {
			e.User, e.IP = m[1], m[2]
		} else if m := reDid.FindStringSubmatch(e.Msg); m != nil {
			e.User = m[1]
		}
	} else {
		what = strings.TrimPrefix(what, e.User+"（"+e.IP+"）")
	}
	if !slices.Contains(logCats, e.Cat) {
		if e.Cat = textCat(what); e.Cat == "" {
			e.Cat = catSystem
		}
	}
}

func isIP(s string) bool {
	a, _, _ := strings.Cut(s, "%")
	return net.ParseIP(a) != nil
}
