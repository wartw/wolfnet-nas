package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// zgroup is one top-level vdev: a mirror, a raidz group or a single disk.
type zgroup struct {
	Type  string   // mirror, raidz1…, disk
	Name  string   // as zpool calls it, for example mirror-0
	Disks []string // kernel names
	Devs  []string // as zpool calls them
}

// parseGroups reads "zpool status -P" and the same with -L, which shows the
// kernel names. Cache, log and spare devices are left out.
func parseGroups(plain, real, pool string) []zgroup {
	a, b := strings.Split(plain, "\n"), strings.Split(real, "\n")
	var out []zgroup
	in := false
	for i, l := range a {
		t := strings.TrimSpace(l)
		f := strings.Fields(t)
		switch {
		case strings.HasPrefix(t, "NAME"):
			in = true
			continue
		case strings.HasPrefix(t, "errors:"):
			in = false
		}
		if !in || len(f) < 2 || i >= len(b) || len(strings.Fields(b[i])) == 0 {
			if in && len(f) == 1 {
				in = false // "cache", "spares" or "logs"
			}
			continue
		}
		depth := (len(strings.TrimPrefix(l, "\t")) - len(strings.TrimLeft(strings.TrimPrefix(l, "\t"), " "))) / 2
		disk := baseDisk(filepath.Base(strings.Fields(b[i])[0]))
		switch {
		case depth == 1 && (strings.HasPrefix(f[0], "mirror-") || strings.HasPrefix(f[0], "raidz")):
			out = append(out, zgroup{Type: strings.SplitN(f[0], "-", 2)[0], Name: f[0]})
		case depth == 1 && strings.HasPrefix(f[0], "/"):
			out = append(out, zgroup{"disk", f[0], []string{disk}, []string{f[0]}})
		case depth > 1 && strings.HasPrefix(f[0], "/") && len(out) > 0:
			g := &out[len(out)-1]
			g.Disks, g.Devs = append(g.Disks, disk), append(g.Devs, f[0])
		}
	}
	return out
}

func zpoolGroups(pool string) ([]zgroup, error) {
	a, err := run("zpool", "status", "-P", pool)
	if err != nil {
		return nil, err
	}
	b, err := run("zpool", "status", "-PL", pool)
	return parseGroups(a, b, pool), err
}

func zfsLevel(g []zgroup) string {
	switch {
	case len(g) == 0:
		return ""
	case g[0].Type != "disk" && g[0].Type != "mirror":
		return g[0].Type
	case g[0].Type == "mirror" && len(g) == 1:
		return "mirror"
	case g[0].Type == "mirror":
		return "raid10"
	}
	return "stripe"
}

func zpoolSize(pool string) (size, alloc int64) {
	out, _ := run("zpool", "list", "-Hp", "-o", "size,allocated", pool)
	if f := strings.Fields(out); len(f) == 2 {
		size, _ = strconv.ParseInt(f[0], 10, 64)
		alloc, _ = strconv.ParseInt(f[1], 10, 64)
	}
	return
}

func planZFS(p *ChangePlan, v Volume, info VolumeInfo, r ChangeReq) {
	groups, err := zpoolGroups(v.Name)
	if err != nil {
		p.check(false, "block", "", err.Error())
		return
	}
	size := func(l []Disk) (low, sum int64) {
		for _, d := range l {
			sum += d.Size
			if low == 0 || d.Size < low {
				low = d.Size
			}
		}
		return
	}
	all, _ := listDisks()
	sizeOf := func(name string) int64 {
		for _, d := range all {
			if d.Name == name {
				return d.Size
			}
		}
		return 0
	}
	low, sum := size(p.new)
	_, alloc := zpoolSize(v.Name)
	copyHours := func(b int64) float64 { return float64(b) / 80e6 / 3600 }
	switch r.ID {
	case "move":
		data := int64(dataDisks(p.opt.Level, len(p.new))) * low
		if p.opt.Level == "stripe" {
			data = sum
		}
		p.After.Size = data * 95 / 100
		p.check(info.Used*115/100 < p.After.Size, "block", "新硬碟放得下全部資料", "新硬碟約 "+gb(p.After.Size)+"，放不下現有的 "+gb(info.Used)+" 加上必要的空間")
		p.Hours = copyHours(info.Used)
		p.risk("pause", "最後切換時，檔案服務、Docker、S3 和 LUN 會停止幾分鐘。請先通知使用的人，並關閉使用 LUN 的主機。")
		p.risk("keepold", "新增硬碟會變成 "+v.Name+"。舊硬碟不會自動清空，請確認新的正常後再自己清除。")
		return
	case "add", "to:raid10", "to:mirror":
		tooSmall := false
		switch {
		case v.Level == "mirror" && r.ID == "add" || v.Level == "stripe" && r.ID != "add":
			// Copies of disks that are there.
			big := int64(0)
			for _, g := range groups {
				for _, d := range g.Disks {
					big = max(big, sizeOf(d))
				}
			}
			tooSmall = low < big
			p.Hours = copyHours(alloc / int64(len(groups)))
		case v.Level == "stripe":
			p.After.Size += sum * 95 / 100
		case strings.HasPrefix(v.Level, "raidz"):
			p.After.Size += int64(dataDisks(v.Level, len(p.new))) * low * 95 / 100
			for _, g := range groups {
				if len(g.Disks) != len(p.new) {
					p.check(false, "warn", "", fmt.Sprintf("原本每組 %d 顆，新的一組是 %d 顆。數量不同會讓速度和空間利用不平均", len(g.Disks), len(p.new)))
					break
				}
			}
			p.risk("forever", "RAID-Z 的硬碟加入後不能再移除。")
		default:
			for i := 0; i+1 < len(p.new); i += 2 {
				p.After.Size += min(p.new[i].Size, p.new[i+1].Size) * 95 / 100
			}
		}
		p.check(!tooSmall, "block", "新硬碟的容量足夠", "新硬碟太小，每顆至少要和原本的一樣大")
	case "remove", "to:stripe":
		if v.Level == "mirror" {
			return
		}
		out := int64(0)
		for _, g := range groups {
			k := 0
			for _, d := range g.Disks {
				if slices.Contains(r.Drop, d) {
					k++
				}
			}
			switch {
			case r.ID == "to:stripe" && k != 1:
				p.check(false, "block", "", "每組鏡像都要選剛好一顆移除。這一組是："+strings.Join(g.Disks, "、"))
			case r.ID == "remove" && k != 0 && k != len(g.Disks):
				p.check(false, "block", "", "要移除整組鏡像。同一組的硬碟是："+strings.Join(g.Disks, "、"))
			case r.ID == "remove" && k > 0:
				out += sizeOf(g.Disks[0])
			}
		}
		if r.ID == "remove" {
			total, _ := zpoolSize(v.Name)
			p.After.Size -= out * 95 / 100
			p.check(alloc*115/100 < total-out, "block", "其餘硬碟放得下現有資料", "其餘硬碟放不下現有資料，請先刪除或搬走一些")
			p.Hours = copyHours(alloc)
		}
	}
}

func changeZFS(log func(string), v Volume, p *ChangePlan, r ChangeReq) error {
	if r.ID == "move" {
		return moveZFS(log, v, p)
	}
	groups, err := zpoolGroups(v.Name)
	if err != nil {
		return err
	}
	var paths []string
	for _, d := range p.new {
		if err := cleanDisk(log, d); err != nil {
			return err
		}
		paths = append(paths, byID(d))
	}
	attach := func(g zgroup, path string) error {
		return steps(log, []string{"zpool", "attach", "-f", v.Name, g.Devs[0], path})
	}
	switch {
	case v.Level == "mirror" && r.ID == "add", v.Level == "stripe" && r.ID == "to:mirror":
		for _, q := range paths {
			if err := attach(groups[0], q); err != nil {
				return err
			}
		}
	case v.Level == "stripe" && r.ID == "to:raid10":
		for i, g := range groups {
			if err := attach(g, paths[i]); err != nil {
				return err
			}
		}
	case r.ID == "add" || r.ID == "to:raid10":
		if err := steps(log, append([]string{"zpool", "add", "-f", v.Name}, zfsSpec(p.opt.Level, paths)...)); err != nil {
			return err
		}
	default:
		for _, g := range groups {
			hit := 0
			for i, d := range g.Disks {
				if !slices.Contains(r.Drop, d) {
					continue
				}
				if hit++; r.ID == "remove" && v.Level != "mirror" {
					continue
				}
				if err := steps(log, []string{"zpool", "detach", v.Name, g.Devs[i]}); err != nil {
					return err
				}
			}
			if hit > 0 && r.ID == "remove" && v.Level != "mirror" {
				if err := steps(log, []string{"zpool", "remove", v.Name, g.Name}); err != nil {
					return err
				}
				if err := waitZFS(log, v.Name, "remove"); err != nil {
					return err
				}
			}
		}
	}
	if err := waitZFS(log, v.Name, "resilver"); err != nil {
		return err
	}
	if err := syncZFSLevel(v.Name); err != nil {
		return err
	}
	left := dataMembers(v)
	for _, d := range p.old {
		if slices.Contains(left, d.Name) {
			return errors.New(d.Name + " 還在使用中，沒有移除成功")
		}
		if err := cleanDisk(log, d); err != nil {
			return err
		}
	}
	return nil
}

// waitZFS releases opMu, because this takes hours. The caller holds it.
func waitZFS(log func(string), pool, what string) error {
	opMu.Unlock()
	defer opMu.Lock()
	log("等待 " + what + " 完成\n")
	_, err := runOpt(cmdOpt{Timeout: 60 * 24 * time.Hour}, "zpool", "wait", "-t", what, pool)
	return err
}

// syncZFSLevel writes down what the pool looks like now. It also runs at start,
// in case the machine stopped during a change; ZFS itself goes on by itself.
func syncZFSLevel(name string) error {
	g, err := zpoolGroups(name)
	if err != nil {
		return err
	}
	l := zfsLevel(g)
	s := view()
	if v := s.volume(name); l == "" || v == nil || v.Level == l {
		return nil
	}
	return update(func(s *State) error { s.volume(name).Level = l; return nil })
}

// ---- move to other disks ----

func moveZFS(log func(string), v Volume, p *ChangePlan) (err error) {
	tmp, old := "nasmove-"+v.Name, "old-"+v.Name+"-"+time.Now().Format("0102")
	var paths []string
	for _, d := range p.new {
		if err := cleanDisk(log, d); err != nil {
			return err
		}
		paths = append(paths, byID(d))
	}
	// Not in the cache file: after a restart the half copy is not started, and
	// its disks can simply be used again.
	create := append([]string{"zpool", "create", "-f", "-o", "ashift=12", "-o", "cachefile=none", "-O", "mountpoint=none", tmp}, zfsSpec(p.opt.Level, paths)...)
	if err := steps(log, create); err != nil {
		return err
	}
	snap := func(k string) string { return v.Name + "@nasmove-" + k }
	clean := func(pool string) {
		for _, k := range []string{"1", "2"} {
			run("zfs", "destroy", "-r", pool+"@nasmove-"+k)
		}
	}
	switched := false
	defer func() {
		if err != nil && !switched {
			run("zpool", "destroy", "-f", tmp)
			clean(v.Name)
		}
	}()
	clean(v.Name)
	if err := steps(log, []string{"zfs", "snapshot", "-r", snap("1")}); err != nil {
		return err
	}
	send := func(args ...string) error {
		a := append([]string{"-R", "-w", "-h"}, args...)
		log("$ zfs send " + strings.Join(a, " ") + " | zfs recv " + tmp + "\n")
		return pipe(log, append([]string{"zfs", "send"}, a...), []string{"zfs", "recv", "-F", "-u", "-d", "-x", "mountpoint", tmp})
	}
	log("複製資料，期間可以繼續使用\n")
	opMu.Unlock()
	err = send(snap("1"))
	opMu.Lock()
	if err != nil {
		return err
	}
	log("停止服務，複製最後的變動\n")
	pauseServices()
	defer resumeServices()
	if err := steps(log, []string{"zfs", "snapshot", "-r", snap("2")}); err != nil {
		return err
	}
	if err := send("-I", snap("1"), snap("2")); err != nil {
		return err
	}
	if err := sameSnapshots(v.Name, tmp); err != nil {
		return err
	}
	for i := 0; ; i++ {
		if err = steps(log, []string{"zpool", "export", v.Name}); err == nil {
			break
		}
		if i == 5 {
			return fmt.Errorf("還有程式在使用 %s，沒有切換，資料維持在原本的硬碟：%w", v.Name, err)
		}
		time.Sleep(3 * time.Second)
	}
	back := func(e error) error {
		run("zpool", "import", "-d", "/dev/disk/by-id", v.Name)
		return e
	}
	if err := steps(log, []string{"zpool", "export", tmp}); err != nil {
		return back(err)
	}
	// The old pool gets another name first, so that two pools with one name never exist.
	if err := steps(log, []string{"zpool", "import", "-N", "-d", "/dev/disk/by-id", v.Name, old}, []string{"zpool", "export", old}); err != nil {
		return back(err)
	}
	if err := steps(log, []string{"zpool", "import", "-N", "-d", "/dev/disk/by-id", tmp, v.Name}); err != nil {
		run("zpool", "import", "-d", "/dev/disk/by-id", old, v.Name)
		return err
	}
	switched = true
	if err := steps(log, []string{"zpool", "set", "cachefile=/etc/zfs/zpool.cache", v.Name}, []string{"zfs", "set", "mountpoint=/" + v.Name, v.Name}); err != nil {
		return err
	}
	run("zfs", "mount", "-a")
	if !isMounted("/" + v.Name) {
		return errors.New("新的儲存空間沒有掛載，資料在新舊硬碟上都還在")
	}
	clean(v.Name)
	log("完成。舊硬碟上的資料還在，名稱是 " + old + "\n")
	return syncZFSLevel(v.Name)
}

// sameSnapshots compares the GUIDs that ZFS gives each snapshot. A received
// snapshot has the GUID of its source only when the whole stream was applied.
func sameSnapshots(a, b string) error {
	list := func(pool string) (string, error) {
		out, err := run("zfs", "list", "-Hp", "-r", "-t", "snapshot", "-o", "name,guid", pool)
		l := []string{}
		for _, x := range strings.Split(strings.TrimSpace(out), "\n") {
			if strings.Contains(x, "@nasmove-2") {
				l = append(l, strings.TrimPrefix(x, pool))
			}
		}
		slices.Sort(l)
		return strings.Join(l, "\n"), err
	}
	x, err := list(a)
	if err != nil {
		return err
	}
	y, err := list(b)
	if err != nil {
		return err
	}
	if x == "" || x != y {
		return errors.New("複製後的資料和原本不同，沒有切換")
	}
	return nil
}

// pausedVMs were running before the services stopped.
var pausedVMs []string

func pauseServices() {
	pausedVMs = nil
	for id, st := range domStates() {
		if st != "off" {
			pausedVMs = append(pausedVMs, id)
		}
	}
	if err := stopVMs("", 2*time.Minute); err != nil {
		eventIn(catApp, "error", err.Error())
	}
	run("systemctl", "stop", "docker.socket", "docker", "smbd", "vsftpd", "nfs-server", "nas-s3")
	run("targetcli", "clearconfig", "confirm=True")
	resetWorkers()
	stopClouds("")
	stopFns("")
	if es, err := os.ReadDir(bindRoot); err == nil {
		for _, e := range es {
			unbind(e.Name())
		}
	}
	run("exportfs", "-ua")
}

func resumeServices() {
	if err := applyServices(); err != nil {
		event("error", "套用檔案服務設定失敗："+err.Error())
	}
	go startClouds("")
	go startFns("")
	if s := view(); s.S3.Enabled {
		if err := startS3(); err != nil {
			eventIn(catShare, "error", err.Error())
		}
	}
	if err := applySAN(); err != nil {
		event("error", "啟動區塊儲存失敗："+err.Error())
	}
	if s := view(); s.has("docker") {
		run("systemctl", "start", "docker.socket", "docker")
	}
	for _, id := range pausedVMs {
		if err := vmPower(id, "start"); err != nil {
			event("error", "虛擬機沒有啟動："+err.Error())
		}
	}
	pausedVMs = nil
}
