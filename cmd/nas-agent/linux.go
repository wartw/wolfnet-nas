//go:build linux

package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"nasos/internal/link"
)

const (
	confDir  = "/etc/nas-agent"
	stateDir = "/var/lib/nas-agent"
	program  = "/usr/local/sbin/nas-agent"
	unitFile = "/etc/systemd/system/nas-agent.service"
	hookExt  = ""
)

const unit = `[Unit]
Description=Backup to the NAS
Wants=network-online.target
After=network-online.target

[Service]
ExecStart=` + program + ` run
Restart=always
RestartSec=20
Nice=10
IOSchedulingClass=best-effort
IOSchedulingPriority=7
KillMode=mixed
TimeoutStopSec=60

[Install]
WantedBy=multi-user.target
`

func low(*exec.Cmd)                 {}
func showRefused(bool)              {} // the journal and "nas-agent status" say it
func interrupt(p *os.Process) error { return p.Signal(syscall.SIGINT) }
func restart() error                { return nil } // systemd starts it again
func hostname() string              { h, _ := os.Hostname(); return h }
func privateDir(d string) error {
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	return os.Chmod(d, 0o700)
}

func onlyRoot(fi os.FileInfo) bool {
	return fi.Sys().(*syscall.Stat_t).Uid == 0 && fi.Mode().Perm()&0o022 == 0
}

// hookCmd runs a hook only if nobody but root could have written it.
func hookCmd(ctx context.Context, f string) *exec.Cmd {
	if fi, err := os.Stat(f); err != nil || !onlyRoot(fi) {
		return exec.CommandContext(ctx, "sh", "-c", "echo 'only root may own and change "+f+"'; exit 1")
	}
	return exec.CommandContext(ctx, f)
}

const stampLog = false // the journal knows the time

var ourPlaces = []string{confDir, stateDir, program, unitFile, "/dev/", "/proc/", "/sys/"}

func serviceLog() []string {
	s, _ := out("journalctl", "-u", "nas-agent", "-n", "200", "-o", "short-iso", "--no-pager", "-q")
	return strings.Split(strings.TrimSpace(s), "\n")
}

// facts are what else may matter about the system.
func facts() (r []string) {
	add := func(n, v string) { r = append(r, n+"："+strings.TrimSpace(v)) }
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		add("核心", string(b))
	}
	if b, err := os.ReadFile("/proc/uptime"); err == nil {
		s, _, _ := strings.Cut(string(b), ".")
		n, _ := strconv.Atoi(s)
		add("已開機", ago(n))
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if n, v, _ := strings.Cut(l, ":"); slices.Contains([]string{"MemTotal", "MemAvailable", "SwapTotal", "SwapFree"}, n) {
				add(n, v)
			}
		}
	}
	var st syscall.Statfs_t
	if syscall.Statfs(stateDir, &st) == nil {
		add("備份程式所在磁碟的可用空間", gb(int64(st.Bavail)*int64(st.Bsize)))
	}
	if v, err := out("systemd-detect-virt"); err == nil {
		add("虛擬機", v)
	}
	o, _ := out("systemctl", "show", "nas-agent", "-p", "LoadState,ActiveState,SubState,UnitFileState,Result,NRestarts,ExecMainStatus")
	for _, l := range strings.Split(strings.TrimSpace(o), "\n") {
		add("服務", l)
	}
	return r
}

func admin() error {
	if os.Geteuid() != 0 {
		return errors.New("請用 root 執行（指令前面加 sudo）。")
	}
	return nil
}

func installed() bool {
	return exists(program) || exists(unitFile) || exists(codeFile()) || exists(spareFile())
}

// doRepair is what a person does about it.
const doRepair = "請執行 sudo nas-agent repair"

func systemctl(a ...string) error {
	if out, err := exec.Command("systemctl", a...).CombinedOutput(); err != nil {
		return errors.New(tail(string(out), err))
	}
	return nil
}

func installService() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if self != program {
		if err := placeSelf(); err != nil {
			return err
		}
	}
	return startService()
}

func startService() error {
	if err := put(unitFile, []byte(unit), 0o644); err != nil {
		return err
	}
	for _, a := range [][]string{{"daemon-reload"}, {"unmask", "-q", "nas-agent"}, {"enable", "-q", "nas-agent"}, {"restart", "nas-agent"}} {
		if err := systemctl(a...); err != nil {
			return err
		}
	}
	return nil
}

func stopService() error { return nil } // a program can be replaced while it runs

// ails says what is wrong with the service, or "".
func ails() string {
	if b, err := os.ReadFile(unitFile); err != nil {
		return "不見了"
	} else if string(b) != unit {
		return "的設定被改過或是舊版的"
	}
	if s, _ := out("systemctl", "is-enabled", "nas-agent"); strings.TrimSpace(s) != "enabled" {
		return "不會在開機時啟動"
	}
	for range 6 { // it may be on its way
		s, _ := out("systemctl", "is-active", "nas-agent")
		switch strings.TrimSpace(s) {
		case "active":
			return ""
		case "activating":
			time.Sleep(5 * time.Second)
			continue
		}
		break
	}
	return "沒有在執行"
}

func checkService(r *report) bool {
	if a := ails(); a != "" {
		r.add(wrong, "備份服務", "%s。%s。", a, doRepair)
		return false
	}
	r.add(fine, "備份服務", "執行中，開機時會自動啟動。")
	return true
}

func mendService(r *report, again bool) {
	a := ails()
	if a == "" && !again {
		r.add(fine, "備份服務", "執行中，開機時會自動啟動。")
		return
	}
	err := startService()
	if err == nil && ails() != "" {
		err = errors.New(ails())
	}
	switch {
	case err != nil:
		r.add(wrong, "備份服務", "無法啟動：%s。原因請看 journalctl -u nas-agent。", err)
	case a == "":
		r.add(fine, "備份服務", "已重新啟動。")
	default:
		r.add(fixed, "備份服務", "%s，已經修好並啟動。", a)
	}
}

func mendEntry(*report) {} // there is no list of installed apps

// checkHook: the commands of the owner are named, not run.
func checkHook(r *report) {
	for _, x := range []string{"before", "after"} {
		f := filepath.Join(confDir, x+hookExt)
		if fi, err := os.Stat(f); err != nil {
			continue
		} else if !onlyRoot(fi) {
			r.add(wrong, "自訂指令", "%s 只能由 root 擁有和修改，否則不會執行。", f)
		} else {
			r.add(fine, "自訂指令", "備份時會執行 %s，這次測試沒有執行。", f)
		}
	}
}

// checkSources looks at what the plan of the NAS reads, and says how much of it is in use.
func checkSources(r *report, p link.Plan) (used int64) {
	checkHook(r)
	if p.What == "paths" {
		checkFolders(r, p)
		return -1
	}
	l, err := layout()
	if err != nil {
		r.add(wrong, "硬碟", "讀不到這台電腦的硬碟分割：%s", err)
		return -1
	}
	n := 0
	for _, f := range l.FS {
		if f.Mount != "" {
			n, used = n+1, used+f.Used
		}
	}
	if n == 0 {
		r.add(wrong, "硬碟", "找不到可以備份的檔案系統。")
		return -1
	}
	r.add(fine, "硬碟", "%d 個檔案系統都讀得到，已使用 %s。", n, gb(used))
	return used
}

// uninstall also works when parts are missing. left names what stays on purpose.
func uninstall() (left []string, err error) {
	if err := admin(); err != nil {
		return nil, err
	}
	exec.Command("systemctl", "disable", "--now", "nas-agent").Run()
	for _, f := range []string{unitFile, stateDir, codeFile(), codeFile() + ".new", program + "-old", program + "-new", program + "-new.part", program + ".new", program} {
		if err := os.RemoveAll(f); err != nil {
			return nil, err
		}
	}
	os.Remove(confDir) // stays with the commands of the owner in it
	exec.Command("systemctl", "daemon-reload").Run()
	exec.Command("systemctl", "reset-failed", "nas-agent").Run()
	return ownFiles(), nil
}

func out(name string, a ...string) (string, error) {
	c := exec.Command(name, a...)
	c.Env = append(os.Environ(), "LC_ALL=C", "LVM_SUPPRESS_FD_WARNINGS=1")
	b, err := c.Output()
	return string(b), err
}

func describe() link.Report {
	r := link.Report{Version: version, OS: goos, Arch: goarch, Name: hostname(), Boot: bootMode()}
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
				r.System = strings.Trim(v, `"`)
			}
		}
	}
	bs, notes, err := blocks()
	if err != nil {
		return r
	}
	r.Notes = notes
	for _, b := range bs {
		if b.Type == "disk" && !strings.HasPrefix(b.Name, "zram") {
			r.Disks = append(r.Disks, link.Disk{Name: b.Name, Model: strings.TrimSpace(b.Model), Size: int64(b.Size)})
		}
	}
	return r
}

func bootMode() string {
	if _, err := os.Stat("/sys/firmware/efi"); err == nil {
		return "uefi"
	}
	return "bios"
}

// num reads numbers that old versions of lsblk write as text.
type num int64

func (n *num) UnmarshalJSON(b []byte) error {
	v, _ := strconv.ParseInt(strings.Trim(string(b), `"`), 10, 64)
	*n = num(v)
	return nil
}

type block struct {
	Name     string  `json:"name"`
	Path     string  `json:"path"`
	Type     string  `json:"type"`
	Size     num     `json:"size"`
	FSType   string  `json:"fstype"`
	Label    string  `json:"label"`
	UUID     string  `json:"uuid"`
	Model    string  `json:"model"`
	Sector   num     `json:"log-sec"`
	MajMin   string  `json:"maj:min"`
	Children []block `json:"children"`
}

// blocks lists every device once, and what a restore could not build again.
func blocks() (flat []block, notes []string, err error) {
	o, err := out("lsblk", "-J", "-b", "-o", "NAME,PATH,TYPE,SIZE,FSTYPE,LABEL,UUID,MODEL,LOG-SEC,MAJ:MIN")
	if err != nil {
		return nil, nil, err
	}
	var t struct {
		Blockdevices []block `json:"blockdevices"`
	}
	if err := json.Unmarshal([]byte(o), &t); err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	note := func(s string) {
		if !slices.Contains(notes, s) {
			notes = append(notes, s)
		}
	}
	var walk func([]block)
	walk = func(l []block) {
		for _, b := range l {
			if b.Type == "loop" || b.Type == "rom" || seen[b.MajMin] {
				continue
			}
			seen[b.MajMin] = true
			switch {
			case b.Type == "crypt" || b.FSType == "crypto_LUKS":
				note("encryption")
			case strings.HasPrefix(b.Type, "raid") || b.FSType == "linux_raid_member":
				note("raid")
			case b.FSType == "zfs_member":
				note("zfs")
			case b.Type == "mpath":
				note("multipath")
			}
			c := b.Children
			b.Children = nil
			flat = append(flat, b)
			walk(c)
		}
	}
	walk(t.Blockdevices)
	return flat, notes, nil
}

type mount struct{ dev, root, at, typ, opts string }

var plainFS = []string{"ext2", "ext3", "ext4", "xfs", "btrfs", "vfat", "f2fs", "zfs"}

// mounts lists the file systems on disks, each once.
func mounts() ([]mount, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseMounts(bufio.NewScanner(f))
}

func parseMounts(s *bufio.Scanner) (r []mount, err error) {
	esc := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	seen := map[string]int{}
	for s.Scan() {
		a, b, ok := strings.Cut(s.Text(), " - ")
		x, y := strings.Fields(a), strings.Fields(b)
		if !ok || len(x) < 6 || len(y) < 3 || !slices.Contains(plainFS, y[0]) {
			continue
		}
		m := mount{x[2], esc.Replace(x[3]), esc.Replace(x[4]), y[0], y[2]}
		if m.typ != "btrfs" && m.root != "/" || strings.HasPrefix(m.at, "/run/") || strings.HasPrefix(m.at, "/media/") || strings.HasPrefix(m.at, "/snap/") || strings.HasPrefix(m.at, "/var/lib/docker/") {
			continue // part of another one, or not here to stay
		}
		k := m.dev + " " + m.root
		if i, ok := seen[k]; ok {
			if len(m.at) < len(r[i].at) {
				r[i] = m
			}
			continue
		}
		seen[k] = len(r)
		r = append(r, m)
	}
	return r, s.Err()
}

func (j *job) work() error {
	var a []string
	if j.plan.What == "paths" {
		for _, e := range j.plan.Exclude {
			a = append(a, "--exclude="+e)
		}
		a = append(a, "--tag", "files", "--exclude-caches", "--")
		n := 0
		for _, p := range j.plan.Paths {
			if _, err := os.Lstat(p); err != nil {
				j.warn = append(j.warn, p+": not found")
				continue
			}
			a, n = append(a, p), n+1
		}
		if n == 0 {
			return errors.New("none of the folders exists")
		}
		return j.save(nil, 0, 1, a...)
	}
	l, err := layout()
	if err != nil {
		return fmt.Errorf("the disks could not be read: %w", err)
	}
	b, _ := json.MarshalIndent(l, "", " ")
	if err := put(link.LayoutFile, b, 0o600); err != nil {
		return err
	}
	ms, err := mounts()
	if err != nil {
		return err
	}
	a = []string{"--tag", "whole", "--one-file-system", "--exclude=" + stateDir + "/cache", "--exclude=/lost+found", "--exclude=/tmp/*", "--exclude=/var/tmp/*", "--exclude=/swapfile", "--exclude=/swap.img", "--exclude=/var/cache/apt/archives/*.deb"}
	for _, e := range j.plan.Exclude {
		a = append(a, "--exclude="+e)
	}
	a = append(a, "--")
	for _, m := range ms {
		a = append(a, m.at)
	}
	return j.save(nil, 0, 1, a...)
}

var reEnd = regexp.MustCompile(`(\d+)$`)

func layout() (l link.Layout, err error) {
	l.Boot, l.Arch = bootMode(), goarch
	bs, _, err := blocks()
	if err != nil {
		return l, err
	}
	ms, err := mounts()
	if err != nil {
		return l, err
	}
	for _, b := range bs {
		if b.Type == "disk" && !strings.HasPrefix(b.Name, "zram") {
			d, err := table(b)
			if err != nil {
				return l, err
			}
			l.Disks = append(l.Disks, d)
		}
		if b.FSType == "swap" {
			l.FS = append(l.FS, link.LayoutFS{Dev: b.Path, Type: "swap", UUID: b.UUID, Label: b.Label, Size: int64(b.Size)})
		}
		for _, m := range ms {
			if m.dev != b.MajMin && !(m.typ == "btrfs" && b.FSType == "btrfs" && btrfsOn(m.at, b.Path)) {
				continue
			}
			f := link.LayoutFS{Dev: b.Path, Type: m.typ, UUID: b.UUID, Label: b.Label, Mount: m.at, Size: int64(b.Size)}
			if m.typ == "btrfs" {
				f.Sub = strings.TrimPrefix(m.root, "/")
			}
			var s syscall.Statfs_t
			if syscall.Statfs(m.at, &s) == nil {
				f.Used = int64(s.Blocks-s.Bfree) * int64(s.Bsize)
			}
			l.FS = append(l.FS, f)
		}
	}
	slices.SortStableFunc(l.FS, func(a, b link.LayoutFS) int { return cmp.Compare(len(a.Mount), len(b.Mount)) })
	l.Groups, err = groups(bs)
	return l, err
}

// btrfsOn: the kernel gives btrfs mounts a device number of their own.
func btrfsOn(at, dev string) bool {
	o, err := out("findmnt", "-n", "-o", "SOURCE", "--mountpoint", at)
	s, _, _ := strings.Cut(strings.TrimSpace(o), "[")
	return err == nil && s == dev
}

func table(b block) (d link.LayoutDisk, err error) {
	d = link.LayoutDisk{Name: b.Path, Size: int64(b.Size), Sector: int64(b.Sector)}
	o, err := out("sfdisk", "--json", b.Path)
	if err != nil {
		return d, nil // an empty disk, or a file system without partitions
	}
	var t struct {
		P struct {
			Label  string `json:"label"`
			ID     string `json:"id"`
			Sector num    `json:"sectorsize"`
			Parts  []struct {
				Node  string `json:"node"`
				Start num    `json:"start"`
				Size  num    `json:"size"`
				Type  string `json:"type"`
				UUID  string `json:"uuid"`
				Name  string `json:"name"`
				Attrs string `json:"attrs"`
				Boot  bool   `json:"bootable"`
			} `json:"partitions"`
		} `json:"partitiontable"`
	}
	if err := json.Unmarshal([]byte(o), &t); err != nil {
		return d, err
	}
	d.Table, d.ID = t.P.Label, t.P.ID
	if t.P.Sector > 0 {
		d.Sector = int64(t.P.Sector)
	}
	for _, p := range t.P.Parts {
		n, _ := strconv.Atoi(reEnd.FindString(p.Node))
		d.Parts = append(d.Parts, link.LayoutPart{Num: n, Path: p.Node, Start: int64(p.Start), Size: int64(p.Size), Type: p.Type, UUID: p.UUID, Name: p.Name, Attrs: p.Attrs, Active: p.Boot})
	}
	return d, nil
}

func groups(bs []block) (r []link.LayoutVG, err error) {
	if !slices.ContainsFunc(bs, func(b block) bool { return b.FSType == "LVM2_member" }) {
		return nil, nil
	}
	rows := func(a ...string) ([][]string, error) {
		o, err := out(a[0], append(a[1:], "--noheadings", "--units", "b", "--nosuffix", "--separator", "\t")...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a[0], err)
		}
		var x [][]string
		for _, l := range strings.Split(o, "\n") {
			if f := strings.Split(strings.TrimSpace(l), "\t"); len(f) > 1 {
				x = append(x, f)
			}
		}
		return x, nil
	}
	vs, err := rows("vgs", "-o", "vg_name,vg_extent_size")
	if err != nil {
		return nil, err
	}
	ps, err := rows("pvs", "-o", "vg_name,pv_name")
	if err != nil {
		return nil, err
	}
	ls, err := rows("lvs", "-o", "vg_name,lv_name,lv_size,lv_dm_path,segtype")
	if err != nil {
		return nil, err
	}
	for _, v := range vs {
		e, _ := strconv.ParseInt(v[1], 10, 64)
		g := link.LayoutVG{Name: v[0], Extent: e}
		for _, p := range ps {
			if p[0] == v[0] {
				g.PVs = append(g.PVs, p[1])
			}
		}
		for _, x := range ls {
			if x[0] == v[0] && len(x) > 4 && (x[4] == "linear" || x[4] == "striped" || strings.HasPrefix(x[4], "raid") || x[4] == "thin") {
				n, _ := strconv.ParseInt(x[2], 10, 64)
				g.LVs = append(g.LVs, link.LayoutLV{Name: x[1], Path: x[3], Size: n})
			}
		}
		r = append(r, g)
	}
	return r, nil
}

func service() error { return loop() }

// window is for Windows, where a person opens the program with a double click.
func window(string) bool { return false }
