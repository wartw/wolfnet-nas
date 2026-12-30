package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"nasos/internal/link"
)

// ---- installing, mending and removing ----

// doRepair is what a person does about it.
const doRepair = "請選「修復」"

const stampLog = true

var ourPlaces = []string{filepath.Dir(confDir), filepath.Dir(program), `C:\Windows\System32`}

func serviceLog() []string {
	f, err := os.Open(filepath.Join(stateDir, "agent.log"))
	if err != nil {
		return nil
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > 128<<10 {
		f.Seek(-128<<10, 2)
	}
	b, _ := io.ReadAll(f)
	return strings.Split(strings.TrimSpace(strings.ToValidUTF8(string(b), "")), "\n")
}

// facts are what else may matter about the system.
func facts() (r []string) {
	add := func(n, f string, a ...any) { r = append(r, n+"："+fmt.Sprintf(f, a...)) }
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE); err == nil {
		for _, n := range []string{"DisplayVersion", "EditionID", "InstallationType"} {
			if s, _, err := k.GetStringValue(n); err == nil {
				add(n, "%s", s)
			}
		}
		if n, _, err := k.GetIntegerValue("UBR"); err == nil {
			add("更新版次", "%d", n)
		}
		k.Close()
	}
	add("已開機", "%s", ago(int(windows.DurationSinceBoot().Seconds())))
	var m struct {
		size, load                                       uint32
		total, free, pages, freePages, virt, freeVirt, x uint64
	}
	m.size = uint32(unsafe.Sizeof(m))
	if ok, _, _ := kernel32.NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&m))); ok != 0 {
		add("記憶體", "%s，可用 %s", gb(int64(m.total)), gb(int64(m.free)))
	}
	add("系統管理員權限", "%v", admin() == nil)
	l := lookHere()
	add("安裝狀態", "服務 %v、執行中 %v、程式檔 %v、資料夾 %v、已安裝清單 %v", l.service, l.running, l.program, l.folder, l.entry)
	if m, s, err := openService(); err == nil {
		if s != nil {
			if c, err := s.Config(); err == nil {
				add("服務設定", "啟動類型 %d，帳號 %s，命令 %s", c.StartType, c.ServiceStartName, c.BinaryPathName)
			}
			if q, err := s.Query(); err == nil {
				add("服務狀態", "%d，結束代碼 %d，服務代碼 %d", q.State, q.Win32ExitCode, q.ServiceSpecificExitCode)
			}
			s.Close()
		}
		m.Disconnect()
	}
	for _, s := range []string{"VSS", "swprv"} {
		if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+s, registry.QUERY_VALUE); err == nil {
			v, _, _ := k.GetIntegerValue("Start")
			k.Close()
			add(s+" 的啟動類型", "%d", v)
		}
	}
	if n, err := power(timeout(time.Minute), `(Get-CimInstance Win32_ShadowCopy | Measure-Object).Count`); err == nil {
		add("現有的快照", "%s 個，備份程式留下 %d 個", n, len(readShadows()))
	} else {
		add("現有的快照", "讀不到：%s", err)
	}
	return r
}

func command() string { return `"` + program + `" run` }

func admin() error {
	m, err := mgr.Connect()
	if err != nil {
		return errors.New("需要系統管理員權限。用指令的話，請用系統管理員身分開啟 PowerShell 再執行。")
	}
	m.Disconnect()
	return nil
}

// look is what everybody may see of the installation.
type look struct {
	service, running       bool
	program, folder, entry bool
}

func (l look) any() bool { return l.service || l.program || l.folder || l.entry }

func lookHere() (l look) {
	l.program, l.folder = exists(program), exists(stateDir) // the other folder may hold what the owner put there
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, appKey, registry.QUERY_VALUE); err == nil {
		k.Close()
		l.entry = true
	}
	m, err := windows.OpenSCManager(nil, nil, windows.SC_MANAGER_CONNECT)
	if err != nil {
		return l
	}
	defer windows.CloseServiceHandle(m)
	n, _ := windows.UTF16PtrFromString(svcName)
	s, err := windows.OpenService(m, n, windows.SERVICE_QUERY_STATUS)
	if err != nil {
		return l
	}
	defer windows.CloseServiceHandle(s)
	var st windows.SERVICE_STATUS
	l.service = true
	l.running = windows.QueryServiceStatus(s, &st) == nil && st.CurrentState == windows.SERVICE_RUNNING
	return l
}

func installed() bool { return lookHere().any() }

func openService() (*mgr.Mgr, *mgr.Service, error) {
	m, err := mgr.Connect()
	if err != nil {
		return nil, nil, admin()
	}
	s, err := m.OpenService(svcName)
	if err != nil && err != windows.ERROR_SERVICE_DOES_NOT_EXIST {
		m.Disconnect()
		return nil, nil, err
	}
	if err != nil {
		s = nil
	}
	return m, s, nil
}

// stopService ends the service and all it started, also one that hangs.
func stopService() error {
	m, s, err := openService()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s != nil {
		defer s.Close()
		s.Control(svc.Stop) // refused by one that is not running
		for end := time.Now().Add(75 * time.Second); ; time.Sleep(300 * time.Millisecond) {
			q, err := s.Query()
			if err != nil || q.State == svc.Stopped {
				break
			}
			if time.Now().After(end) {
				break // it hangs, and gets no more time
			}
		}
	}
	return kill(3*time.Second, filepath.Dir(program), stateDir)
}

// kill ends every program that runs from these folders, but not this one: a
// service that hangs, and restic of a service that was cut off. One that is
// about to end by itself gets the grace.
func kill(grace time.Duration, dirs ...string) error {
	h, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	var last error
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err := windows.Process32First(h, &e); err == nil; err = windows.Process32Next(h, &e) {
		if e.ProcessID == 0 || e.ProcessID == uint32(os.Getpid()) {
			continue
		}
		p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, e.ProcessID)
		if err != nil {
			continue // of Windows itself
		}
		b := make([]uint16, 1024)
		n := uint32(len(b))
		if windows.QueryFullProcessImageName(p, 0, &b[0], &n) == nil {
			f := windows.UTF16ToString(b[:n])
			if slices.ContainsFunc(dirs, func(d string) bool { return inside(f, d) }) {
				if w, _ := windows.WaitForSingleObject(p, uint32(grace.Milliseconds())); w != windows.WAIT_OBJECT_0 {
					windows.TerminateProcess(p, 1)
					if w, _ := windows.WaitForSingleObject(p, 10000); w != windows.WAIT_OBJECT_0 {
						last = fmt.Errorf("無法結束 %s", f)
					}
				}
			}
		}
		windows.CloseHandle(p)
	}
	return last
}

func inside(f, dir string) bool {
	return len(f) > len(dir) && strings.EqualFold(f[:len(dir)], dir) && f[len(dir)] == '\\'
}

func installService() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := stopService(); err != nil {
		return err
	}
	if !strings.EqualFold(self, program) {
		if err := placeSelf(); err != nil {
			return err
		}
	}
	return startService()
}

// startService makes the service and the entry in the list what they should be.
func startService() error {
	m, s, err := openService()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if s == nil {
		s, err = m.CreateService(svcName, program, mgr.Config{DisplayName: "NAS Backup", Description: "Backs this computer up to the NAS", StartType: mgr.StartAutomatic, DelayedAutoStart: true}, "run")
		if err != nil { // the extras are not worth a failed installation
			if s, err = m.OpenService(svcName); err != nil {
				s, err = m.CreateService(svcName, program, mgr.Config{DisplayName: "NAS Backup", StartType: mgr.StartAutomatic}, "run")
			}
		}
		if errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return errors.New("Windows 還沒刪完舊的服務。請關閉「服務」和「工作管理員」視窗再試，還是不行就重新開機。")
		}
		if err != nil {
			return err
		}
	} else if c, err := s.Config(); err == nil && !settled(c) {
		c.BinaryPathName, c.StartType, c.ServiceStartName, c.DelayedAutoStart = command(), mgr.StartAutomatic, "LocalSystem", true
		if err := s.UpdateConfig(c); err != nil {
			s.Close()
			return err
		}
	}
	defer s.Close()
	s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 20 * time.Second}, {Type: mgr.ServiceRestart, Delay: 20 * time.Second}, {Type: mgr.ServiceRestart, Delay: time.Minute}}, 86400)
	s.SetRecoveryActionsOnNonCrashFailures(true)
	listApp()
	if err := s.Start(); err != nil && !errors.Is(err, windows.ERROR_SERVICE_ALREADY_RUNNING) {
		if errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return errors.New("Windows 正在刪除舊的服務。請關閉「服務」和「工作管理員」視窗再試，還是不行就重新開機。")
		}
		return err
	}
	return nil
}

// settled: the service starts by itself, runs our program and has the rights for it.
func settled(c mgr.Config) bool {
	return strings.EqualFold(strings.ReplaceAll(c.BinaryPathName, `"`, ""), strings.ReplaceAll(command(), `"`, "")) && c.StartType == mgr.StartAutomatic && strings.EqualFold(c.ServiceStartName, "LocalSystem")
}

// ails says what is wrong with the service, or "".
func ails() string {
	m, s, err := openService()
	if err != nil {
		return "讀不到狀態（" + err.Error() + "）"
	}
	defer m.Disconnect()
	if s == nil {
		return "不見了"
	}
	defer s.Close()
	c, err := s.Config()
	if err != nil {
		return "讀不到設定（" + err.Error() + "）"
	}
	if c.StartType == mgr.StartDisabled {
		return "被停用"
	}
	if !settled(c) {
		return "的設定不對"
	}
	for range 20 { // it may be on its way
		q, err := s.Query()
		if err != nil {
			break
		}
		switch q.State {
		case svc.Running:
			return ""
		case svc.StartPending, svc.StopPending:
			time.Sleep(500 * time.Millisecond)
			continue
		}
		break
	}
	return "沒有在執行"
}

func checkService(r *report) bool {
	if a := ails(); a != "" {
		r.add(wrong, "備份服務", "%s。%s。", a, doRepair)
	} else {
		r.add(fine, "備份服務", "執行中，開機時會自動啟動。")
	}
	if fileSum(program) == "" {
		r.add(wrong, "程式檔", "%s 不見了，可能是防毒軟體刪除的。%s。", program, doRepair)
		return false
	}
	return r.count(wrong) == 0
}

func mendService(r *report, again bool) {
	a := ails()
	if a == "" && !again {
		r.add(fine, "備份服務", "執行中，開機時會自動啟動。")
		return
	}
	err := stopService()
	if err == nil {
		err = startService()
	}
	if err == nil {
		time.Sleep(2 * time.Second) // one that ends at once is no success
		if x := ails(); x != "" {
			err = errors.New("啟動後又" + x)
		}
	}
	switch {
	case err != nil:
		r.add(wrong, "備份服務", "無法啟動：%s", err)
	case a == "":
		r.add(fine, "備份服務", "已重新啟動。")
	default:
		r.add(fixed, "備份服務", "%s，已經修好並啟動。", a)
	}
}

// entry is how the program stands in the list of installed apps. Windows shows
// 修改 there for ModifyPath, which opens the window with all choices; it has no
// button for a repair unless a program was installed by Windows Installer.
func entry() map[string]string {
	return map[string]string{"Publisher": "Wolfnet NAS", "DisplayVersion": version, "DisplayIcon": program, "InstallLocation": filepath.Dir(program),
		"UninstallString": `"` + program + `" remove`, "ModifyPath": `"` + program + `"`}
}

// listApp puts the program into the list of installed apps.
func listApp() error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, appKey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	for n, v := range entry() {
		if err := k.SetStringValue(n, v); err != nil {
			return err
		}
	}
	if s, _, err := k.GetStringValue("DisplayName"); err != nil || !strings.HasPrefix(s, appName) {
		k.SetStringValue("DisplayName", appName) // else showRefused put it there
	}
	k.DeleteValue("NoModify")
	return k.SetDWordValue("NoRepair", 1)
}

func mendEntry(r *report) {
	const name = "已安裝的應用程式清單"
	ok := false
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, appKey, registry.QUERY_VALUE); err == nil {
		s, _, err := k.GetStringValue("DisplayName")
		ok = err == nil && strings.HasPrefix(s, appName)
		for n, v := range entry() {
			if s, _, err := k.GetStringValue(n); n != "DisplayVersion" && (err != nil || !strings.EqualFold(s, v)) {
				ok = false
			}
		}
		k.Close()
	}
	if ok {
		r.add(fine, name, "找得到「%s」。", appName)
		return
	}
	if err := listApp(); err != nil {
		r.add(wrong, name, "無法寫入：%s", err)
		return
	}
	r.add(fixed, name, "已經補回，可以在 Windows 的設定裡修改或解除安裝。")
}

// uninstall removes everything the program put here, also when parts are
// missing or a backup is under way. left names what stays, and why.
func uninstall() (left []string, err error) {
	m, s, err := openService()
	if err != nil {
		return nil, err
	}
	defer m.Disconnect()
	if s != nil {
		s.ResetRecoveryActions() // it must not come back
	}
	if err := stopService(); err != nil {
		if s != nil {
			s.Close()
		}
		return nil, err
	}
	if s != nil {
		err := s.Delete()
		s.Close()
		if err != nil && !errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
			return nil, err
		}
	}
	if err := dropShadows(time.Minute); err != nil {
		left = append(left, "Windows 沒有刪除備份用的快照，空間不夠時它會自己清掉。（"+err.Error()+"）")
	}
	mine := ownFiles()
	for _, d := range []string{stateDir, confDir, filepath.Dir(program)} {
		left = append(left, clearDir(d, d == confDir)...)
	}
	os.Remove(filepath.Dir(confDir)) // stays with the commands of the owner in it
	if err := registry.DeleteKey(registry.LOCAL_MACHINE, appKey); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return nil, fmt.Errorf("無法從已安裝的應用程式清單移除：%w", err)
	}
	return append(left, mine...), nil
}

// clearDir deletes a folder. What is in use goes with the next start of Windows.
func clearDir(dir string, keepOwn bool) (left []string) {
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		f := filepath.Join(dir, e.Name())
		if keepOwn && slices.Contains([]string{"before" + hookExt, "after" + hookExt}, strings.ToLower(e.Name())) {
			continue
		}
		var err error
		for range 10 { // a virus scanner may hold a file for a moment
			if err = os.RemoveAll(f); err == nil {
				break
			}
			if self, e := os.Executable(); e == nil && strings.EqualFold(self, f) {
				break
			}
			time.Sleep(300 * time.Millisecond)
		}
		if err == nil {
			continue
		}
		// A program that runs, such as this one, can be moved but not deleted.
		at := f
		if w, err := windows.GetSystemWindowsDirectory(); err == nil {
			if t := filepath.Join(w, "Temp", fmt.Sprintf("nas-agent-%d.old", time.Now().UnixNano())); os.Rename(f, t) == nil {
				at = t
			}
		}
		if p, err := windows.UTF16PtrFromString(at); err == nil && windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT) == nil {
			if at == f {
				left = append(left, f+" 正在使用，下次重新開機時會刪除。")
			}
			continue
		}
		left = append(left, "無法刪除 "+at+"，可以自己刪除。")
	}
	if os.Remove(dir) != nil && exists(dir) && !keepOwn {
		if p, err := windows.UTF16PtrFromString(dir); err == nil {
			windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
		}
	}
	return left
}

// ---- the test ----

// Windows needs this much on a drive for a snapshot. Under the second amount a
// snapshot may be lost while the backup reads it.
const (
	shadowRoom = 320 << 20
	shadowEasy = 2 << 30
)

// checkHook: the commands of the owner are named, not run.
func checkHook(r *report) {
	for _, x := range []string{"before", "after"} {
		f := filepath.Join(confDir, x+hookExt)
		if exists(f) {
			r.add(fine, "自訂指令", "備份時會執行 %s，這次測試沒有執行。", f)
		}
	}
}

// checkSources looks at the drives that the plan of the NAS reads, without a
// snapshot, and says how much of them is in use.
func checkSources(r *report, p link.Plan) (used int64) {
	const name = "要備份的磁碟"
	checkHook(r)
	ds := disks()
	free := map[string]link.Drive{}
	for _, d := range drives(ds) {
		free[d.Name] = d
	}
	if p.What == "paths" {
		checkFolders(r, p)
		var on []string
		for _, f := range p.Paths {
			if v := strings.ToUpper(filepath.VolumeName(f)); free[v].Name != "" && exists(f) && !slices.Contains(on, v) {
				on = append(on, v)
			}
		}
		checkShadows(r, on, free)
		return -1
	}
	if len(ds) == 0 {
		r.add(wrong, name, "讀不到這台電腦的硬碟。")
		return -1
	}
	vs, err := volumes()
	if err != nil {
		r.add(wrong, name, "讀不到磁碟的清單：%s", err)
		return -1
	}
	var on []string // read from a snapshot
	bad := false
	for _, w := range slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(p.Drives), systemDrive())))) {
		i := slices.IndexFunc(vs, func(v volume) bool { return v.letter == w })
		switch {
		case i < 0 && w == systemDrive():
			r.add(wrong, name, "找不到系統磁碟 %s。", w)
			bad = true
		case i < 0:
			r.add(note, name, "找不到 %s，不會備份到它。不需要的話，請在 NAS 編輯要備份的磁碟。", w)
		case vs[i].disk < 0:
			r.add(wrong, name, "%s 跨好幾顆硬碟，沒辦法這樣備份。請在 NAS 改成「只備份指定的資料夾」。", w)
			bad = true
		case !slices.ContainsFunc(ds, func(d disk) bool { return d.n == vs[i].disk }):
			s := note
			if w == systemDrive() {
				s, bad = wrong, true
			}
			r.add(s, name, "%s 在 USB 或抽取式硬碟上，不會備份。", w)
		default:
			if err := readable1(vs[i].disk); err != nil {
				r.add(wrong, name, "%s 所在的硬碟讀不到：%s", w, err)
				bad = true
				continue
			}
			d := free[w]
			used += d.Size - d.Free
			r.add(fine, name, "%s 讀得到，已使用 %s。", w, gb(d.Size-d.Free))
			if vs[i].fs == "NTFS" || vs[i].fs == "ReFS" {
				on = append(on, w)
			} else {
				r.add(note, name, "%s 是 %s 格式，沒有快照，備份時正在寫入的檔案可能不完整。", w, vs[i].fs)
			}
		}
	}
	if bad {
		return -1
	}
	checkShadows(r, on, free)
	return used
}

// readable1 reads the first sectors of a disk.
func readable1(n int) error {
	h, err := open(fmt.Sprintf(`\\.\PhysicalDrive%d`, n))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return full(raw{h}, make([]byte, 4096), 0)
}

func checkShadows(r *report, on []string, free map[string]link.Drive) {
	const name = "快照"
	if len(on) == 0 {
		return
	}
	for _, s := range []string{"VSS", "swprv"} {
		if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Services\`+s, registry.QUERY_VALUE); err == nil {
			v, _, err := k.GetIntegerValue("Start")
			k.Close()
			if err == nil && v == windows.SERVICE_DISABLED {
				r.add(wrong, name, "Windows 的「%s」服務被停用，無法建立快照。請在「服務」裡把它改成「手動」。", map[string]string{"VSS": "Volume Shadow Copy", "swprv": "Microsoft Software Shadow Copy Provider"}[s])
				return
			}
		}
	}
	if _, err := power(timeout(time.Minute), `(Get-CimInstance Win32_ShadowCopy | Measure-Object).Count`); err != nil {
		r.add(wrong, name, "Windows 的快照功能沒有回應：%s", err)
		return
	}
	ok := true
	for _, w := range on {
		switch f := free[w].Free; {
		case f < shadowRoom:
			r.add(wrong, name, "%s 只剩 %s，Windows 建立快照至少要 320 MB。請先清出一些空間。", w, gb(f))
			ok = false
		case f < shadowEasy:
			r.add(note, name, "%s 只剩 %s。備份時如果有很多檔案在變動，快照可能中斷，建議清出 2 GB 以上。", w, gb(f))
			ok = false
		}
	}
	if ok {
		r.add(fine, name, "Windows 的快照功能正常，%s 的空間足夠。這次測試沒有真的建立快照。", strings.Join(on, "、"))
	}
}
