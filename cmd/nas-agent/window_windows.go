package main

import (
	"errors"
	"os"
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

func box(text string, flags uint32) int32 {
	t, _ := windows.UTF16PtrFromString(text)
	c, _ := windows.UTF16PtrFromString(appName)
	r, _ := windows.MessageBox(0, t, c, flags|windows.MB_SETFOREGROUND|windows.MB_TOPMOST)
	return r
}

// noConsole closes the black window that a double click opens. A window that a
// person typed the command into has more than one program and stays.
func noConsole() {
	k := windows.NewLazySystemDLL("kernel32.dll")
	var ids [4]uint32
	if n, _, _ := k.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&ids[0])), 4); n == 1 {
		k.NewProc("FreeConsole").Call()
	}
}

// window does the work of a double click: "" is the downloaded program,
// "setup" the same with the rights of an administrator, "remove" comes from
// the list of installed apps. false: there is nothing to do here.
func window(cmd string) bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	code := ""
	if cmd != "remove" {
		b, err := os.ReadFile(self)
		if err != nil {
			return false
		}
		if code, _ = sealed(b); code == "" {
			return false
		}
	}
	noConsole()
	if !windows.GetCurrentProcessToken().IsElevated() {
		q := "要把這台電腦備份到 NAS 嗎？\n\n按「是」之後，Windows 會再問一次是否允許變更，請按「是」。"
		if cmd == "remove" {
			q = "要移除這台電腦的 NAS 備份程式嗎？\n\n已經存在 NAS 上的備份會保留。"
		}
		if box(q, windows.MB_YESNO|windows.MB_ICONQUESTION) != 6 { // IDYES
			return true
		}
		if cmd == "" {
			cmd = "setup"
		}
		verb, _ := windows.UTF16PtrFromString("runas")
		file, _ := windows.UTF16PtrFromString(self)
		arg, _ := windows.UTF16PtrFromString(cmd)
		if err := windows.ShellExecute(0, verb, file, arg, nil, windows.SW_HIDE); err != nil && !errors.Is(err, windows.ERROR_CANCELLED) && !errors.Is(err, syscall.Errno(5)) {
			box("無法用系統管理員權限執行。\n\n"+err.Error(), windows.MB_ICONERROR)
		} else if err != nil {
			box("沒有變更任何東西。要安裝的話，請再開一次並允許變更。", windows.MB_ICONINFORMATION)
		}
		return true
	}
	if cmd == "remove" {
		if err := uninstall(); err != nil {
			box("沒有移除完成。\n\n"+err.Error(), windows.MB_ICONERROR)
			return true
		}
		box("已經移除。NAS 上的備份還在。", windows.MB_ICONINFORMATION)
		return true
	}
	if err := install(code); err != nil {
		t := err.Error()
		if x := trouble(err); x != "" {
			t = x
		} else if strings.Contains(t, "does not answer") {
			t = "連不上 NAS。請確認這台電腦和 NAS 在同一個網路，而且連得到 NAS 的 " + link.Port + " 連接埠。\n\n" + t
		}
		box("沒有安裝完成。\n\n"+t, windows.MB_ICONERROR)
		return true
	}
	box("安裝完成，這台電腦已經連上 NAS。\n\n會依照 NAS 上設定的時間自動備份，這個下載的檔案可以刪除。", windows.MB_ICONINFORMATION)
	return true
}

// listApp puts the program into the list of installed apps, where it can be removed.
func listApp() {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, appKey, registry.SET_VALUE)
	if err != nil {
		return
	}
	defer k.Close()
	for n, v := range map[string]string{"DisplayName": appName, "Publisher": "Wolfnet NAS", "UninstallString": `"` + agentExe + `" remove`, "DisplayIcon": agentExe} {
		k.SetStringValue(n, v)
	}
	k.SetDWordValue("NoModify", 1)
	k.SetDWordValue("NoRepair", 1)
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
