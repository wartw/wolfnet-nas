//go:build windows

package main

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"nasos/internal/link"
)

const (
	hookExt = ".cmd"
	svcName = "WolfnetNASBackup"
)

var (
	confDir  = filepath.Join(programData(), "WolfnetNAS", "conf")
	stateDir = filepath.Join(programData(), "WolfnetNAS", "data")
	agentExe = filepath.Join(programFiles(), "WolfnetNAS", "nas-agent.exe")
)

func programData() string {
	d, err := windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
	if err != nil {
		return `C:\ProgramData`
	}
	return d
}

func programFiles() string {
	d, err := windows.KnownFolderPath(windows.FOLDERID_ProgramFiles, 0)
	if err != nil {
		return `C:\Program Files`
	}
	return d
}

func low(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: windows.BELOW_NORMAL_PRIORITY_CLASS}
}
func interrupt(p *os.Process) error { return p.Kill() }

func hostname() string { h, _ := os.Hostname(); return h }

// privateDir is for administrators and the system only.
func privateDir(d string) error {
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	sd, err := windows.SecurityDescriptorFromString("D:PAI(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		return err
	}
	acl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(d, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil)
}

func hookCmd(ctx context.Context, f string) *exec.Cmd {
	return exec.CommandContext(ctx, "cmd.exe", "/c", f)
}

// ---- the service ----

type runner struct{}

func (runner) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	end := make(chan error, 1)
	go func() { end <- loop() }()
	for {
		select {
		case err := <-end:
			fmt.Println(err)
			return true, 1 // the service manager starts it again
		case r := <-req:
			switch r.Cmd {
			case svc.Interrogate:
				st <- r.CurrentStatus
			case svc.Stop, svc.Shutdown:
				st <- svc.Status{State: svc.StopPending}
				return false, 0
			}
		}
	}
}

func service() error {
	in, err := svc.IsWindowsService()
	if err != nil || !in {
		return loop()
	}
	if f, err := os.OpenFile(filepath.Join(stateDir, "agent.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		if fi, err := f.Stat(); err == nil && fi.Size() > 5<<20 {
			f.Truncate(0)
		}
		os.Stdout, os.Stderr = f, f
	}
	return svc.Run(svcName, runner{})
}

func restart() error { os.Exit(1); return nil }

func installService() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	m, err := mgr.Connect()
	if err != nil {
		return errors.New("run this in a window of an administrator")
	}
	defer m.Disconnect()
	s, err := m.OpenService(svcName)
	if err == nil {
		s.Control(svc.Stop)
		for i := 0; i < 60; i++ {
			if q, err := s.Query(); err != nil || q.State == svc.Stopped {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	if !strings.EqualFold(self, agentExe) {
		b, err := os.ReadFile(self)
		if err != nil {
			return err
		}
		_, end := sealed(b)
		b = b[:end] // everybody can read this folder
		if err := os.MkdirAll(filepath.Dir(agentExe), 0o755); err != nil {
			return err
		}
		if err := put(agentExe, b, 0o755); err != nil {
			return err
		}
	}
	if s == nil {
		s, err = m.CreateService(svcName, agentExe, mgr.Config{DisplayName: "NAS Backup", Description: "Backs this computer up to the NAS", StartType: mgr.StartAutomatic, DelayedAutoStart: true}, "run")
		if err != nil { // the extras are not worth a failed installation
			if s, err = m.OpenService(svcName); err != nil {
				s, err = m.CreateService(svcName, agentExe, mgr.Config{DisplayName: "NAS Backup", StartType: mgr.StartAutomatic}, "run")
			}
		}
		if err != nil {
			return err
		}
	}
	defer s.Close()
	s.SetRecoveryActions([]mgr.RecoveryAction{{Type: mgr.ServiceRestart, Delay: 20 * time.Second}, {Type: mgr.ServiceRestart, Delay: 20 * time.Second}, {Type: mgr.ServiceRestart, Delay: time.Minute}}, 86400)
	s.SetRecoveryActionsOnNonCrashFailures(true)
	listApp()
	return s.Start()
}

func uninstall() error {
	m, err := mgr.Connect()
	if err != nil {
		return errors.New("run this in a window of an administrator")
	}
	defer m.Disconnect()
	if s, err := m.OpenService(svcName); err == nil {
		s.Control(svc.Stop)
		time.Sleep(3 * time.Second)
		err = s.Delete()
		s.Close()
		if err != nil {
			return err
		}
	}
	registry.DeleteKey(registry.LOCAL_MACHINE, appKey)
	os.RemoveAll(filepath.Dir(confDir))
	if os.Remove(agentExe) != nil { // it runs right now
		old := agentExe + ".old"
		if os.Rename(agentExe, old) == nil {
			if p, err := windows.UTF16PtrFromString(old); err == nil {
				windows.MoveFileEx(p, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT)
			}
		}
	}
	fmt.Println("Removed. The backups on the NAS are still there.")
	return nil
}

func bootMode() string {
	var t uint32
	if r, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetFirmwareType").Call(uintptr(unsafe.Pointer(&t))); r != 0 && t == 2 {
		return "uefi"
	}
	return "bios"
}

func describe() link.Report {
	r := link.Report{Version: version, OS: goos, Arch: goarch, Name: hostname(), System: "Windows", Boot: bootMode()}
	if k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows NT\CurrentVersion`, registry.QUERY_VALUE); err == nil {
		n, _, _ := k.GetStringValue("ProductName")
		b, _, _ := k.GetStringValue("CurrentBuildNumber")
		k.Close()
		if b >= "22000" && len(b) == 5 {
			n = strings.Replace(n, "Windows 10", "Windows 11", 1) // Windows 11 still writes 10 there
		}
		r.System = strings.TrimSpace(n + " " + b)
	}
	ds := disks()
	r.Drives = drives(ds)
	for _, d := range ds {
		r.Disks = append(r.Disks, link.Disk{Name: fmt.Sprintf("disk%d", d.n), Model: d.model, Size: d.size})
	}
	return r
}

// ---- disks ----

type disk struct {
	n     int
	size  int64
	model string
}

func open(name string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}
	return windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_SEQUENTIAL_SCAN, 0)
}

const (
	ioctlDiskLength    = 0x7405c  // IOCTL_DISK_GET_LENGTH_INFO
	ioctlStorageQuery  = 0x2d1400 // IOCTL_STORAGE_QUERY_PROPERTY
	ioctlVolumeExtents = 0x560000 // IOCTL_VOLUME_GET_VOLUME_DISK_EXTENTS
	fsctlVolumeBitmap  = 0x9006f  // FSCTL_GET_VOLUME_BITMAP
	busUSB             = 7
)

func ioctl(h windows.Handle, code uint32, in, out []byte) (int, error) {
	var n uint32
	var i *byte
	if len(in) > 0 {
		i = &in[0]
	}
	err := windows.DeviceIoControl(h, code, i, uint32(len(in)), &out[0], uint32(len(out)), &n, nil)
	return int(n), err
}

// disks lists the fixed ones; sticks and USB disks are not part of the computer.
func disks() (r []disk) {
	for n := 0; n < 64; n++ {
		h, err := open(fmt.Sprintf(`\\.\PhysicalDrive%d`, n))
		if err != nil {
			continue
		}
		func() {
			defer windows.CloseHandle(h)
			b := make([]byte, 8)
			if _, err := ioctl(h, ioctlDiskLength, nil, b); err != nil {
				return
			}
			d := disk{n: n, size: int64(binary.LittleEndian.Uint64(b))}
			q := make([]byte, 1024)
			if k, err := ioctl(h, ioctlStorageQuery, make([]byte, 12), q); err == nil && k >= 36 {
				if binary.LittleEndian.Uint32(q[28:]) == busUSB || q[10] != 0 {
					return
				}
				if o := int(binary.LittleEndian.Uint32(q[16:])); o > 0 && o < k {
					d.model = strings.TrimSpace(windows.ByteSliceToString(q[o:k]))
				}
			}
			r = append(r, d)
		}()
	}
	return r
}

type volume struct {
	part
	name     string // \\?\Volume{…}\
	at, size int64
}

func systemDrive() string {
	if d, err := windows.GetSystemWindowsDirectory(); err == nil && len(d) > 1 && d[1] == ':' {
		return strings.ToUpper(d[:2])
	}
	return "C:"
}

// letter is the drive of a volume, or "".
func letter(vol *uint16) string {
	b := make([]uint16, 4096)
	var n uint32
	if windows.GetVolumePathNamesForVolumeName(vol, &b[0], uint32(len(b)), &n) != nil {
		return ""
	}
	for _, x := range strings.Split(string(utf16.Decode(b[:min(int(n), len(b))])), "\x00") {
		if len(x) == 3 && x[1:] == `:\` {
			return strings.ToUpper(x[:2])
		}
	}
	return ""
}

func volumes() (r []volume, err error) {
	b := make([]uint16, 260)
	f, err := windows.FindFirstVolume(&b[0], uint32(len(b)))
	if err != nil {
		return nil, err
	}
	defer windows.FindVolumeClose(f)
	for {
		n := windows.UTF16ToString(b)
		p, _ := windows.UTF16PtrFromString(n)
		if windows.GetDriveType(p) == windows.DRIVE_FIXED {
			fs := make([]uint16, 64)
			windows.GetVolumeInformation(p, nil, 0, nil, nil, nil, &fs[0], uint32(len(fs)))
			v, err := extent(n)
			if v.letter = letter(p); err == nil || v.letter != "" { // hidden and unreadable: no part of a disk
				v.fs = windows.UTF16ToString(fs)
				r = append(r, v)
			}
		}
		if err := windows.FindNextVolume(f, &b[0], uint32(len(b))); err == windows.ERROR_NO_MORE_FILES {
			return r, nil
		} else if err != nil {
			return nil, err
		}
	}
}

// drives lists what a person can choose from.
func drives(ds []disk) (r []link.Drive) {
	vs, _ := volumes()
	for _, v := range vs {
		if v.letter == "" || !slices.ContainsFunc(ds, func(d disk) bool { return d.n == v.disk }) {
			continue
		}
		d := link.Drive{Name: v.letter, FS: v.fs, Size: v.size, System: v.letter == systemDrive()}
		p, _ := windows.UTF16PtrFromString(v.name)
		l := make([]uint16, 64)
		if windows.GetVolumeInformation(p, &l[0], uint32(len(l)), nil, nil, nil, nil, 0) == nil {
			d.Label = windows.UTF16ToString(l)
		}
		var free uint64
		if windows.GetDiskFreeSpaceEx(p, nil, nil, &free) == nil {
			d.Free = int64(free)
		}
		r = append(r, d)
	}
	slices.SortFunc(r, func(a, b link.Drive) int { return strings.Compare(a.Name, b.Name) })
	return r
}

func extent(name string) (v volume, err error) {
	v = volume{part: part{disk: -1}, name: name}
	h, err := open(strings.TrimSuffix(name, `\`))
	if err != nil {
		return v, err
	}
	defer windows.CloseHandle(h)
	b := make([]byte, 8+24*32)
	if _, err := ioctl(h, ioctlVolumeExtents, nil, b); err != nil {
		return v, err
	}
	if binary.LittleEndian.Uint32(b) != 1 {
		return v, errors.New("the volume lies on more than one disk")
	}
	v.disk, v.at, v.size = int(binary.LittleEndian.Uint32(b[8:])), int64(binary.LittleEndian.Uint64(b[16:])), int64(binary.LittleEndian.Uint64(b[24:]))
	return v, nil
}

// raw reads a device. Those only take whole sectors, at whole sectors.
type raw struct{ h windows.Handle }

func (r raw) ReadAt(p []byte, off int64) (n int, err error) {
	for n < len(p) {
		o := windows.Overlapped{Offset: uint32(off), OffsetHigh: uint32(off >> 32)}
		var k uint32
		if err := windows.ReadFile(r.h, p[n:], &k, &o); err != nil {
			if err == windows.ERROR_HANDLE_EOF {
				return n, io.EOF
			}
			return n, err
		}
		if k == 0 {
			return n, io.EOF
		}
		n, off = n+int(k), off+int64(k)
	}
	return n, nil
}

// bitmap says which clusters of a frozen volume are in use.
func bitmap(h windows.Handle, size int64) (used func(int64) bool, cluster int64, err error) {
	b := make([]byte, 16+size/4096/8+4096)
	if _, err := ioctl(h, fsctlVolumeBitmap, make([]byte, 8), b); err != nil {
		return nil, 0, err
	}
	n := int64(binary.LittleEndian.Uint64(b[8:]))
	if n <= 0 {
		return nil, 0, errors.New("no bitmap")
	}
	// The cluster size is a power of two; the last part of a volume belongs to no cluster.
	for cluster = 512; cluster < 1<<21 && (n+1)*cluster <= size-cluster; cluster *= 2 {
	}
	if n*cluster > size || cluster > imageStep {
		return nil, 0, errors.New("unknown cluster size")
	}
	m := b[16:]
	return func(c int64) bool { return c >= n || c/8 >= int64(len(m)) || m[c/8]>>(c%8)&1 == 1 }, cluster, nil
}

func power(ctx context.Context, script string) (string, error) {
	c := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", "$ErrorActionPreference='Stop'; "+script)
	low(c)
	var e strings.Builder
	c.Stderr = &e
	o, err := c.Output()
	if err != nil {
		return "", errors.New(tail(e.String(), err))
	}
	return strings.TrimSpace(string(o)), nil
}

type shadow struct {
	Code    int
	ID, Dev string
}

// freeze makes a frozen copy of a volume (Volume Shadow Copy). code is the
// answer of Windows when it refused.
func freeze(ctx context.Context, v volume) (s shadow, code int, err error) {
	for try := 0; ; try++ {
		o, err := power(ctx, `$r = Invoke-CimMethod -ClassName Win32_ShadowCopy -MethodName Create -Arguments @{Volume='`+v.name+`'; Context='ClientAccessible'}; $s = $null; if ($r.ReturnValue -eq 0) { $s = Get-CimInstance Win32_ShadowCopy | Where-Object ID -eq $r.ShadowID }; @{Code=[int]$r.ReturnValue; ID=$s.ID; Dev=$s.DeviceObject} | ConvertTo-Json -Compress`)
		if err != nil {
			return s, 0, err
		}
		if err := json.Unmarshal([]byte(o), &s); err != nil {
			return s, 0, err
		}
		if s.Code == shadowBusy && try < 10 {
			select {
			case <-ctx.Done():
				return s, s.Code, ctx.Err()
			case <-time.After(30 * time.Second):
			}
			continue
		}
		if s.Code != 0 {
			return s, s.Code, shadowError(v.letter, s.Code)
		}
		if s.Dev == "" {
			return s, 0, errors.New("the shadow copy was not made")
		}
		return s, 0, nil
	}
}

func thaw(s shadow) {
	power(context.Background(), `Get-CimInstance Win32_ShadowCopy | Where-Object ID -eq '`+s.ID+`' | Remove-CimInstance`)
}

func (j *job) work() error {
	if j.plan.What == "paths" {
		a := []string{"--tag", "files", "--use-fs-snapshot"}
		for _, e := range j.plan.Exclude {
			a = append(a, "--iexclude="+e)
		}
		a = append(a, "--")
		n := len(a)
		for _, p := range j.plan.Paths {
			if _, err := os.Lstat(p); err != nil {
				j.warn = append(j.warn, p+": not found")
				continue
			}
			a = append(a, p)
		}
		if len(a) == n {
			return errors.New("none of the folders exists")
		}
		return j.save(nil, 0, 1, a...)
	}
	ds := disks()
	if len(ds) == 0 {
		return errors.New("no disk found; the agent has to run as a service")
	}
	vs, err := volumes()
	if err != nil {
		return err
	}
	ps := make([]part, len(vs))
	for i, v := range vs {
		ps[i] = v.part
	}
	hows, warn, err := pick(ps, j.plan.Drives, systemDrive())
	if err != nil {
		return err
	}
	j.warn = append(j.warn, warn...)
	ds = slices.DeleteFunc(ds, func(d disk) bool {
		for i, v := range vs {
			if v.disk == d.n && hows[i] != leave {
				return false
			}
		}
		return true
	})
	if len(ds) == 0 {
		return errors.New("the drives are not on a disk that can be backed up")
	}
	var all, done int64
	for _, d := range ds {
		all += d.size
	}
	// All volumes are frozen first, so that the disks fit together.
	spans := map[int][]span{}
	for i, v := range vs {
		sp := span{at: v.at, size: v.size}
		switch hows[i] {
		case leave, plain:
			continue
		case blank:
			sp.used, sp.cluster = func(int64) bool { return false }, 4096
		case frozen:
			s, code, err := freeze(j.ctx, v)
			if err != nil && readable(v.letter, v.size, code) {
				fmt.Println(err, "- it is read as it is")
				continue
			}
			if err != nil {
				return err
			}
			defer thaw(s)
			h, err := open(s.Dev)
			if err != nil {
				return err
			}
			defer windows.CloseHandle(h)
			sp.src = raw{h}
			if u, c, err := bitmap(h, v.size); err == nil {
				sp.used, sp.cluster = u, c
			}
		}
		spans[v.disk] = append(spans[v.disk], sp)
	}
	run := fmt.Sprint(time.Now().UnixNano())
	for _, d := range ds {
		h, err := open(fmt.Sprintf(`\\.\PhysicalDrive%d`, d.n))
		if err != nil {
			return err
		}
		img, err := newImage(raw{h}, d.size, spans[d.n])
		if err == nil {
			err = j.image(img, float64(done)/float64(all), float64(d.size)/float64(all), d.size, fmt.Sprintf("disk%d.img", d.n), "image", "part:"+run, "boot-"+bootMode())
		}
		windows.CloseHandle(h)
		if err != nil {
			return fmt.Errorf("disk%d: %w", d.n, err)
		}
		done += d.size
	}
	return j.image(strings.NewReader("ok\n"), 1, 0, 0, "done", "image", "set:"+run, "boot-"+bootMode())
}
