package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"nasos/internal/link"
)

/*
Restore of a whole computer

The installation stick starts the broken computer. The page asks for a code
from the NAS and a version, then "nasd pc-restore" runs inside the full system
of the stick, which has all the tools.

A Linux computer comes back from its files: the disks are divided as they
were, the file systems get their old numbers, so that fstab and the start menu
still fit. A Windows computer comes back from the images of its disks.
*/

type pcRestore struct {
	Code    string            `json:"code"`
	Version string            `json:"version"`
	Disks   map[string]string `json:"disks"` // old disk or image -> disk of this computer
}

// pcOffer is what the page shows for a version.
type pcOffer struct {
	link.Offer
	Need  []pcDisk `json:"need"`
	Notes []string `json:"notes"`
}

type pcDisk struct {
	Name string `json:"name"`
	Size int64  `json:"size"` // the least the new disk must have
	Old  int64  `json:"old"`
}

const pcTarget = "/mnt"

// pcRestoreMain is the program inside the system of the stick.
func pcRestoreMain(args []string) error {
	var q pcRestore
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 1<<20)).Decode(&q); err != nil {
		return err
	}
	n, err := q.connect()
	if err != nil {
		return err
	}
	defer n.close()
	if len(args) == 1 && args[0] == "look" {
		o := pcOffer{Offer: n.offer}
		o.Password = ""
		if q.Version != "" {
			if o.Need, o.Notes, err = n.need(q.Version); err != nil {
				return err
			}
		}
		return json.NewEncoder(os.Stdout).Encode(o)
	}
	return n.restore(q, func(s string) { fmt.Print(s) })
}

type pcSource struct {
	offer link.Offer
	url   string
	close func()
	cache string // folder for the lists of files
}

func (q pcRestore) connect() (*pcSource, error) {
	c, err := link.Parse(q.Code)
	if err != nil {
		return nil, errors.New("代碼不完整，請從 NAS 重新複製")
	}
	t := &http.Transport{TLSClientConfig: link.TLS(c.Pin), DialContext: (&net.Dialer{Timeout: 8 * time.Second}).DialContext, ResponseHeaderTimeout: 2 * time.Minute, MaxIdleConnsPerHost: 8}
	var last error
	for _, a := range c.Addrs {
		r, _ := http.NewRequest("GET", "https://"+a+"/offer", nil)
		r.SetBasicAuth(c.ID, c.Token)
		o, err := (&http.Client{Transport: t, Timeout: 3 * time.Minute}).Do(r)
		if err != nil {
			last = err
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(o.Body, 16<<20))
		o.Body.Close()
		if o.StatusCode == http.StatusUnauthorized {
			return nil, errors.New("代碼已經失效，請在 NAS 重新產生")
		}
		n := &pcSource{}
		if o.StatusCode != 200 || json.Unmarshal(b, &n.offer) != nil {
			last = errors.New(o.Status)
			continue
		}
		n.url, n.close, err = link.Door(c, t, func() string { return a }, func() {})
		return n, err
	}
	return nil, fmt.Errorf("連不上 NAS：%w", last)
}

func (n *pcSource) restic(args ...string) *exec.Cmd {
	cache := "--no-cache"
	if n.cache != "" {
		cache = "--cache-dir=" + n.cache
	}
	c := exec.CommandContext(context.Background(), agentDir+"/restic-linux-amd64", append(args, "--no-lock", "--retry-lock", "0s", cache)...)
	c.Env = append(os.Environ(), "RESTIC_REPOSITORY="+n.url, "RESTIC_PASSWORD="+n.offer.Password, "HOME=/tmp", "TMPDIR=/tmp")
	return c
}

func (n *pcSource) version(id string) (link.Version, error) {
	i := slices.IndexFunc(n.offer.Versions, func(v link.Version) bool { return v.ID == id })
	if i < 0 {
		return link.Version{}, errors.New("找不到這個版本")
	}
	return n.offer.Versions[i], nil
}

func (n *pcSource) layout(id string) (l link.Layout, err error) {
	c := n.restic("dump", id, link.LayoutFile)
	var e strings.Builder
	c.Stderr = &e
	b, err := c.Output()
	if err != nil {
		return l, errors.New("讀不到硬碟的分割資料：" + cmp.Or(lastLine(e.String()), err.Error()))
	}
	return l, json.Unmarshal(b, &l)
}

func (n *pcSource) need(id string) (ds []pcDisk, notes []string, err error) {
	v, err := n.version(id)
	if err != nil {
		return nil, nil, err
	}
	now := "bios"
	if _, err := os.Stat("/sys/firmware/efi"); err == nil {
		now = "uefi"
	}
	boot := v.Boot
	if len(v.Parts) > 0 {
		for _, p := range v.Parts {
			ds = append(ds, pcDisk{p.File, p.Size, p.Size})
		}
	} else {
		l, err := n.layout(id)
		if err != nil {
			return nil, nil, err
		}
		p, err := planPC(l)
		if err != nil {
			return nil, nil, err
		}
		boot, notes = l.Boot, p.notes
		for _, d := range p.disks {
			ds = append(ds, pcDisk{d.Name, d.least(), d.Size})
		}
	}
	if boot != "" && boot != now {
		notes = append(notes, fmt.Sprintf("備份的電腦用 %s 開機，這台現在是 %s。還原後請到 BIOS 設定改成 %s。", strings.ToUpper(boot), strings.ToUpper(now), strings.ToUpper(boot)))
	}
	return ds, notes, nil
}

// ---- what has to be built ----

type pcPlan struct {
	disks  []pcPlanDisk
	groups []link.LayoutVG
	fs     []link.LayoutFS
	notes  []string
}

type pcPlanDisk struct {
	link.LayoutDisk
	stretch bool  // the last partition follows the size of the disk
	need    int64 // bytes that the last partition must keep
}

// Partition types that hold others.
var extended = []string{"5", "f", "85"}

// planPC keeps what the computer needs: every disk with a file system that was
// backed up, or with a part of a volume group that has one.
func planPC(l link.Layout) (p pcPlan, err error) {
	if l.Arch != "amd64" {
		return p, errors.New("這支隨身碟只能還原 x86_64 的電腦。其他電腦請先安裝系統，再還原檔案")
	}
	parts := map[string]int{} // partition -> disk
	for i, d := range l.Disks {
		for _, x := range d.Parts {
			parts[x.Path] = i
		}
	}
	vols := map[string]int{} // volume -> group
	for i, g := range l.Groups {
		for _, v := range g.LVs {
			vols[v.Path] = i
		}
	}
	disks, groups := map[int]bool{}, map[int]bool{}
	root := false
	for _, f := range l.FS {
		if g, ok := vols[f.Dev]; ok {
			groups[g] = true
		} else if d, ok := parts[f.Dev]; ok {
			disks[d] = true
		} else {
			p.notes = append(p.notes, fmt.Sprintf("%s 在 RAID、加密或 ZFS 上，不會重建。", cmp.Or(f.Mount, f.Dev)))
			continue
		}
		if mkfsPC(f, "x") == nil {
			p.notes = append(p.notes, fmt.Sprintf("%s 的格式 %s 不能重建。", cmp.Or(f.Mount, f.Dev), f.Type))
			continue
		}
		root = root || f.Mount == "/"
		p.fs = append(p.fs, f)
	}
	if !root {
		return p, errors.New("這台電腦的系統在 RAID、加密或 ZFS 上，不能整台還原。請先安裝系統，再從 NAS 還原檔案")
	}
	for i, g := range l.Groups {
		if !groups[i] {
			continue
		}
		for _, v := range g.PVs {
			d, ok := parts[v]
			if !ok {
				return p, fmt.Errorf("LVM 群組 %s 不在一般的分割區上，不能整台還原", g.Name)
			}
			disks[d] = true
		}
		p.groups = append(p.groups, g)
	}
	for i, d := range l.Disks {
		if !disks[i] {
			continue
		}
		if d.Table != "gpt" && d.Table != "dos" || d.Sector != 512 {
			return p, fmt.Errorf("硬碟 %s 的分割格式不能還原", d.Name)
		}
		x := pcPlanDisk{LayoutDisk: d, stretch: true}
		slices.SortFunc(x.Parts, func(a, b link.LayoutPart) int { return cmp.Compare(a.Start, b.Start) })
		for _, y := range x.Parts {
			if d.Table == "dos" && slices.Contains(extended, strings.TrimLeft(strings.ToLower(y.Type), "0x")) {
				x.stretch = false
			}
		}
		last := x.Parts[len(x.Parts)-1]
		x.need = last.Size * d.Sector
		if x.stretch {
			ok := false
			var used int64
			for _, f := range p.fs {
				if f.Dev == last.Path && f.Type != "swap" {
					ok, used = true, max(used, f.Used)
				}
			}
			if ok {
				// Room for the file system itself and some to work in.
				x.need = min(x.need, used+used/8+512<<20)
			} else if !slices.ContainsFunc(p.groups, func(g link.LayoutVG) bool { return len(g.PVs) == 1 && g.PVs[0] == last.Path }) {
				x.stretch = false
			}
		}
		p.disks = append(p.disks, x)
	}
	return p, nil
}

func (d pcPlanDisk) least() int64 {
	l := d.Parts[len(d.Parts)-1]
	return l.Start*d.Sector + d.need + 1<<20 // GPT keeps a copy at the end
}

// script is the input of sfdisk for a disk of this size.
func (d pcPlanDisk) script(size int64) (string, error) {
	if size < d.least() {
		return "", fmt.Errorf("硬碟太小，%s 至少需要 %.1f GB", d.Name, float64(d.least())/1e9)
	}
	b := "label: " + d.Table + "\n"
	if reLabelID.MatchString(d.ID) {
		b += "label-id: " + d.ID + "\n"
	}
	b += "unit: sectors\nsector-size: 512\n"
	if d.Table == "gpt" {
		b += "first-lba: 34\n"
	}
	b += "\n"
	for i, p := range d.Parts {
		if p.Num < 1 || p.Num > 128 || p.Start < 1 || p.Size < 1 || !rePartType.MatchString(p.Type) {
			return "", errors.New("備份裡的分割資料不正確")
		}
		n := p.Size
		if i == len(d.Parts)-1 && d.stretch {
			n = (size-1<<20)/d.Sector - p.Start
			n -= n % 2048
			if d.Table == "dos" {
				n = min(n, 1<<32-1-p.Start)
			}
		}
		b += fmt.Sprintf("%d : start=%d, size=%d, type=%s", p.Num, p.Start, n, p.Type)
		if d.Table == "gpt" {
			if reUUID.MatchString(p.UUID) {
				b += ", uuid=" + p.UUID
			}
			if p.Name != "" && !strings.ContainsAny(p.Name, "\"\\\n\r") {
				b += `, name="` + p.Name + `"`
			}
			if p.Attrs != "" && !strings.ContainsAny(p.Attrs, "\"\\\n\r") {
				b += `, attrs="` + p.Attrs + `"`
			}
		}
		if p.Active {
			b += ", bootable"
		}
		b += "\n"
	}
	return b, nil
}

var (
	reLabelID  = regexp.MustCompile(`^[0-9A-Fa-fx-]{4,40}$`)
	rePartType = regexp.MustCompile(`^[0-9A-Fa-f-]{1,40}$`)
	reLVMName  = regexp.MustCompile(`^[a-zA-Z0-9+_.][a-zA-Z0-9+_.-]{0,126}$`)
)

// mkfsPC gives the command that makes the file system anew, nil if there is
// none. New features stay off, so that the start menu of an older system can
// still read it.
func mkfsPC(f link.LayoutFS, dev string) []string {
	uuid := reUUID.MatchString(f.UUID)
	with := func(a []string, ok bool, x ...string) []string {
		if ok {
			a = append(a, x...)
		}
		return a
	}
	label := f.Label != "" && f.Label[0] != '-'
	var a []string
	switch f.Type {
	case "ext2", "ext3", "ext4":
		a = []string{"mkfs." + f.Type, "-q", "-F"}
		if f.Type == "ext4" {
			a = append(a, "-O", "^orphan_file,^metadata_csum_seed")
		}
		a = with(with(a, uuid, "-U", f.UUID), label, "-L", f.Label)
	case "xfs":
		a = with(with([]string{"mkfs.xfs", "-q", "-f", "-i", "nrext64=0"}, uuid, "-m", "bigtime=0,inobtcount=0,uuid="+f.UUID), label, "-L", f.Label)
	case "btrfs":
		a = with(with([]string{"mkfs.btrfs", "-q", "-f"}, uuid, "-U", f.UUID), label, "-L", f.Label)
	case "vfat":
		a = []string{"mkfs.vfat"}
		if f.Size > 64<<20 {
			a = append(a, "-F", "32")
		}
		id := strings.ReplaceAll(f.UUID, "-", "")
		a = with(with(a, len(id) == 8 && reHex.MatchString(id), "-i", id), label, "-n", f.Label)
	case "swap":
		a = with(with([]string{"mkswap", "-q", "-f"}, uuid, "-U", f.UUID), label, "-L", f.Label)
	default:
		return nil
	}
	return append(a, dev)
}

var reHex = regexp.MustCompile(`^[0-9A-Fa-f]+$`)

// ---- the work ----

func diskSize(dev string) (int64, error) {
	f, err := os.Open(dev)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return f.Seek(0, io.SeekEnd)
}

func (n *pcSource) restore(q pcRestore, log func(string)) error {
	v, err := n.version(q.Version)
	if err != nil {
		return err
	}
	need, _, err := n.need(q.Version)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, d := range need {
		t := q.Disks[d.Name]
		if t == "" || seen[t] {
			return errors.New("每顆舊硬碟都要選一顆不同的新硬碟")
		}
		seen[t] = true
		size, err := diskSize(t)
		if err != nil {
			return err
		}
		if size < d.Size {
			return fmt.Errorf("%s 太小，至少需要 %.1f GB", t, float64(d.Size)/1e9)
		}
	}
	log("清空硬碟\n")
	run("vgchange", "-an")
	for t := range seen {
		if _, err := run("wipefs", "-a", t); err != nil {
			return err
		}
	}
	if len(v.Parts) > 0 {
		return n.images(v, q, log)
	}
	return n.files(v, q, log)
}

func (n *pcSource) images(v link.Version, q pcRestore, log func(string)) error {
	for _, p := range v.Parts {
		t := q.Disks[p.File]
		log(fmt.Sprintf("寫入 %s，%d GB\n", t, p.Size>>30))
		f, err := os.OpenFile(t, os.O_WRONLY|os.O_EXCL, 0)
		if err != nil {
			return err
		}
		// Empty places need not be written if the disk can clear itself.
		_, clear := run("blkdiscard", "-z", "-f", t)
		c := n.restic("dump", p.ID, p.File)
		var e strings.Builder
		c.Stderr = &e
		out, err := c.StdoutPipe()
		if err == nil {
			err = c.Start()
		}
		if err != nil {
			f.Close()
			return err
		}
		size, _ := diskSize(t)
		done, err := copyImage(f, io.LimitReader(out, size), clear == nil, func(d int64) {
			log(fmt.Sprintf("  %d%%\n", d*100/max(p.Size, 1)))
		})
		if err == nil {
			err = f.Sync()
		}
		if err != nil {
			c.Process.Kill()
		}
		werr := c.Wait()
		f.Close()
		if err := cmp.Or(err, werr); err != nil {
			return errors.New(cmp.Or(lastLine(e.String()), err.Error()))
		}
		if done != p.Size {
			return errors.New("資料不完整")
		}
		// GPT has a copy at the end of the disk.
		if size > p.Size {
			run("sgdisk", "-e", t)
		}
	}
	log("還原完成。拔掉隨身碟再重新開機。\n")
	return nil
}

func copyImage(f io.WriterAt, r io.Reader, skip bool, at func(int64)) (done int64, err error) {
	b, zero := make([]byte, 4<<20), make([]byte, 4<<20)
	last := time.Now()
	for {
		n, err := io.ReadFull(r, b)
		if n > 0 && !(skip && bytes.Equal(b[:n], zero[:n])) {
			if _, err := f.WriteAt(b[:n], done); err != nil {
				return done, err
			}
		}
		done += int64(n)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return done, nil
		}
		if err != nil {
			return done, err
		}
		if time.Since(last) > 20*time.Second {
			last = time.Now()
			at(done)
		}
	}
}

func (n *pcSource) files(v link.Version, q pcRestore, log func(string)) (err error) {
	l, err := n.layout(v.ID)
	if err != nil {
		return err
	}
	p, err := planPC(l)
	if err != nil {
		return err
	}
	log("分割硬碟\n")
	at := map[string]string{} // old partition or volume -> new
	for _, d := range p.disks {
		t := q.Disks[d.Name]
		size, err := diskSize(t)
		if err != nil {
			return err
		}
		s, err := d.script(size)
		if err != nil {
			return err
		}
		if _, err := runOpt(cmdOpt{Stdin: s}, "sfdisk", "--wipe", "always", "--wipe-partitions", "always", t); err != nil {
			return err
		}
		for _, x := range d.Parts {
			at[x.Path] = partOf(t, x.Num)
		}
	}
	run("udevadm", "settle", "--timeout=30")
	// The system of the stick cannot be written, and LVM keeps copies in /etc.
	noCopy := []string{"--config", "backup { backup=0 archive=0 }"}
	for _, g := range p.groups {
		if !reLVMName.MatchString(g.Name) || g.Extent < 1 {
			return errors.New("備份裡的 LVM 資料不正確")
		}
		a := append([]string{"vgcreate"}, append(noCopy, "-y", "-s", fmt.Sprint(g.Extent, "b"), g.Name)...)
		for _, v := range g.PVs {
			if _, err := run("pvcreate", append(noCopy, "-y", "-ff", at[v])...); err != nil {
				return err
			}
			a = append(a, at[v])
		}
		if _, err := run(a[0], a[1:]...); err != nil {
			return err
		}
		for _, v := range g.LVs {
			if !reLVMName.MatchString(v.Name) || v.Size < 1 {
				continue
			}
			if _, err := run("lvcreate", append(noCopy, "-y", "-W", "y", "-Z", "y", "-L", fmt.Sprint(v.Size, "b"), "-n", v.Name, g.Name)...); err != nil {
				return fmt.Errorf("建立 LVM 磁碟失敗：%w", err)
			}
			at[v.Path] = "/dev/" + g.Name + "/" + v.Name
		}
	}
	run("udevadm", "settle", "--timeout=30")
	log("建立檔案系統\n")
	made := map[string]bool{}
	for _, f := range p.fs {
		if !made[f.Dev] {
			made[f.Dev] = true
			c := mkfsPC(f, at[f.Dev])
			if _, err := run(c[0], c[1:]...); err != nil {
				return err
			}
			// Subvolumes come first, they are mounted by name.
			if f.Type == "btrfs" {
				if err := subvolumes(at[f.Dev], p.fs, f.Dev); err != nil {
					return err
				}
			}
		}
	}
	defer func() {
		run("sync")
		if _, e := run("umount", "-R", pcTarget); e != nil && err == nil {
			run("umount", "-R", "-l", pcTarget)
		}
		run("vgchange", "-an")
	}()
	for _, f := range p.fs {
		if f.Mount == "" {
			continue
		}
		dir := filepath.Join(pcTarget, path.Clean("/"+f.Mount))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		a := []string{"-t", f.Type}
		if f.Type == "btrfs" && f.Sub != "" {
			a = append(a, "-o", "subvol=/"+f.Sub)
		}
		if _, err := run("mount", append(a, at[f.Dev], dir)...); err != nil {
			return err
		}
	}
	log("複製檔案\n")
	// Without the lists at hand every folder is a question to the NAS. They go
	// on the new disk, as memory may be short.
	n.cache = pcTarget + "/.nas-restore"
	defer os.RemoveAll(n.cache)
	c := n.restic("restore", v.ID, "--target", pcTarget, "--json")
	var e strings.Builder
	c.Stderr = &e
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	dec, last, full := json.NewDecoder(out), time.Now(), false
	for {
		var m struct {
			Type string  `json:"message_type"`
			Done float64 `json:"percent_done"`
		}
		if dec.Decode(&m) != nil {
			io.Copy(io.Discard, out)
			break
		}
		if m.Type == "status" && time.Since(last) > 15*time.Second {
			last = time.Now()
			if m.Done < 1 {
				log(fmt.Sprintf("  %.0f%%\n", m.Done*100))
			} else if !full {
				full = true
				log("設定檔案的權限和時間\n")
			}
		}
	}
	if err := c.Wait(); err != nil {
		// Some attributes don't fit every file system; files that are missing do matter.
		return errors.New("複製檔案失敗：" + cmp.Or(lastLine(e.String()), err.Error()))
	}
	log("設定開機\n")
	return bootPC(l, q.Disks, p, log)
}

// subvolumes makes all of one btrfs, parents first.
func subvolumes(dev string, fs []link.LayoutFS, old string) error {
	var l []string
	for _, f := range fs {
		if f.Dev == old && f.Sub != "" {
			l = append(l, path.Clean("/"+f.Sub))
		}
	}
	if len(l) == 0 {
		return nil
	}
	slices.Sort(l)
	top := "/run/nas-btrfs"
	os.MkdirAll(top, 0o700)
	if _, err := run("mount", "-t", "btrfs", "-o", "subvolid=5", dev, top); err != nil {
		return err
	}
	defer run("umount", top)
	for _, s := range slices.Compact(l) {
		if s == "/" {
			continue
		}
		os.MkdirAll(path.Dir(top+s), 0o755)
		if _, err := run("btrfs", "subvolume", "create", top+s); err != nil {
			return err
		}
	}
	return nil
}

func bootPC(l link.Layout, disks map[string]string, p pcPlan, log func(string)) error {
	for d, m := range map[string]os.FileMode{"/proc": 0o555, "/sys": 0o555, "/dev": 0o755, "/run": 0o755, "/tmp": 0o777 | os.ModeSticky, "/var/tmp": 0o777 | os.ModeSticky} {
		os.MkdirAll(pcTarget+d, 0o755)
		os.Chmod(pcTarget+d, m)
	}
	// Files for swapping are not in the backup.
	b, _ := os.ReadFile(pcTarget + "/etc/fstab")
	for _, x := range strings.Split(string(b), "\n") {
		f := strings.Fields(x)
		if len(f) > 2 && f[2] == "swap" && (f[0] == "/swapfile" || f[0] == "/swap.img") && !isThere(pcTarget+f[0]) {
			s := pcTarget + f[0]
			if _, err := run("dd", "if=/dev/zero", "of="+s, "bs=1M", "count=2048"); err == nil {
				os.Chmod(s, 0o600)
				run("mkswap", s)
			} else {
				os.Remove(s)
			}
		}
	}
	if isThere(pcTarget + "/etc/selinux/config") {
		os.WriteFile(pcTarget+"/.autorelabel", nil, 0o644)
	}
	for _, d := range []string{"/dev", "/sys", "/proc", "/run"} {
		if _, err := run("mount", "--rbind", d, pcTarget+d); err != nil {
			return err
		}
		run("mount", "--make-rslave", pcTarget+d)
	}
	in := func(a ...string) error {
		_, err := runOpt(cmdOpt{Timeout: time.Hour, Env: []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}}, "chroot", append([]string{pcTarget}, a...)...)
		return err
	}
	// Some systems only keep the drivers of the old hardware at hand.
	if isThere(pcTarget+"/usr/bin/dracut") || isThere(pcTarget+"/usr/sbin/dracut") {
		if err := in("dracut", "--regenerate-all", "--force", "--no-hostonly"); err != nil {
			log("開機檔沒有重建，使用備份裡的：" + err.Error() + "\n")
		}
	} else if b, _ := os.ReadFile(pcTarget + "/etc/initramfs-tools/initramfs.conf"); regexp.MustCompile(`(?m)^MODULES=dep`).Match(b) {
		if err := in("update-initramfs", "-u", "-k", "all"); err != nil {
			log("開機檔沒有重建，使用備份裡的：" + err.Error() + "\n")
		}
	}
	// The disk with /boot, or else with the system, is the one that starts.
	start := ""
	for _, f := range p.fs {
		if f.Mount == "/" || f.Mount == "/boot" || f.Mount == "/boot/efi" || f.Mount == "/efi" {
			if d := p.diskOf(f.Dev); d != "" {
				start = disks[d]
			}
		}
	}
	if l.Boot == "uefi" {
		if _, err := os.Stat("/sys/firmware/efi"); err == nil {
			efiEntry(p, disks, log)
		}
		if g, _ := filepath.Glob(pcTarget + "/boot/efi/EFI/*"); !slices.ContainsFunc(g, func(x string) bool { return strings.EqualFold(path.Base(x), "BOOT") }) {
			in("grub-install", "--target=x86_64-efi", "--efi-directory=/boot/efi", "--removable", "--no-nvram")
		}
	} else {
		cmd := "grub-install"
		if isThere(pcTarget + "/usr/sbin/grub2-install") {
			cmd = "grub2-install"
		}
		if err := in(cmd, "--target=i386-pc", start); err != nil {
			return fmt.Errorf("檔案已還原，但開機程式沒有裝好：%w", err)
		}
	}
	log("還原完成。拔掉隨身碟再重新開機。\n")
	return nil
}

// diskOf names the old disk that a partition or volume was on.
func (p pcPlan) diskOf(dev string) string {
	for _, g := range p.groups {
		if slices.ContainsFunc(g.LVs, func(v link.LayoutLV) bool { return v.Path == dev }) {
			dev = g.PVs[0]
		}
	}
	for _, d := range p.disks {
		if slices.ContainsFunc(d.Parts, func(x link.LayoutPart) bool { return x.Path == dev }) {
			return d.Name
		}
	}
	return ""
}

// efiEntry tells the firmware of this computer where the system starts.
func efiEntry(p pcPlan, disks map[string]string, log func(string)) {
	for _, d := range p.disks {
		for _, x := range d.Parts {
			if !slices.ContainsFunc(p.fs, func(f link.LayoutFS) bool {
				return f.Dev == x.Path && f.Type == "vfat" && strings.Contains(f.Mount, "efi")
			}) {
				continue
			}
			for _, g := range []string{"shimx64.efi", "grubx64.efi", "systemd-bootx64.efi"} {
				m, _ := filepath.Glob(pcTarget + "/boot/efi/EFI/*/" + g)
				m = slices.DeleteFunc(m, func(s string) bool { return strings.EqualFold(path.Base(path.Dir(s)), "BOOT") })
				if len(m) == 0 {
					continue
				}
				name := path.Base(path.Dir(m[0]))
				if _, err := run("efibootmgr", "-q", "-c", "-d", disks[d.Name], "-p", fmt.Sprint(x.Num), "-L", name, "-l", `\EFI\`+name+`\`+g); err != nil {
					log("主機板沒有記下開機項目，會改用預設的開機檔\n")
				}
				return
			}
		}
	}
}

func isThere(p string) bool { _, err := os.Lstat(p); return err == nil }
