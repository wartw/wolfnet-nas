package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

/*
Rescue mode

For a NAS that does not start properly. It repairs the system disk and the NAS
software and nothing else. It comes up in three ways: from the start menu, by
itself when Linux or nasd cannot start, and from a rescue USB stick, which does
not need a working system disk (see rescueusb.go).

It works on the screen of the NAS (English, the Linux console has no Chinese
letters) and at https://<address>:5001 for an administrator with the password.

It never opens a shell, never mounts the volumes and offers nothing that
unlocks files, so it is no way around the root lock or the file locks. A new
administrator password can only be set in front of the machine.

A task runs as "nasd rescue-do <task>" inside the installed system: directly,
or with chroot when Linux came from the stick.
*/

type rescue struct {
	usb  bool
	root string // where the system disk is mounted; "" for the running system
	dev  string // its device, only with usb
	bad  string // why it could not be mounted
	inst bool   // started as the installer
	done bool   // installed
	addr string // of the new system, if fixed
	cert string // folder with the certificate of the page

	net      rescueNet // set on the screen
	dhcpStop func()
	dhcpDone chan struct{}

	pc   *pcRestore // a computer is being restored, not a NAS installed
	look *pcOffer

	mu   sync.Mutex // one task at a time
	lmu  sync.Mutex
	log  bytes.Buffer
	busy string
	last string
}

type rescueTask struct {
	Key, EN, ZH, Info string
	USB               bool // only from the stick, because the system disk must not be in use
	NoWeb             bool
}

var rescueTasks = []rescueTask{
	{Key: "back", EN: "Go back to the previous NAS version", ZH: "改回上一版 NAS 主程式", Info: "更新後無法使用時選這個。設定和資料會保留。"},
	{Key: "update", EN: "Install an update file (.nas) from a USB stick", ZH: "從 USB 隨身碟安裝更新檔", Info: "把 .nas 檔放在隨身碟最上層。也能用來修復損壞的 NAS 主程式。"},
	{Key: "repair", EN: "Repair system packages and the start menu", ZH: "修復系統套件和開機選單", Info: "完成中斷的套件安裝，並重建開機檔案。約需 10 分鐘。"},
	{Key: "fsck", EN: "Check and repair the system disk", ZH: "檢查並修復系統硬碟", Info: "只處理裝系統的硬碟，不會動到儲存空間。", USB: true},
	{Key: "net", EN: "Set the network back to automatic (DHCP)", ZH: "把網路改回自動取得", Info: "下次正常開機時生效。"},
	{Key: "password", EN: "New password for an administrator", ZH: "重設管理員密碼", NoWeb: true},
	{Key: "logs", EN: "Save the system log to a USB stick", ZH: "把系統記錄存到 USB 隨身碟", Info: "找人協助時可以提供這個檔案。"},
}

func (r *rescue) can(t rescueTask) bool {
	if t.USB && !r.usb {
		return false
	}
	return r.ready() || t.Key == "fsck" && r.dev != ""
}

func (r *rescue) ready() bool { return !r.usb || r.root != "" }

func (r *rescue) say(s string) {
	r.lmu.Lock()
	r.log.WriteString(s)
	r.lmu.Unlock()
}

// do runs a task and keeps its output for the page.
func (r *rescue) do(t rescueTask, arg string, out func(string)) error {
	return r.job(t.ZH, out, func(log func(string)) error { return r.task(t.Key, arg, log) })
}

func (r *rescue) job(name string, out func(string), fn func(func(string)) error) error {
	if !r.mu.TryLock() {
		return errors.New("busy: another task is still running")
	}
	defer r.mu.Unlock()
	r.lmu.Lock()
	r.log.Reset()
	r.busy, r.last = name, ""
	r.lmu.Unlock()
	log := func(s string) { r.say(s); out(s) }
	err := fn(log)
	if err != nil {
		log(err.Error() + "\n")
	}
	run("sync")
	r.lmu.Lock()
	r.busy, r.last = "", name+"：完成"
	if err != nil {
		r.last = name + "：失敗，原因在下面的記錄"
	}
	r.lmu.Unlock()
	return err
}

func (r *rescue) task(key, arg string, log func(string)) error {
	switch key {
	case "fsck":
		return r.fsck(log)
	case "logs":
		return r.saveLogs(log)
	case "update":
		dev, name, ok := strings.Cut(arg, "/")
		if !ok {
			return errors.New("沒有選擇更新檔")
		}
		in := updDir + "/in.nas"
		if err := errors.Join(os.RemoveAll(r.root+updDir), os.MkdirAll(r.root+updDir, 0o700)); err != nil {
			return err
		}
		defer os.RemoveAll(r.root + updDir)
		log("讀取更新檔\n")
		if err := usbOpen(dev, name, func(f *os.File) error {
			_, err := run("cp", "--", f.Name(), r.root+in)
			return err
		}); err != nil {
			return err
		}
		return r.inside(log, key, in)
	}
	return r.inside(log, key, arg)
}

// inside runs a task in the installed system.
func (r *rescue) inside(log func(string), args ...string) error {
	args = append([]string{"rescue-do"}, args...)
	o := cmdOpt{Timeout: 2 * time.Hour, Log: log, Env: []string{"PATH=/opt/nas/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "DEBIAN_FRONTEND=noninteractive"}}
	if r.root == "" {
		_, err := runOpt(o, "/proc/self/exe", args...)
		return err
	}
	if err := r.binds(); err != nil {
		return err
	}
	// The program of the stick, because the installed one may be broken.
	const self = "/opt/nas/rescue-nasd"
	if _, err := run("cp", fmt.Sprintf("/proc/%d/exe", os.Getpid()), r.root+self); err != nil {
		return err
	}
	defer os.Remove(r.root + self)
	_, err := runOpt(o, "chroot", append([]string{r.root, self}, args...)...)
	return err
}

func (r *rescue) saveLogs(log func(string)) error {
	ps, err := usbParts()
	if err != nil {
		return err
	}
	if len(ps) == 0 {
		return errors.New("找不到 USB 隨身碟")
	}
	name := "nas-log-" + time.Now().Format("20060102-150405") + ".txt"
	tmp := "/run/nas-rescue-log"
	defer os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	for _, b := range []string{"-2", "-1", "0"} {
		a := []string{"-b", b, "-n", "15000", "--no-pager"}
		if r.root != "" {
			a = append(a, "-D", r.root+"/var/log/journal")
		}
		out, err := run("journalctl", a...)
		if err == nil {
			fmt.Fprintf(f, "===== start %s =====\n%s\n", b, out)
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	// The stick that Linux came from is the last choice, but fine too.
	return withUSB(ps[0], true, func(dir string) error {
		if _, err := run("cp", tmp, dir+"/"+name); err != nil {
			return err
		}
		log("已存成 " + name + "\n")
		return nil
	})
}

// ---- tasks inside the installed system ----

func rescueDo(args []string) error {
	if len(args) == 0 {
		return errors.New("no task")
	}
	os.Setenv("PATH", "/opt/nas/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	arg := ""
	if len(args) > 1 {
		arg = args[1]
	}
	if err := loadState(); err != nil && args[0] != "repair" && args[0] != "net" {
		return fmt.Errorf("無法讀取設定：%w", err)
	}
	log := func(s string) { fmt.Print(s) }
	switch args[0] {
	case "back":
		if err := canGoBack(); err != nil {
			return err
		}
		now, to := installedVersion(), prevVersion()
		avoid(now)
		if err := swapPrevious(now); err != nil {
			return err
		}
		event("warn", "在救援模式把 NAS 主程式從 "+now+" 改回 "+to)
		return nil
	case "update":
		return rescueUpdate(arg)
	case "repair":
		return repairSystem(log)
	case "net":
		event("warn", "在救援模式把網路改回自動取得")
		return os.WriteFile(netReset(), nil, 0o600)
	case "password":
		p, err := newPassword(arg) // nasd is not running here
		if err == nil {
			event("warn", "在救援模式重設了管理員 "+arg+" 的密碼")
			fmt.Println("New password: " + p)
		}
		return err
	}
	return errors.New("unknown task")
}

func finishDir() string { return "/opt/nas/finish" }

// rescueUpdate only puts the files in place. The rest of the installation
// needs the running services, so nasd does it after the next start.
func rescueUpdate(file string) error {
	now := installedVersion()
	if now == "" {
		now = "0.0.0"
	}
	f, err := openPlain(file)
	if err != nil {
		return err
	}
	defer f.Close()
	tmp := updDir + "/x"
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	h, err := takeUpdate(f, updDir+"/pkg", now)
	if err != nil {
		return err
	}
	if _, err := run("tar", "-xzf", updDir+"/pkg", "-C", tmp, "--no-same-owner"); err != nil {
		return errors.New("更新檔已損壞，請重新下載")
	}
	d := tmp + "/nas-" + h.Version + "-amd64"
	for _, u := range nasUnits {
		run("cp", d+"/"+u, d+"/bin/"+u)
	}
	if h.Version != now && now != "0.0.0" {
		if err := keepPrevious(now); err != nil {
			return err
		}
	}
	os.Remove(fallbackMark())
	if err := putFiles(d+"/bin", unitDir); err != nil {
		return err
	}
	os.RemoveAll(finishDir())
	if err := os.Rename(d, finishDir()); err != nil {
		return err
	}
	event("warn", "在救援模式安裝了 NAS 主程式 "+h.Version)
	fmt.Println("version " + h.Version + " installed")
	return nil
}

// finishInstall completes an update that rescue mode started.
func finishInstall() {
	running := finishDir() + "ing"
	_, fresh := os.Stat(finishDir() + "/install.sh")
	_, cut := os.Stat(running + "/install.sh")
	_, tried := os.Stat(running + "/again")
	if fresh != nil && (cut != nil || tried == nil) {
		os.RemoveAll(running)
		return
	}
	for jobsRunning() || len(updates.busy) > 0 {
		time.Sleep(5 * time.Second)
	}
	event("info", "完成救援模式安裝的更新")
	// The folder goes first: a failing installer must not run at every start,
	// and one that a power failure cut off gets a single second try.
	if _, err := run("systemd-run", "--unit=nas-finish", "--collect", "--quiet", "/bin/bash", "-c", "cd /opt/nas; if [ -e finish ]; then rm -rf finishing; mv finish finishing; else touch finishing/again; fi; bash /opt/nas/finishing/install.sh; rm -rf /opt/nas/finishing"); err != nil {
		event("error", "更新沒有完成："+err.Error())
	}
}

func repairSystem(log func(string)) error {
	o := cmdOpt{Timeout: time.Hour, Log: log}
	var errs []error
	step := func(must bool, text, name string, args ...string) {
		log("== " + text + "\n")
		if _, err := runOpt(o, name, args...); err != nil && must {
			errs = append(errs, err)
		}
	}
	step(true, "dpkg --configure -a", "dpkg", "--force-confdef", "--force-confold", "--configure", "-a")
	// Without a network this can fail although nothing is wrong.
	step(aptBroken(), "apt-get -f install", "apt-get", append(slices.Clone(aptOpts), "-f", "install")...)
	step(true, "update-initramfs", "update-initramfs", "-u", "-k", "all")
	if _, err := os.Stat("/boot/grub"); err != nil {
		log("no GRUB on this system\n")
		return errors.Join(errs...)
	}
	if _, err := os.Stat("/sys/firmware/efi"); err == nil {
		step(true, "grub-install (UEFI)", "grub-install", "--target=x86_64-efi")
	} else {
		disks, err := bootDisks()
		if err != nil {
			errs = append(errs, err)
		}
		for _, d := range disks {
			step(true, "grub-install "+d, "grub-install", "--target=i386-pc", d)
		}
	}
	step(true, "update-grub", "update-grub")
	return errors.Join(errs...)
}

// bootDisks finds the disks below the file system that holds /boot.
func bootDisks() ([]string, error) {
	src, err := run("findmnt", "-n", "-o", "SOURCE", "-T", "/boot")
	if err != nil {
		return nil, err
	}
	out, err := run("lsblk", "-s", "-l", "-n", "-o", "PATH,TYPE", strings.TrimSpace(src))
	if err != nil {
		return nil, err
	}
	l := disksIn(out)
	if len(l) == 0 {
		return nil, errors.New("找不到開機硬碟")
	}
	return l, nil
}

func disksIn(out string) []string {
	l := []string{}
	for _, x := range strings.Split(out, "\n") {
		if f := strings.Fields(x); len(f) == 2 && f[1] == "disk" && !slices.Contains(l, f[0]) {
			l = append(l, f[0])
		}
	}
	return l
}

// ---- screen ----

func rescueMain(usb bool) error {
	r := &rescue{usb: usb}
	os.MkdirAll("/run/nas-rescue", 0o700)
	os.WriteFile("/proc/sys/kernel/printk", []byte("1"), 0o644) // no kernel messages over the menu
	if usb {
		os.Setenv("PATH", "/nas/bin:/opt/nas/bin:/usr/sbin:/usr/bin:/sbin:/bin")
		stateDir = "/run/nas-rescue/state"
		// Not from the system disk, which the check takes away for a while.
		r.cert = filepath.Join(stateDir, "tls")
		if err := ensureCert(); err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		r.network()
		b, _ := os.ReadFile("/proc/cmdline")
		r.inst = slices.Contains(strings.Fields(string(b)), "nas=install")
		if r.inst {
			run("udevadm", "settle", "--timeout=30")
		} else {
			r.mount()
		}
	} else {
		os.Setenv("PATH", "/opt/nas/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
		run("mount", "-o", "remount,rw", "/")
		run("systemctl", "start", "--no-block", "systemd-networkd", "systemd-resolved")
	}
	go r.web()
	in := bufio.NewReader(os.Stdin)
	ask := func(q string) string {
		fmt.Print(q)
		l, err := in.ReadString('\n')
		if err != nil { // no keyboard; the page still works
			time.Sleep(10 * time.Second)
			in.Reset(os.Stdin)
		}
		return strings.TrimSpace(l)
	}
	for {
		if r.inst {
			r.installScreen(ask)
		} else {
			r.screen(ask)
		}
	}
}

func addrs() []string {
	l := []string{}
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if x, ok := a.(*net.IPNet); ok && x.IP.To4() != nil && !x.IP.IsLoopback() && !x.IP.IsLinkLocalUnicast() {
			l = append(l, x.IP.String())
		}
	}
	return l
}

func (r *rescue) screen(ask func(string) string) {
	fmt.Print("\033c\n  NAS RESCUE MODE  ", version, "\n\n")
	if r.usb {
		switch {
		case r.root != "":
			fmt.Println("  System disk:", r.dev)
		case r.dev != "":
			fmt.Println("  System disk:", r.dev, "- damaged, try the check first")
		default:
			fmt.Println("  No NAS system disk found. If it is broken, install Ubuntu and the\n  NAS software on a new one. The volumes are kept.")
		}
	}
	if r.usb {
		r.showNet(ask)
	} else {
		for _, a := range addrs() {
			fmt.Printf("  Open in a browser:  https://%s:5001\n", a)
		}
	}
	fmt.Println()
	ts := []rescueTask{}
	for _, t := range rescueTasks {
		if r.can(t) {
			ts = append(ts, t)
			fmt.Printf("  %d  %s\n", len(ts), t.EN)
		}
	}
	fmt.Print("  8  Restart\n  9  Shut down\n\n")
	var n int
	fmt.Sscan(ask("  Number, or Enter to refresh: "), &n)
	switch {
	case n == 8 || n == 9:
		if ask("  Type YES: ") == "YES" {
			r.power(n == 8)
		}
	case n >= 1 && n <= len(ts):
		t := ts[n-1]
		arg := ""
		if t.Key == "update" {
			l, err := usbUpdates()
			k := 0
			for i, u := range l {
				if u.Error == "" {
					fmt.Printf("    %d  %s (version %s)\n", i+1, plainASCII(u.Name), u.Version)
					k++
				}
			}
			if err != nil || k == 0 {
				fmt.Println("  No signed .nas file in the top folder of a USB stick.")
				time.Sleep(4 * time.Second)
				return
			}
			var i int
			if fmt.Sscan(ask("  Which file? "), &i); i < 1 || i > len(l) || l[i-1].Error != "" {
				return
			}
			arg = l[i-1].Dev + "/" + l[i-1].Name
		}
		if t.Key == "password" {
			for _, a := range r.admins() {
				fmt.Println("    " + a)
			}
			if arg = ask("  Which administrator? "); !slices.Contains(r.admins(), arg) {
				return
			}
		}
		if ask("  "+t.EN+"\n  Type YES to start: ") != "YES" {
			return
		}
		err := r.do(t, arg, func(s string) { fmt.Print(ascii(s)) })
		if err != nil {
			fmt.Println("\n  FAILED. The page shows the reason in Chinese.")
		} else {
			fmt.Println("\n  Done.")
		}
		ask("  Press Enter. ")
	}
}

// ascii drops lines that the console cannot show.
func ascii(s string) string {
	var b strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		if !strings.ContainsFunc(l, func(r rune) bool { return r > 126 }) {
			b.WriteString(l)
		}
	}
	return b.String()
}

// load reads the settings of the installed system, for the names and passwords.
func (r *rescue) load() error {
	if !r.ready() {
		return errors.New("系統硬碟還沒有掛載")
	}
	return loadState()
}

func (r *rescue) admins() []string {
	l := []string{}
	if r.load() == nil {
		for _, u := range view().Users {
			if u.Admin && !u.off() && u.From == "" {
				l = append(l, u.Name)
			}
		}
	}
	return l
}

func (r *rescue) power(again bool) {
	r.mu.Lock() // never in the middle of a task
	if !r.usb {
		run("systemctl", map[bool]string{true: "reboot", false: "poweroff"}[again])
		time.Sleep(time.Minute)
		r.mu.Unlock()
		return
	}
	r.umount()
	syscall.Sync()
	cmd := syscall.LINUX_REBOOT_CMD_POWER_OFF
	if again {
		cmd = syscall.LINUX_REBOOT_CMD_RESTART
	}
	syscall.Reboot(cmd)
}

// ---- page ----

const rescueCSS = `body{font:16px/1.6 system-ui,sans-serif;max-width:640px;margin:0 auto;padding:20px;color:#1d2530;background:#f5f6f8}h1{font-size:22px}.c{background:#fff;border:1px solid #d9dee5;border-radius:10px;padding:14px 16px;margin:12px 0}b{display:block}p{margin:4px 0 10px;color:#4a5563}button{font:inherit;padding:8px 16px;border-radius:8px;border:1px solid #1f5fbf;background:#1f5fbf;color:#fff;min-height:44px}input,select{font:inherit;padding:8px;width:100%;box-sizing:border-box;margin:4px 0 12px;border:1px solid #aab3bf;border-radius:8px}pre{white-space:pre-wrap;overflow-wrap:anywhere;font-size:13px;margin:0}.k{display:flex;gap:10px;padding:8px 0;align-items:flex-start}.k input,input[type=radio],input[type=checkbox]{width:22px;height:22px;margin:2px 0;flex:none}.f{display:none}form:has(input[value=fixed]:checked) .f{display:block}small{color:#6a7482}button.s{background:none;color:inherit;border-color:#aab3bf}.w{border-color:#c77d00;background:#fff8ea}@media(prefers-color-scheme:dark){body{background:#14181e;color:#e6eaf0}.c{background:#1d232b;border-color:#38424f}p{color:#aeb8c5}input,select{background:#14181e;color:inherit}.w{background:#33280f}}`

var rescuePage = template.Must(template.New("").Parse(`<!doctype html><html lang="zh-Hant"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>NAS 救援模式</title>
<style>` + rescueCSS + `</style>
<h1>NAS 救援模式</h1>
{{if .Msg}}<div class="c w" role="alert">{{.Msg}}</div>{{end}}
{{if not .Ready}}<div class="c w">{{if .Dev}}系統硬碟 {{.Dev}} 損壞，讀不到設定，無法在網頁登入。請在 NAS 接上螢幕和鍵盤，先執行「Check and repair the system disk」。{{else}}找不到裝有 NAS 系統的硬碟。如果硬碟壞了，請換一顆新的，用安裝 ISO 重新安裝，再到「儲存空間」的「更換硬體」接回。資料硬碟上的資料會保留；放在系統硬碟上的資料，要那顆硬碟還能讀才救得回來。{{end}}</div>
{{else if not .In}}<form class="c" method="post" action="/login"><p>請用管理員的帳號登入。</p><label>帳號<input name="u" autocomplete="username" required></label><label>密碼<input name="p" type="password" autocomplete="current-password" required></label><label>驗證碼（有開啟兩步驟驗證才需要）<input name="c" inputmode="numeric" autocomplete="one-time-code"></label><button>登入</button></form>
{{else}}{{if .Busy}}<div class="c w">正在執行：{{.Busy}}。請不要關機，這個頁面會自動更新。</div><script>setTimeout(()=>location.reload(),3000)</script>{{else if .Last}}<div class="c w">{{.Last}}</div>{{end}}
{{if .Log}}<div class="c"><pre>{{.Log}}</pre></div>{{end}}
{{if not .Busy}}<p>這裡只能修復系統，不能讀取檔案，也不能解除檔案鎖定。修好後請重新開機；用救援 USB 開機的話，請先拔掉隨身碟。</p>
{{range .Tasks}}<form class="c" method="post" action="/do"><input type="hidden" name="t" value="{{.Key}}"><b>{{.ZH}}</b><p>{{.Info}}</p>{{if eq .Key "update"}}{{if $.Files}}<select name="a">{{range $.Files}}<option value="{{.Dev}}/{{.Name}}">{{.Name}}（{{.Version}}）</option>{{end}}</select><button>安裝</button>{{else}}<p>找不到更新檔。請插上隨身碟後重新整理。</p>{{end}}{{else}}<button>執行</button>{{end}}</form>{{end}}
<form class="c" method="post" action="/do"><input type="hidden" name="t" value="reboot"><b>重新開機</b><p></p><button>重新開機</button></form>{{end}}{{end}}</html>`))

var reCSI = regexp.MustCompile("\x1b\\[[0-9;?]*[A-Za-z]")

func (r *rescue) handler() http.Handler {
	var mu sync.Mutex
	sid, seen := "", time.Time{}
	fails, until := 0, time.Time{}
	in := func(q *http.Request) bool {
		c, err := q.Cookie("nas_rescue")
		mu.Lock()
		defer mu.Unlock()
		if err != nil || sid == "" || c.Value != sid || time.Since(seen) > time.Hour {
			return false
		}
		seen = time.Now()
		return true
	}
	page := func(w http.ResponseWriter, q *http.Request, msg string) {
		d := map[string]any{"Msg": msg, "Ready": r.ready(), "Dev": r.dev, "In": in(q)}
		if d["In"].(bool) {
			r.lmu.Lock()
			d["Busy"], d["Last"], d["Log"] = r.busy, r.last, reCSI.ReplaceAllString(tail(r.log.String(), 20000), "")
			busy := r.busy != ""
			d["Ready"] = r.ready() || busy // the check takes the disk away
			r.lmu.Unlock()
			ts := []rescueTask{}
			for _, t := range rescueTasks {
				if r.can(t) && !t.NoWeb {
					ts = append(ts, t)
				}
			}
			d["Tasks"] = ts
			if !busy {
				l, _ := usbUpdates()
				d["Files"] = slices.DeleteFunc(l, func(u USBUpdate) bool { return u.Error != "" })
			}
		}
		rescueHeaders(w)
		rescuePage.Execute(w, d)
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, q *http.Request) { page(w, q, "") })
	m.HandleFunc("POST /login", func(w http.ResponseWriter, q *http.Request) {
		q.Body = http.MaxBytesReader(w, q.Body, 16<<10)
		mu.Lock()
		wait := time.Until(until)
		mu.Unlock()
		if wait > 0 {
			page(w, q, "錯誤次數太多，請 5 分鐘後再試")
			return
		}
		if err := r.load(); err != nil {
			page(w, q, "讀不到 NAS 的設定，請先用螢幕和鍵盤修復")
			return
		}
		s := view()
		u := s.user(q.FormValue("u"))
		ok := u != nil && u.Admin && !u.off() && u.From == "" && checkPass(u.Hash, q.FormValue("p")) && (u.TOTP == "" || checkTOTP(u.TOTP, strings.TrimSpace(q.FormValue("c"))))
		mu.Lock()
		if ok {
			fails, sid, seen = 0, randID(32), time.Now()
			http.SetCookie(w, &http.Cookie{Name: "nas_rescue", Value: sid, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
		} else if fails++; fails >= 5 {
			fails, until = 0, time.Now().Add(5*time.Minute)
		}
		mu.Unlock()
		if !ok {
			page(w, q, "帳號、密碼或驗證碼不正確")
			return
		}
		http.Redirect(w, q, "/", http.StatusSeeOther)
	})
	m.HandleFunc("POST /do", func(w http.ResponseWriter, q *http.Request) {
		q.Body = http.MaxBytesReader(w, q.Body, 16<<10)
		if !in(q) {
			page(w, q, "請先登入")
			return
		}
		key := q.FormValue("t")
		if key == "reboot" {
			page(w, q, "正在重新開機")
			go func() { time.Sleep(time.Second); r.power(true) }()
			return
		}
		i := slices.IndexFunc(rescueTasks, func(t rescueTask) bool { return t.Key == key && !t.NoWeb && r.can(t) })
		if i < 0 {
			page(w, q, "這個項目現在不能執行")
			return
		}
		go r.do(rescueTasks[i], q.FormValue("a"), func(string) {})
		time.Sleep(300 * time.Millisecond)
		http.Redirect(w, q, "/", http.StatusSeeOther)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		if r.inst {
			r.installHandler(w, q)
		} else {
			m.ServeHTTP(w, q)
		}
	})
}

func rescueHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
}

func tail(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[len(s)-n:], "")
	}
	return s
}

func (r *rescue) web() {
	h := r.handler()
	for ; ; time.Sleep(3 * time.Second) {
		if r.cert == "" {
			if err := ensureCert(); err != nil {
				continue
			}
			r.cert = filepath.Join(stateDir, "tls")
		}
		f := &tlsFiles{dir: r.cert}
		srv := &http.Server{Addr: ":5001", Handler: h, ReadHeaderTimeout: 15 * time.Second, IdleTimeout: time.Minute, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: f.get}}
		srv.ListenAndServeTLS("", "") // the port is taken while nasd still stops
	}
}

// ---- the installed way in ----

const (
	rescueGrub = "/etc/grub.d/11_nas_rescue"
	rescueCfg  = "/etc/default/grub.d/94-nas-rescue.cfg"
)

var rescueUnits = map[string]string{
	"nas-rescue.service": `# Written by nasd
[Unit]
Description=NAS rescue mode
DefaultDependencies=no
Conflicts=nasd.service nas-console.service getty@tty1.service shutdown.target
After=nasd.service nas-console.service plymouth-start.service
Before=shutdown.target

[Service]
ExecStartPre=-/usr/bin/plymouth quit
ExecStart=/opt/nas/bin/nasd rescue
Restart=always
RestartSec=2
StandardInput=tty-force
StandardOutput=tty
StandardError=journal
TTYPath=/dev/tty1
TTYReset=yes
KillMode=mixed
IgnoreSIGPIPE=no
`,
	"nas-rescue.target": `# Written by nasd
[Unit]
Description=NAS rescue mode
Requires=basic.target nas-rescue.service
After=basic.target nas-rescue.service
Wants=systemd-networkd.service systemd-resolved.service
AllowIsolate=yes
`,
	// Called when nasd failed again and again, from the version before the
	// last update, because the new program itself may be the problem.
	"nas-fallback.service": `# Written by nasd
[Unit]
Description=Bring the NAS software back
DefaultDependencies=no

[Service]
Type=oneshot
# Versions before 0.7.11 expect these to run, also when their module was not added.
ExecStartPre=-/bin/sh -c 'systemctl enable docker.socket docker.service; systemctl start --no-block docker.socket docker.service; [ ! -x /usr/bin/virsh ] || { systemctl enable libvirtd; systemctl start --no-block libvirtd; }'
ExecStart=/bin/sh -c 'for n in /opt/nas/previous/nasd /opt/nas/bin/nasd; do [ -x $n ] && cp $n /opt/nas/nasd-fallback && /opt/nas/nasd-fallback fallback && exit 0; done; exit 1'
`,
	// Linux asks for the root password here, which nobody has.
	"emergency.service.d/nas.conf": rescueDrop,
	"rescue.service.d/nas.conf":    rescueDrop,
}

const rescueDrop = `# Written by nasd
[Service]
ExecStart=
ExecStart=-/opt/nas/bin/nasd rescue
StandardInput=tty-force
TTYPath=/dev/tty1
`

const rescueEntry = `#!/bin/sh
# Written by nasd: the start menu entry of the rescue mode
set -e
t=$(mktemp)
trap 'rm -f "$t"' EXIT
sed -e 's/^CLASS="/&--unrestricted /' -e "s/gnulinux-simple-/nas-rescue-/" /etc/grub.d/10_linux > "$t"
GRUB_DISTRIBUTOR="NAS Rescue"
GRUB_CMDLINE_LINUX="$GRUB_CMDLINE_LINUX systemd.unit=nas-rescue.target"
GRUB_DISABLE_RECOVERY=true
export GRUB_DISTRIBUTOR GRUB_CMDLINE_LINUX GRUB_DISABLE_RECOVERY
sh "$t" 2>/dev/null | awk '/^menuentry /{p=1} p{print} p&&/^}/{exit}'
`

// setupRescue makes rescue mode reachable. It is safe to repeat.
func setupRescue() error {
	var errs []error
	changed := false
	put := func(p, s string, mode os.FileMode) bool {
		if b, _ := os.ReadFile(p); string(b) == s {
			return false
		}
		err := os.MkdirAll(filepath.Dir(p), 0o755)
		if err == nil {
			err = writeFile(p, s, mode)
		}
		if err != nil {
			errs = append(errs, err)
		}
		return true
	}
	for n, s := range rescueUnits {
		changed = put(unitDir+"/"+n, s, 0o644) || changed
	}
	if changed {
		run("systemctl", "daemon-reload")
	}
	if _, err := os.Stat("/boot/grub/grub.cfg"); err == nil {
		a := put(rescueGrub, rescueEntry, 0o755)
		b := put(rescueCfg, "# Written by nasd: time to choose the rescue mode\nGRUB_TIMEOUT_STYLE=menu\nGRUB_TIMEOUT=5\nGRUB_RECORDFAIL_TIMEOUT=10\n", 0o644)
		c, _ := os.ReadFile("/boot/grub/grub.cfg")
		if a || b || !bytes.Contains(c, []byte("nas-rescue.target")) {
			if _, err := runOpt(cmdOpt{Timeout: 5 * time.Minute}, "update-grub"); err != nil {
				os.Remove(rescueGrub)
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// ---- from the stick ----

const mnt = "/mnt/nas"

// mount looks for the disk with the NAS software. It leaves the volumes alone.
func (r *rescue) mount() {
	r.root, r.dev, r.bad = "", "", ""
	os.MkdirAll(mnt, 0o755)
	run("udevadm", "settle", "--timeout=30")
	// Ubuntu installs itself on LVM by default.
	out, _ := run("lvm", "vgs", "--noheadings", "-o", "vg_name")
	for _, v := range strings.Fields(out) {
		if !strings.HasPrefix(v, "nas_") {
			run("lvm", "vgchange", "-ay", v)
		}
	}
	run("udevadm", "settle", "--timeout=30")
	devs, err := lsblk()
	if err != nil {
		r.bad = err.Error()
		return
	}
	if r.mountZFS() {
		return
	}
	damaged := ""
	for _, b := range rootCandidates(devs) {
		if _, err := run("mount", "-t", b.FSType, "-o", "ro", b.Path, mnt); err != nil {
			if b.FSType == "ext4" && (damaged == "" || b.Label != "") {
				damaged = b.Path
				r.bad = err.Error()
			}
			continue
		}
		_, e1 := os.Stat(mnt + "/opt/nas")
		_, e2 := os.Stat(mnt + "/var/lib/nasd")
		if e1 == nil && e2 == nil {
			r.dev = b.Path
			if _, err := run("mount", "-o", "remount,rw", mnt); err != nil {
				r.bad = err.Error()
				run("umount", mnt)
				return
			}
			r.root = mnt
			stateDir = mnt + "/var/lib/nasd"
			return
		}
		run("umount", mnt)
	}
	r.dev = damaged
}

// mountZFS opens a system that the installer put on a ZFS mirror.
func (r *rescue) mountZFS() bool {
	run("modprobe", "zfs")
	if _, err := run("zpool", "import", "-f", "-N", "-R", mnt, "-d", "/dev", sysPool); err != nil {
		return false
	}
	if _, err := run("zfs", "mount", sysPool+"/ROOT/nas"); err != nil {
		r.bad = err.Error()
		run("zpool", "export", sysPool)
		return false
	}
	r.root, r.dev = mnt, sysPool
	stateDir = mnt + "/var/lib/nasd"
	return true
}

// rootCandidates are file systems that can hold Ubuntu. Members of RAID or ZFS
// and everything on USB is left out.
func rootCandidates(devs []blockDev) []blockDev {
	l := []blockDev{}
	for _, d := range devs {
		if d.Tran == "usb" {
			continue
		}
		d.walk(func(b blockDev) {
			if (b.FSType == "ext4" || b.FSType == "xfs" || b.FSType == "btrfs") && !strings.HasPrefix(b.Name, "nas_") && !strings.HasPrefix(b.Name, "zd") {
				l = append(l, b)
			}
		})
	}
	return l
}

type fstabLine struct{ dev, dir, fs string }

// systemMounts are the parts of the system that may have their own partition.
func systemMounts(fstab string) []fstabLine {
	l := []fstabLine{}
	for _, x := range strings.Split(fstab, "\n") {
		f := strings.Fields(x)
		if len(f) >= 3 && !strings.HasPrefix(f[0], "#") && slices.Contains([]string{"/boot", "/boot/efi", "/usr", "/var"}, f[1]) {
			l = append(l, fstabLine{f[0], f[1], f[2]})
		}
	}
	slices.SortFunc(l, func(a, b fstabLine) int { return strings.Compare(a.dir, b.dir) })
	return l
}

// binds completes the installed system for chroot.
func (r *rescue) binds() error {
	if _, err := os.Stat(r.root + "/proc/1"); err == nil {
		return nil
	}
	b, _ := os.ReadFile(r.root + "/etc/fstab")
	for _, m := range systemMounts(string(b)) {
		if _, err := run("findmnt", "-n", "--mountpoint", r.root+m.dir); err == nil {
			continue // the installer has it mounted already
		}
		dev, err := run("findfs", m.dev)
		if err != nil {
			dev = m.dev
		}
		if _, err := run("mount", "-t", m.fs, strings.TrimSpace(dev), r.root+m.dir); err != nil && m.dir != "/boot/efi" {
			return err
		}
	}
	for _, d := range []string{"/dev", "/sys", "/proc", "/run"} {
		if _, err := run("mount", "--rbind", d, r.root+d); err != nil {
			return err
		}
	}
	// Name servers for apt, from the answer of the DHCP server.
	fs, _ := filepath.Glob("/run/net-*.conf")
	dns := ""
	for _, f := range fs {
		b, _ := os.ReadFile(f)
		for _, l := range strings.Split(string(b), "\n") {
			if k, v, _ := strings.Cut(l, "="); strings.HasPrefix(k, "IPV4DNS") {
				if v = strings.Trim(v, "'"); net.ParseIP(v) != nil && v != "0.0.0.0" {
					dns += "nameserver " + v + "\n"
				}
			}
		}
	}
	os.MkdirAll("/run/systemd/resolve", 0o755)
	return os.WriteFile("/run/systemd/resolve/stub-resolv.conf", []byte(dns), 0o644)
}

func (r *rescue) umount() {
	run("sync")
	for range 3 {
		if _, err := run("umount", "-R", mnt); err != nil {
			run("umount", "-R", "-l", mnt)
		}
	}
	run("zpool", "export", sysPool)
}

func (r *rescue) fsck(log func(string)) error {
	if r.dev == "" {
		return errors.New("找不到系統硬碟")
	}
	if r.dev == sysPool {
		_, err := runOpt(cmdOpt{Timeout: 3 * time.Hour, Log: log}, "zpool", "scrub", "-w", sysPool)
		return err
	}
	fs, err := run("blkid", "-o", "value", "-s", "TYPE", r.dev)
	if err != nil {
		return err
	}
	dev := r.dev
	r.umount()
	r.root, stateDir = "", "/run/nas-rescue/state"
	defer r.mount()
	o := cmdOpt{Timeout: 6 * time.Hour, Log: log}
	switch strings.TrimSpace(fs) {
	case "ext4":
		_, err = runOpt(o, "e2fsck", "-f", "-y", dev)
		// 1 and 2 mean repaired.
		if err != nil && (strings.Contains(err.Error(), "exit status 1）") || strings.Contains(err.Error(), "exit status 2）")) {
			err = nil
		}
	case "xfs":
		_, err = runOpt(o, "xfs_repair", dev)
	default:
		// btrfs repairs itself while mounted; its repair tool can do harm.
		_, err = runOpt(o, "btrfs", "check", "--readonly", dev)
	}
	return err
}

// previousInfo is for the page.
func previousInfo() map[string]string {
	m := map[string]string{"version": "", "blocked": ""}
	if v := prevVersion(); v != "" && v != version {
		m["version"] = v
		if err := canGoBack(); err != nil {
			m["blocked"] = err.Error()
		}
	}
	return m
}
