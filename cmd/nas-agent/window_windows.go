package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"nasos/internal/link"
)

const (
	appName = "NAS 備份"
	appKey  = `SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\WolfnetNASBackup`
)

// noConsole closes the black window that a double click opens. A window that a
// person typed the command into has more than one program and stays.
func noConsole() {
	var ids [4]uint32
	if n, _, _ := kernel32.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&ids[0])), 4); n == 1 {
		kernel32.NewProc("FreeConsole").Call()
	}
}

// What a person can choose. The words are also what the program is started
// with to get the rights of an administrator; "remove" stands in the list of
// installed apps since the first version.
var jobs = []struct {
	id         int
	cmd, label string
}{
	{101, "setup", ""},
	{102, "fix", "修復\n檢查服務、程式檔和設定，把壞掉或缺少的部分補好。NAS 上的備份會接著用。"},
	{103, "check", "測試\n檢查現在能不能備份，並說明要怎麼處理。不會更改資料，也不會真的備份。"},
	{104, "remove", "解除安裝\n從這台電腦移除備份程式。已經存在 NAS 上的備份會保留。"},
}

// window does the work of a double click: "" shows what can be done, the
// others are the choices. false: there is nothing to do here.
func window(cmd string) bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	code := ownCode()
	noConsole()
	agreed := len(os.Args) > 2 && os.Args[2] == "yes" // in the window before the question of Windows
	up := admin() == nil                              // what counts is what Windows lets us do
	if cmd == "" {
		if cmd = choose(code, up); cmd == "" {
			return true
		}
		agreed = cmd != "remove"
	}
	if cmd == "remove" && !agreed && !sure(up) {
		return true
	}
	if !up {
		if agreed && len(os.Args) > 2 {
			tell(iconError, "沒有系統管理員權限", "請用可以管理這台電腦的帳號再試一次。")
			return true
		}
		elevate(self, cmd)
		return true
	}
	for cmd != "" {
		cmd = do(cmd, code)
	}
	return true
}

// choose shows what makes sense on this computer.
func choose(code string, up bool) string {
	l := lookHere()
	d := dialog{links: true, head: "這台電腦還沒安裝 NAS 備份"}
	switch {
	case code == "" && !l.any():
		tell(iconInfo, "這個檔案沒有連接 NAS 的設定", "請在 NAS 的「其他電腦」按「新增」，下載這台電腦專用的安裝程式。\n\n已經加過的電腦，請按它的「更多」，再選「重新安裝備份程式」。")
		return ""
	case l.any() && l.service && l.program && l.running:
		d.head, d.text = "這台電腦已經安裝 NAS 備份", "備份服務執行中。"
	case l.any():
		d.head, d.text = "這台電腦的 NAS 備份不完整", "備份服務沒有在執行，或是缺少檔案，建議先修復。"
	default:
		d.text = "安裝後會依照 NAS 上設定的時間自動備份。"
	}
	d.def = 102
	for _, j := range jobs {
		switch j.cmd {
		case "setup":
			if code == "" {
				continue
			}
			j.label = "安裝\n把這台電腦連接到 NAS，開始自動備份。"
			d.def = j.id
			if l.any() {
				j.label = "重新安裝\n改用這個檔案裡的設定，重新連接 NAS。"
				d.def = 102
			}
		case "fix", "remove":
			if !l.any() {
				continue
			}
		}
		d.buttons = append(d.buttons, button{j.id, j.label, !up})
	}
	id := d.show()
	if id == 0 {
		box("這個版本的 Windows 沒辦法顯示選單。請用系統管理員身分開啟 PowerShell，執行這個檔案並加上 install、repair、test 或 uninstall。")
	}
	for _, j := range jobs {
		if j.id == id {
			return j.cmd
		}
	}
	return ""
}

func sure(up bool) bool {
	d := dialog{icon: iconWarn, head: "要移除這台電腦的 NAS 備份程式嗎？", text: "會移除備份服務、程式、設定和備份用的快照，正在進行的備份也會停止。\n\n已經存在 NAS 上的備份會保留。", def: closeID,
		buttons: []button{{id: yesID, label: "移除", admin: !up}, {id: closeID, label: "取消"}}}
	return d.show() == yesID
}

// elevate starts the program again with the rights of an administrator.
func elevate(self, cmd string) {
	err := windows.ShellExecute(0, wide("runas"), wide(self), wide(cmd+" yes"), nil, windows.SW_HIDE)
	switch {
	case err == nil:
	case errors.Is(err, windows.ERROR_CANCELLED), errors.Is(err, syscall.Errno(5)):
		tell(iconInfo, "沒有變更任何東西", "要繼續的話，請再開一次，並在 Windows 詢問時允許變更。")
	default:
		tell(iconError, "無法用系統管理員權限執行", err.Error())
	}
}

// do does one thing and says how it went. next is what the person wants then.
func do(cmd, code string) (next string) {
	switch cmd {
	case "setup":
		if code == "" {
			tell(iconError, "這個檔案沒有連接 NAS 的設定", noCode())
			return ""
		}
		var err error
		during("正在安裝", "正在連接 NAS 並設定備份服務。", func() { err = install(code) })
		if err != nil {
			t := trouble(err)
			var away *noAnswer
			if t == "" && errors.As(err, &away) {
				t = unreached(away.err)
			} else if t == "" {
				t = err.Error()
			}
			tell(iconError, "沒有安裝完成", t)
			return ""
		}
		return result(iconInfo, "安裝完成，這台電腦已經連上 NAS", "會依照 NAS 上設定的時間自動備份。\n\n以後要測試、修復或移除，請打開 Windows 設定裡已安裝的應用程式，在「"+appName+"」按「修改」。這個下載的檔案可以刪除。", nil, button{id: 103, label: "測試"})
	case "fix":
		var r *report
		var d link.Diag
		during("正在檢查和修復", "通常不到一分鐘。正在進行的備份如果需要停止，之後會自動重新開始。", func() { r = repair(code); d = diagnose("asked", nil, code, r) })
		return result(iconOf(r), r.head(), r.lines(), &outcome{r, d, code}, button{id: 103, label: "測試"})
	case "check":
		var r *report
		var d link.Diag
		during("正在測試", "正在檢查連線、權限、磁碟和 NAS 的空間。不會更改資料。", func() { r = examine(code); d = diagnose("asked", nil, code, r) })
		more := button{id: 102, label: "修復"}
		if !installed() {
			more = button{}
			if code != "" && r.count(wrong) == 0 {
				more = button{id: 101, label: "安裝"}
			}
		}
		return result(iconOf(r), r.head(), r.lines(), &outcome{r, d, code}, more)
	case "remove":
		var left []string
		var err error
		during("正在移除", "正在停止備份服務並刪除檔案。", func() { left, err = uninstall() })
		if err != nil {
			tell(iconError, "沒有移除完成", err.Error()+"\n\n請重新開機後再試一次。")
			return ""
		}
		tell(iconInfo, "已經從這台電腦移除", strings.Join(append([]string{"NAS 上的備份還在。不再需要的話，請到 NAS 的「其他電腦」刪除。"}, left...), "\n\n"))
	}
	return ""
}

func iconOf(r *report) uintptr {
	switch {
	case r.count(wrong) > 0:
		return iconError
	case r.count(note) > 0:
		return iconWarn
	}
	return iconInfo
}

// outcome is what a person can hand to somebody who helps.
type outcome struct {
	*report
	diag link.Diag
	code string
}

// result shows an end that a person may want to keep, or to go on from.
func result(icon uintptr, head, text string, r *outcome, more button) (next string) {
	const copyID, saveID, sendID = 201, 202, 203
	d := dialog{icon: icon, head: head, text: strings.ReplaceAll(text, "\n[", "\n\n["), def: closeID}
	if more.id != 0 {
		d.buttons = append(d.buttons, more)
	}
	if r != nil {
		d.buttons = append(d.buttons, button{id: sendID, label: "傳給 NAS"}, button{id: saveID, label: "存成檔案"}, button{id: copyID, label: "複製結果"})
		d.foot = "找不到原因時，可以把完整的診斷資料傳給 NAS，或存成檔案給幫忙的人。裡面有系統、磁碟、網路和備份程式的記錄，沒有金鑰和你的檔案名稱。"
	}
	d.buttons = append(d.buttons, button{id: closeID, label: "關閉"})
	sent := make(chan string, 1)
	d.tick = func(hwnd uintptr) {
		select {
		case s := <-sent:
			setText(hwnd, 2, s)
			enable(hwnd, sendID, true)
		default:
		}
	}
	d.press = func(hwnd uintptr, id int) bool {
		switch id {
		case copyID:
			if s := "已經複製，可以貼到信件或訊息裡。"; copyText(hwnd, strings.ReplaceAll(r.text(), "\n", "\r\n")) {
				setText(hwnd, 2, s)
			} else {
				setText(hwnd, 2, "沒有複製成功，請再按一次。")
			}
		case sendID:
			setText(hwnd, 2, "正在傳送…")
			enable(hwnd, sendID, false)
			go func() { s, _ := handOver(r.diag, r.code); sent <- s }()
		case saveID:
			name := fmt.Sprintf("NAS備份診斷-%s.txt", r.at.Format("20060102-1504"))
			if f, err := saveText(hwnd, name, r.diag.Text()); err != nil {
				setText(hwnd, 2, "沒有存成功："+err.Error())
			} else if f != "" {
				setText(hwnd, 2, "已經存成 "+filepath.Base(f)+"。")
			}
		default:
			return false
		}
		return true
	}
	id := d.show()
	for _, j := range jobs {
		if j.id == id {
			return j.cmd
		}
	}
	return ""
}

// showRefused says it in the list of installed apps, because a service has no
// window. That is also where the person goes to remove the program.
func showRefused(on bool) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, appKey, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	n := appName
	if on {
		n += "（金鑰已失效，沒有在備份）"
	}
	k.SetStringValue("DisplayName", n)
}
