package main

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc/mgr"
)

func listen(a string) (net.Listener, error) { return net.Listen("tcp", a) }
func stopForTest() error                    { return stopService() }
func resticRuns() bool {
	o, _ := exec.Command("tasklist", "/fi", "imagename eq restic.exe", "/nh").Output()
	return strings.Contains(string(o), "restic.exe")
}
func traces() []string { return []string{filepath.Dir(program), confDir, stateDir} }

func withService(fn func(*mgr.Service) error) error {
	m, s, err := openService()
	if err != nil || s == nil {
		return errors.Join(err, errors.New("no service"))
	}
	defer m.Disconnect()
	defer s.Close()
	return fn(s)
}

func values(t *testing.T) string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, appKey, registry.QUERY_VALUE)
	if err != nil {
		t.Error(err)
		return ""
	}
	defer k.Close()
	var l []string
	ns, _ := k.ReadValueNames(0)
	slices.Sort(ns)
	for _, n := range ns {
		s, _, _ := k.GetStringValue(n)
		l = append(l, n+"="+s)
	}
	return strings.Join(l, "\n")
}

// updated: a program from before 0.7.12 stood there without a way to repair it.
func (l *live) updated() {
	v := values(l.t)
	l.t.Log("\n" + v)
	l.has(v, `ModifyPath="`+program+`"`, "DisplayVersion=9.9.9", "DisplayName="+appName)
	if strings.Contains(v, "NoModify") {
		l.t.Error("Windows does not offer to change it")
	}
	if !exists(spareFile()) {
		l.t.Error("no second copy of the settings")
	}
}

var breakages = []breakage{
	{"the service is disabled", func() error {
		return errors.Join(withService(func(s *mgr.Service) error {
			c, err := s.Config()
			if err == nil {
				c.StartType = mgr.StartDisabled
				err = s.UpdateConfig(c)
			}
			return err
		}), stopService())
	}, false, "[已修好] 備份服務", false},
	{"the service runs something else", func() error {
		return withService(func(s *mgr.Service) error {
			c, err := s.Config()
			if err == nil {
				c.BinaryPathName = `C:\Windows\System32\nothing.exe`
				err = s.UpdateConfig(c)
			}
			return err
		})
	}, false, "[已修好] 備份服務", false},
	{"the service is gone", func() error {
		return errors.Join(stopService(), withService(func(s *mgr.Service) error { return s.Delete() }))
	}, false, "[已修好] 備份服務", false},
	{"the entry in the list is gone", func() error { return registry.DeleteKey(registry.LOCAL_MACHINE, appKey) }, false, "[已修好] 已安裝的應用程式清單", true},
}

func allShadows(t *testing.T) string {
	t.Helper()
	o, err := power(context.Background(), `(Get-CimInstance Win32_ShadowCopy).ID -join ' '`)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// system: snapshots that a cut-off backup leaves, and the windows.
func (l *live) system() {
	t := l.t
	l.has(values(t), "ModifyPath=")
	other, err := power(context.Background(), `(Invoke-CimMethod -ClassName Win32_ShadowCopy -MethodName Create -Arguments @{Volume='`+systemDrive()+`\'; Context='ClientAccessible'}).ShadowID`)
	if err != nil {
		t.Fatal("this computer makes no snapshots: ", err)
	}
	t.Log("a snapshot of somebody else: ", other)
	l.backup("s1")
	mine := strings.Fields(strings.TrimSpace(readAll(shadowFile())))
	t.Log("snapshots of the backup: ", mine)
	if a := allShadows(t); len(mine) == 0 || !strings.Contains(a, mine[0]) {
		t.Fatal("no snapshot was noted", a)
	}
	t.Log("---- the service is killed in the middle")
	if out, err := exec.Command("taskkill", "/f", "/im", "nas-agent.exe").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	l.n.set(func() { l.n.run = "" })
	wait(t, "the next start deletes them", 90*time.Second, func() bool {
		a := allShadows(t)
		return !slices.ContainsFunc(mine, func(s string) bool { return strings.Contains(a, s) }) && !resticRuns()
	})
	t.Log("---- the service is stopped in the middle")
	l.backup("s2")
	mine = strings.Fields(readAll(shadowFile()))
	t0 := time.Now()
	if err := stopService(); err != nil {
		t.Error(err)
	}
	t.Log("stopped in ", time.Since(t0))
	if a := allShadows(t); len(mine) == 0 || slices.ContainsFunc(mine, func(s string) bool { return strings.Contains(a, s) }) || exists(shadowFile()) {
		t.Error("snapshots are left", mine, a)
	}
	l.do(true, program, "repair")
	wait(t, "the backup starts again", 2*time.Minute, resticRuns)
	l.n.set(func() { l.n.run = "" })
	stopService()
	if a := allShadows(t); !strings.Contains(a, other) {
		t.Error("the snapshot of somebody else is gone")
	}
	power(context.Background(), `Get-CimInstance Win32_ShadowCopy | Where-Object ID -eq '`+other+`' | Remove-CimInstance`)
	l.do(true, program, "repair")
	l.windows()
}

func readAll(f string) string { b, _ := os.ReadFile(f); return string(b) }

// ---- the windows, pressed like a person would ----

func findWindow() (h uintptr) {
	h, _, _ = user32.NewProc("FindWindowW").Call(uintptr(unsafe.Pointer(wide("#32770"))), uintptr(unsafe.Pointer(wide(appName))))
	return h
}

func visible(h uintptr) bool {
	r, _, _ := user32.NewProc("IsWindowVisible").Call(h)
	return r != 0
}

// text reads all that stands in a window, with the reader for blind people that Windows has.
func (l *live) text(h uintptr) string {
	o, err := power(context.Background(), `[Console]::OutputEncoding=[Text.Encoding]::UTF8; Add-Type -AssemblyName UIAutomationClient,UIAutomationTypes; `+
		`$w=[Windows.Automation.AutomationElement]::FromHandle([IntPtr]`+itoa(h)+`); $w.FindAll('Descendants',[Windows.Automation.Condition]::TrueCondition) | ForEach-Object { $_.Current.ControlType.ProgrammaticName + ': ' + $_.Current.Name }`)
	if err != nil {
		return "" // it closed just now
	}
	return o
}

// fits: a task dialog has no scroll bar, so all of it has to be on the screen.
func (l *live) fits(h uintptr) {
	l.t.Helper()
	var r, a windows.Rect
	user32.NewProc("GetWindowRect").Call(h, uintptr(unsafe.Pointer(&r)))
	user32.NewProc("SystemParametersInfoW").Call(0x30, 0, uintptr(unsafe.Pointer(&a)), 0) // SPI_GETWORKAREA
	dpi, _, _ := user32.NewProc("GetDpiForWindow").Call(h)
	w, t := int(r.Right-r.Left), int(r.Bottom-r.Top)
	l.t.Logf("%d x %d on %d x %d, %d dpi", w, t, a.Right-a.Left, a.Bottom-a.Top, dpi)
	if w < 200 || r.Left < a.Left || r.Top < a.Top || r.Right > a.Right || r.Bottom > a.Bottom {
		l.t.Error("the window is not whole on the screen")
	}
}

func itoa(h uintptr) string { return strconv.FormatUint(uint64(h), 10) }

func (l *live) shot(name string) {
	d := os.Getenv("NAS_SHOTS")
	if d == "" {
		return
	}
	if _, err := power(context.Background(), `Add-Type -AssemblyName System.Windows.Forms,System.Drawing; $b=[Windows.Forms.SystemInformation]::VirtualScreen; $i=New-Object Drawing.Bitmap $b.Width,$b.Height; [Drawing.Graphics]::FromImage($i).CopyFromScreen($b.Location,[Drawing.Point]::Empty,$b.Size); $i.Save('`+filepath.Join(d, name+".png")+`')`); err != nil {
		l.t.Log("no picture: ", err)
	}
}

// next waits for a window that differs from the last one, and is not the one that only shows progress.
func (l *live) next(name string, says ...string) uintptr {
	l.t.Helper()
	var h uintptr
	var s string
	for end := time.Now().Add(time.Minute); ; time.Sleep(500 * time.Millisecond) {
		if h = findWindow(); h != 0 && visible(h) {
			if s = l.text(h); strings.Contains(s, says[0]) {
				break
			}
		}
		if time.Now().After(end) {
			l.shot("missing-" + name)
			l.t.Fatalf("no window that says %s, but %d: %s\ninstalled: %v", says[0], h, s, installed())
		}
	}
	l.t.Logf("---- %s\n%s", name, s)
	l.has(s, says...)
	l.fits(h)
	l.shot(name)
	return h
}

func press(h uintptr, id int) {
	user32.NewProc("PostMessageW").Call(h, 0x400+102, uintptr(id), 0)
}

func (l *live) start(f string, a ...string) *exec.Cmd {
	c := exec.Command(f, a...)
	if err := c.Start(); err != nil {
		l.t.Fatal(err)
	}
	return c
}

func (l *live) ends(c *exec.Cmd) {
	l.t.Helper()
	end := make(chan error, 1)
	go func() { end <- c.Wait() }()
	select {
	case err := <-end:
		if err != nil {
			l.t.Error(err)
		}
	case <-time.After(time.Minute):
		l.t.Error("the window does not end")
		c.Process.Kill()
	}
}

func (l *live) windows() {
	t := l.t
	t.Log("---- the installed program: test, copy, repair")
	c := l.start(program)
	h := l.next("menu-installed", "已經安裝", "修復", "測試", "解除安裝")
	press(h, 103)
	h = l.next("test", "可以", "[正常] 連線")
	press(h, 201)
	l.next("copied", "已經複製")
	if s, err := power(context.Background(), `[Console]::OutputEncoding=[Text.Encoding]::UTF8; Get-Clipboard -Raw`); err != nil || !strings.Contains(s, "[正常] 連線") || strings.Contains(s, l.n.code("t2")) {
		t.Error("clipboard: ", s, err)
	}
	l.n.set(func() { l.n.diags = nil })
	press(h, 203)
	l.next("sent", "已經傳給 NAS")
	l.told("asked")
	press(h, 102)
	h = l.next("repair", "沒有發現")
	press(h, closeID)
	l.ends(c)

	t.Log("---- a broken one")
	stopService()
	os.Remove(program)
	c = l.start(l.setup)
	h = l.next("menu-broken", "不完整", "重新安裝", "修復", "測試", "解除安裝")
	press(h, 103)
	h = l.next("test-broken", "要處理")
	press(h, 102)
	h = l.next("repair-broken", "修好了")
	press(h, closeID)
	l.ends(c)

	t.Log("---- removed from the list of installed apps, the way Windows starts it")
	c = l.start(program, "remove")
	h = l.next("sure", "要移除")
	press(h, closeID)
	l.ends(c)
	if !installed() {
		t.Fatal("removed without a yes")
	}
	// Hidden, like after the question of Windows.
	if err := windows.ShellExecute(0, wide("runas"), wide(program), wide("remove yes"), nil, windows.SW_HIDE); err != nil {
		t.Fatal(err)
	}
	h = l.next("removed", "已經從這台電腦移除")
	press(h, closeID)
	wait(t, "the window goes", 10*time.Second, func() bool { return findWindow() == 0 })
	l.clean()

	t.Log("---- a new computer, opened without the rights of an administrator")
	if out, err := exec.Command("runas", "/trustlevel:0x20000", l.setup).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	h = l.next("menu-no-rights", "還沒安裝", "安裝", "測試")
	press(h, 101)
	// This Windows has no question to ask, so the rights do not come.
	h = l.next("no-rights", "沒有系統管理員權限")
	press(h, closeID)
	wait(t, "the window goes", 10*time.Second, func() bool { return findWindow() == 0 })
	if installed() {
		t.Error("installed without the rights")
	}
	c = l.start(l.setup)
	h = l.next("menu-new", "還沒安裝", "安裝", "測試")
	press(h, 101)
	h = l.next("installed", "安裝完成")
	press(h, closeID)
	l.ends(c)
	if out, err := exec.Command("runas", "/trustlevel:0x20000", l.app).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	h = l.next("menu-installed-no-rights", "已經安裝", "修復")
	press(h, closeID)
	wait(t, "the window goes", 10*time.Second, func() bool { return findWindow() == 0 })
	c = l.start(l.app)
	h = l.next("menu-no-code", "已經安裝", "修復")
	press(h, closeID)
	l.ends(c)
}
