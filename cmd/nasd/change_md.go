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

// Goal is what an md volume is being turned into. It is stored before the
// arrays are touched; driveMD looks at the arrays and does what is missing.
type Goal struct {
	Level string   `json:"level"`
	N     int      `json:"n"`    // disks with data; 0 for hybrid: take in every spare
	Add   []string `json:"add"`  // disk ids
	Drop  []string `json:"drop"` // disk ids
}

func sysInt(p string) int64 {
	n, _ := strconv.ParseInt(strings.Fields(sysStr(p) + " 0")[0], 10, 64)
	return n
}

var mdLevels = map[string]string{"basic": "raid1", "raid0": "raid0", "raid1": "raid1", "raid5": "raid5", "raid6": "raid6"}

// usableMiB leaves some space so that a slightly smaller replacement disk still fits.
func usableMiB(size int64) int64 {
	slack := int64(100)
	if size < 100<<30 {
		slack = 16
	}
	return size/mib - 2 - slack
}

func planMD(p *ChangePlan, v Volume, info VolumeInfo) {
	arr := mdArrays(v)
	if len(arr) == 0 {
		p.check(false, "block", "", "找不到磁碟陣列")
		return
	}
	if strings.HasPrefix(v.Level, "hybrid") {
		planHybrid(p, v, info, arr)
		return
	}
	a := arr[0]
	comp := sysInt("/sys/block/"+a.Dev+"/md/component_size") * 1024
	_, part := partGeometry(a.Members[0].Part)
	small := []string{}
	for _, d := range p.new {
		if (1+part+1)*mib > d.Size {
			small = append(small, d.Name)
		}
	}
	p.check(len(small) == 0, "block", "新硬碟的容量足夠", "這些硬碟太小，容量至少要和原本的一樣："+strings.Join(small, "、"))
	from, to := dataDisks(v.Level, p.Before.Disks), dataDisks(p.opt.Level, p.n)
	p.After.Size = p.Before.Size + int64(to-from)*comp
	if to < from {
		need := info.Used + info.Used/10 + 1<<30
		if p.After.Size < 20<<30 {
			need = info.Used + info.Used/10 + 300<<20
		}
		p.check(need < p.After.Size, "block", "縮小後還放得下現有資料", fmt.Sprintf("縮小後約 %s，放不下現有資料 %s 加上必要的空間。請先刪除或搬走一些資料", gb(p.After.Size), gb(info.Used)))
	}
	if free := freeSpace("/var/lib"); to < from {
		p.check(free > 200<<20, "block", "", "系統碟空間不足，無法存放重組用的備份檔")
	}
	// Every block of every disk is read and written once or twice.
	p.Hours = float64(comp) / 60e6 / 3600
	if p.opt.Level != "raid1" && p.opt.Level != "basic" {
		p.Hours *= 2
	}
}

func freeSpace(p string) int64 { _, _, a := statfs(p); return a }

type hyArray struct {
	level string
	n     int
	size  int64 // MiB of each part
}

// hybridAfter works out what new disks do to the layers. used and usable are
// per disk in MiB, new disks have used = 0. It returns the arrays, the number
// of layers that existed before, and an error when a layer can't change.
func hybridAfter(lv string, arr []hyArray, used, usable []int64) ([]hyArray, error) {
	out := slices.Clone(arr)
	used = slices.Clone(used)
	for k := range used {
		if used[k] > 0 {
			continue
		}
		joined := false
		for i := range out {
			if used[k]+out[i].size <= usable[k] {
				out[i].n++
				used[k] += out[i].size
				joined = true
			} else {
				break // smaller than this layer: the rest is too
			}
		}
		if !joined {
			return nil, errors.New("新硬碟太小，至少要和最小的那顆一樣大")
		}
	}
	for i := range arr {
		if out[i].n == arr[i].n || out[i].level != "raid1" {
			continue
		}
		if lv == "hybrid2" || arr[i].n != 2 {
			return nil, errors.New("這個混合 RAID 有一層是多份副本，不能直接加入硬碟")
		}
		out[i].level = "raid5"
	}
	need := map[string]int{"hybrid1": 2, "hybrid2": 4}[lv]
	for {
		var who []int
		size := int64(0)
		for k := range used {
			if r := usable[k] - used[k]; r >= 512 {
				who = append(who, k)
				if size == 0 || r < size {
					size = r
				}
			}
		}
		if len(who) < need {
			return out, nil
		}
		l := hyArray{map[string]string{"hybrid1": "raid5", "hybrid2": "raid6"}[lv], len(who), size}
		if len(who) == 2 {
			l.level = "raid1"
		}
		for _, k := range who {
			used[k] += size
		}
		out = append(out, l)
	}
}

func hybridState(v Volume, arr []mdArray, fresh []Disk) (l []hyArray, disks []Disk, used, usable []int64, err error) {
	all, err := listDisks()
	if err != nil {
		return
	}
	byDisk := map[string]int64{}
	for _, a := range arr {
		if len(a.Members) == 0 {
			err = errors.New("找不到磁碟陣列的硬碟")
			return
		}
		_, size := partGeometry(a.Members[0].Part)
		n := 0
		for _, m := range a.Members {
			byDisk[m.Disk] += size
			if !strings.Contains(m.State, "spare") {
				n++
			}
		}
		l = append(l, hyArray{a.Level, n, size})
	}
	for _, d := range all {
		isNew := slices.ContainsFunc(fresh, func(x Disk) bool { return x.ID == d.ID })
		if byDisk[d.Name] > 0 || isNew {
			disks, used, usable = append(disks, d), append(used, byDisk[d.Name]), append(usable, usableMiB(d.Size))
		}
	}
	return
}

func planHybrid(p *ChangePlan, v Volume, info VolumeInfo, arr []mdArray) {
	l, _, used, usable, err := hybridState(v, arr, p.new)
	var after []hyArray
	if err == nil {
		after, err = hybridAfter(v.Level, l, used, usable)
	}
	if err != nil {
		p.check(false, "block", "", err.Error())
		return
	}
	sum := func(l []hyArray) (t int64) {
		for _, a := range l {
			t += int64(dataDisks(a.level, a.n)) * a.size * mib
		}
		return
	}
	gain := sum(after) - sum(l)
	p.After.Size += gain
	p.check(gain > 0, "block", "可以多出約 "+gb(gain), "目前沒有多出的空間可用。混合 RAID 要至少兩顆硬碟有多出的空間，或加入新硬碟")
	for _, a := range after {
		p.Hours += float64(a.size*mib) / 60e6 / 3600 * 2
	}
}

func changeMD(log func(string), v Volume, p *ChangePlan) error {
	for _, m := range []string{"raid1", "raid456"} {
		run("modprobe", m)
	}
	g := Goal{Level: p.opt.Level, N: p.n}
	for _, d := range p.old {
		g.Drop = append(g.Drop, d.ID)
	}
	for _, d := range p.new {
		g.Add = append(g.Add, d.ID)
	}
	arr := mdArrays(v)
	for _, d := range p.new {
		if err := cleanDisk(log, d); err != nil {
			return err
		}
	}
	if strings.HasPrefix(v.Level, "hybrid") {
		g.N = 0
		if err := joinHybrid(log, v, arr, p.new); err != nil {
			return err
		}
	} else {
		a := arr[0]
		_, size := partGeometry(a.Members[0].Part)
		for _, d := range p.new {
			if err := makePart(log, d, 1, 1, size); err != nil {
				return err
			}
			if a.Level == "raid0" {
				continue // has no spares; the disk joins together with the new level
			}
			if err := steps(log, []string{"mdadm", "/dev/" + a.Dev, "--add", partPath(d.Path, 1)}); err != nil {
				return err
			}
		}
	}
	if err := update(func(s *State) error { s.volume(v.Name).Goal = &g; return nil }); err != nil {
		return err
	}
	return driveMD(log, v.Name)
}

// joinHybrid gives every layer that fits a part of each new disk.
func joinHybrid(log func(string), v Volume, arr []mdArray, fresh []Disk) error {
	for _, d := range fresh {
		pos, n := int64(1), 0
		for _, a := range arr {
			_, size := partGeometry(a.Members[0].Part)
			if pos-1+size > usableMiB(d.Size) {
				break
			}
			n++
			if err := makePart(log, d, n, pos, size); err != nil {
				return err
			}
			if err := steps(log, []string{"mdadm", "/dev/" + a.Dev, "--add", partPath(d.Path, n)}); err != nil {
				return err
			}
			pos += size
		}
	}
	return nil
}

// moreLayers makes new arrays from space that is left at the end of the disks.
func moreLayers(log func(string), v Volume) error {
	arr := mdArrays(v)
	l, disks, used, usable, err := hybridState(v, arr, nil)
	if err != nil {
		return err
	}
	after, err := hybridAfter(v.Level, l, used, usable)
	if err != nil {
		return err
	}
	parts := make([]int, len(disks))
	for k, d := range disks {
		g, _ := filepath.Glob("/sys/block/" + d.Name + "/" + d.Name + "*/partition")
		parts[k] = len(g)
	}
	for i, a := range after[len(l):] {
		var members []string
		for k, d := range disks {
			if usable[k]-used[k] < 512 {
				continue
			}
			parts[k]++
			if err := makePart(log, d, parts[k], 1+used[k], a.size); err != nil {
				return err
			}
			used[k] += a.size
			members = append(members, partPath(d.Path, parts[k]))
		}
		md := fmt.Sprintf("%s%d", v.md(), len(l)+i)
		if err := steps(log, mdCreateArgs(md, a.level, members), []string{"udevadm", "settle"}, []string{"wipefs", "-a", "/dev/md/" + md},
			[]string{"pvcreate", "-ff", "-y", "/dev/md/" + md}, []string{"vgextend", v.vg(), "/dev/md/" + md}); err != nil {
			return err
		}
	}
	return nil
}

func backupFile(v Volume) string { return filepath.Join(stateDir, "reshape-"+v.Tag) }

// grow asks the kernel again when it is not ready yet, which happens for a few
// seconds after a rebuild.
func grow(log func(string), dev string, args ...string) error {
	for i := 0; ; i++ {
		err := steps(log, append([]string{"mdadm", "--grow", dev}, args...))
		if err == nil || i == 9 || !strings.Contains(err.Error(), "initiate reshape") && !strings.Contains(err.Error(), "busy") && !strings.Contains(err.Error(), "performing") {
			return err
		}
		time.Sleep(3 * time.Second)
	}
}

func spares(a mdArray) (l []mdMember) {
	for _, m := range a.Members {
		if strings.Contains(m.State, "spare") && !strings.Contains(m.State, "faulty") {
			l = append(l, m)
		}
	}
	return
}

// driveMD brings the arrays of a volume to its Goal. Every step first looks at
// what is there, so it can be called again at any point. The caller holds opMu.
func driveMD(log func(string), name string) error {
	s := view()
	v := s.volume(name)
	if v == nil || v.Goal == nil {
		return nil
	}
	g := *v.Goal
	arr := mdArrays(*v)
	if len(arr) == 0 {
		return errors.New("找不到磁碟陣列")
	}
	disks, err := listDisks()
	if err != nil {
		return err
	}
	find := func(id string) string {
		for _, d := range disks {
			if d.ID == id {
				return d.Name
			}
		}
		return ""
	}
	for _, a := range arr {
		if err := waitMD(log, a.Dev); err != nil {
			return err
		}
	}
	if g.N == 0 {
		for _, a := range arr {
			if err := absorb(log, a); err != nil {
				return err
			}
		}
		if err := moreLayers(log, *v); err != nil {
			return err
		}
	} else {
		if err := driveArray(log, *v, g, arr[0], find); err != nil {
			return err
		}
	}
	if err := growToFit(log, *v); err != nil {
		return err
	}
	for _, id := range g.Drop {
		for _, d := range disks {
			if d.ID == id {
				if err := cleanDisk(log, d); err != nil {
					return err
				}
			}
		}
	}
	os.Remove(backupFile(*v))
	return update(func(s *State) error {
		x := s.volume(name)
		x.Level, x.Goal = g.Level, nil
		return nil
	})
}

// absorb turns the spares of one hybrid layer into data disks.
func absorb(log func(string), a mdArray) error {
	k := len(spares(mdRefresh(a)))
	if k == 0 {
		return nil
	}
	dev := "/dev/" + a.Dev
	if sysStr("/sys/block/"+a.Dev+"/md/level") == "raid1" {
		if err := grow(log, dev, "--level=5"); err != nil {
			return err
		}
	}
	n := int(sysInt("/sys/block/" + a.Dev + "/md/raid_disks"))
	if err := grow(log, dev, fmt.Sprintf("--raid-devices=%d", n+k)); err != nil {
		return err
	}
	return waitMD(log, a.Dev)
}

func mdRefresh(a mdArray) mdArray {
	a.Members = nil
	ms, _ := filepath.Glob("/sys/block/" + a.Dev + "/md/dev-*")
	for _, m := range ms {
		p := strings.TrimPrefix(filepath.Base(m), "dev-")
		a.Members = append(a.Members, mdMember{p, baseDisk(p), sysStr(m + "/state")})
	}
	a.Level = sysStr("/sys/block/" + a.Dev + "/md/level")
	a.Degraded = int(sysInt("/sys/block/" + a.Dev + "/md/degraded"))
	return a
}

func driveArray(log func(string), v Volume, g Goal, a mdArray, find func(string) string) error {
	dev := "/dev/" + a.Dev
	want := mdLevels[g.Level]
	devs := func(n int) string { return fmt.Sprintf("--raid-devices=%d", n) }
	partOf := func(disk string) string {
		for _, m := range mdRefresh(a).Members {
			if m.Disk == disk && disk != "" {
				return m.Part
			}
		}
		return ""
	}
	for round := 0; ; round++ {
		if round == 20 {
			return errors.New("陣列沒有變成預期的樣子，請查看工作記錄")
		}
		if err := waitMD(log, a.Dev); err != nil {
			return err
		}
		a = mdRefresh(a)
		n := int(sysInt("/sys/block/" + a.Dev + "/md/raid_disks"))
		if a.Degraded > 0 && a.Level != "raid1" {
			// A new disk that could not join before, for example because the
			// power failed just after the level changed.
			added := false
			for _, id := range g.Add {
				if d := find(id); d != "" && partOf(d) == "" {
					if err := steps(log, []string{"mdadm", dev, "--add", partPath("/dev/"+d, 1)}); err != nil {
						return err
					}
					added = true
				}
			}
			if !added {
				return errors.New("過程中有硬碟故障。資料仍可讀取，請先更換故障的硬碟，之後重新啟動 NAS 就會繼續")
			}
			continue
		}
		var err error
		switch {
		case a.Level == want && n == g.N:
			return finishDrop(log, a, g, find, partOf)
		case a.Level == "raid1" && want == "raid1" && g.N < n:
			for _, id := range g.Drop {
				if p := partOf(find(id)); p != "" {
					if err := steps(log, []string{"mdadm", dev, "--fail", "/dev/" + p}, []string{"mdadm", dev, "--remove", "/dev/" + p}); err != nil {
						return err
					}
				}
			}
			err = grow(log, dev, devs(g.N), "--force")
		case a.Level == "raid1" && want == "raid1":
			err = grow(log, dev, devs(g.N))
		case a.Level == "raid1":
			err = grow(log, dev, "--level=5")
		case a.Level == "raid0":
			args := []string{"--level=5", devs(g.N), "--add"}
			for _, id := range g.Add {
				args = append(args, partPath("/dev/"+find(id), 1))
			}
			err = grow(log, dev, args...)
		case a.Level == "raid5" && want == "raid6":
			err = grow(log, dev, "--level=6", devs(n+1))
		case a.Level == "raid6" && want == "raid5":
			err = grow(log, dev, "--level=5", devs(n-1))
		case a.Level == "raid5" && want == "raid1" && n == 2:
			err = grow(log, dev, "--level=1")
		case a.Level == "raid5" && want == "raid1":
			err = shrinkMD(log, v, a, 2)
		case g.N < n:
			err = shrinkMD(log, v, a, g.N)
		default:
			err = grow(log, dev, devs(g.N))
		}
		if err != nil {
			return err
		}
	}
}

// finishDrop takes the chosen disks out. The kernel decides which disks become
// spare after a reshape; when it kept a chosen one, a spare takes its place.
func finishDrop(log func(string), a mdArray, g Goal, find func(string) string, partOf func(string) string) error {
	dev := "/dev/" + a.Dev
	var drop []string
	for _, id := range g.Drop {
		drop = append(drop, find(id))
	}
	for _, d := range drop {
		p := partOf(d)
		if p == "" {
			continue
		}
		cur := mdRefresh(a)
		active := false
		for _, m := range cur.Members {
			active = active || m.Part == p && strings.Contains(m.State, "in_sync")
		}
		if active {
			sp := ""
			for _, m := range spares(cur) {
				if !slices.Contains(drop, m.Disk) {
					sp = m.Part
				}
			}
			if sp == "" {
				return errors.New("沒有可以接手的硬碟")
			}
			if err := steps(log, []string{"mdadm", dev, "--replace", "/dev/" + p, "--with", "/dev/" + sp}); err != nil {
				return err
			}
			if err := waitMD(log, a.Dev); err != nil {
				return err
			}
		}
		if err := steps(log, []string{"mdadm", dev, "--remove", "/dev/" + p}); err != nil {
			return err
		}
	}
	return nil
}

// shrinkMD makes everything on top of the array smaller, from the file system
// down, and then takes disks away. Only btrfs can do this while it is in use.
func shrinkMD(log func(string), v Volume, a mdArray, n int) error {
	md := "/sys/block/" + a.Dev + "/md/"
	size := sysInt(md+"component_size") * int64(dataDisks(a.Level, n)) // KiB
	if sysInt("/sys/block/"+a.Dev+"/size")/2 > size {
		const ext = 4096 // KiB, the LVM default
		lv := (size/ext - 4) * ext
		out, err := run("lvs", "--noheadings", "--nosuffix", "--units", "k", "-o", "lv_size", v.vg()+"/data")
		if err != nil {
			return err
		}
		cur, _ := strconv.ParseFloat(strings.TrimSpace(out), 64)
		if int64(cur) > lv {
			if err := steps(log, []string{"btrfs", "filesystem", "resize", fmt.Sprint(lv * 1024), "/" + v.Name},
				[]string{"lvreduce", "-f", "-y", "-l", fmt.Sprint(lv / ext), v.vg() + "/data"}); err != nil {
				return err
			}
		}
		if err := steps(log, []string{"pvresize", "-y", "--setphysicalvolumesize", fmt.Sprintf("%dk", size), "/dev/" + a.Dev},
			[]string{"mdadm", "--grow", "/dev/" + a.Dev, fmt.Sprintf("--array-size=%d", size)}); err != nil {
			return err
		}
	}
	os.Remove(backupFile(v))
	return grow(log, "/dev/"+a.Dev, fmt.Sprintf("--raid-devices=%d", n), "--backup-file="+backupFile(v))
}

func blocksOf(f string) int64 {
	fi, err := os.Stat(f)
	if err != nil {
		return 0
	}
	return fi.Size()
}

const mdDirty = "/sys/module/md_mod/parameters/start_dirty_degraded"

// wakeMD runs at start, before anything uses the volumes. When the power fails
// in the middle of a change, an array may need its backup file to start. And
// one that is just getting its second parity disk counts as degraded and was
// written to, which the kernel refuses to start by itself. All disks with data
// are there, so that is safe: the kernel then checks the parity again.
func wakeMD() {
	for _, v := range view().Volumes {
		if v.Kind != "md" {
			continue
		}
		if v.Goal == nil {
			wakeDegraded(v)
			continue
		}
		for _, a := range mdArrays(v) {
			dev := "/dev/" + a.Dev
			if a.Failed {
				args := []string{"--assemble", "/dev/md/" + a.Name}
				if f := backupFile(v); blocksOf(f) > 0 {
					args = append(args, "--backup-file="+f)
				}
				if n, _ := strconv.Atoi(sysStr("/sys/block/" + a.Dev + "/md/raid_disks")); n > 0 && len(a.Members) >= n {
					os.WriteFile(mdDirty, []byte("1"), 0o644)
				}
				for _, m := range a.Members {
					args = append(args, "/dev/"+m.Part)
				}
				run("mdadm", "--stop", dev)
				if _, err := run("mdadm", args...); err != nil {
					event("error", "無法啟動 "+v.Name+" 的磁碟陣列："+err.Error())
				}
				os.WriteFile(mdDirty, []byte("0"), 0o644)
				run("udevadm", "settle")
				run("vgchange", "-ay", v.vg())
			}
		}
		if !isMounted("/" + v.Name) {
			run("mount", "/"+v.Name)
		}
	}
}

// wakeDegraded starts the arrays of a volume that lost a disk while the
// machine was off. The system then waits for the disk and does nothing more.
func wakeDegraded(v Volume) {
	var idle []mdArray
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(2 * time.Second) {
		idle = slices.DeleteFunc(mdArrays(v), func(a mdArray) bool { return !a.Failed })
		if len(idle) == 0 || time.Now().After(end) { // slow disks may still come
			break
		}
	}
	if len(idle) == 0 {
		if !isMounted("/" + v.Name) {
			run("vgchange", "-ay", v.vg())
			run("mount", "/"+v.Name)
		}
		return
	}
	for _, a := range idle {
		dev := "/dev/" + a.Dev
		if _, err := run("mdadm", "--run", dev); err == nil {
			event("warn", v.Name+" 少了硬碟，已用剩下的硬碟啟動")
			continue
		}
		// After a power cut the kernel refuses RAID 5 and 6 without a disk,
		// because what was written last may be incomplete. The alternative
		// is to have nothing, so start it and say so.
		os.WriteFile(mdDirty, []byte("1"), 0o644)
		_, err := run("mdadm", "--run", dev)
		os.WriteFile(mdDirty, []byte("0"), 0o644)
		if err != nil {
			event("error", v.Name+" 缺少的硬碟太多，無法啟動。請把拔掉的硬碟接回來，再重新開機")
			return
		}
		event("error", v.Name+" 在不正常關機後又少了硬碟，已用剩下的硬碟啟動。關機前最後寫入的檔案可能不完整，請檢查，並盡快換上新硬碟")
	}
	run("udevadm", "settle")
	run("vgchange", "-ay", v.vg())
	if _, err := run("mount", "/"+v.Name); err != nil && !isMounted("/"+v.Name) {
		event("error", v.Name+" 沒有掛載成功："+err.Error())
	}
}

// resumeMD continues what was going on when the machine stopped.
func resumeMD() {
	for _, v := range view().Volumes {
		if v.Kind != "md" || !isMounted("/"+v.Name) || !claim(v.Name) {
			continue
		}
		go func() {
			defer release(v.Name)
			opMu.Lock()
			defer opMu.Unlock()
			if v.Goal != nil {
				event("info", "繼續變更 "+v.Name)
				for _, a := range mdArrays(v) {
					// Stands still when mdadm did not find its backup file.
					if act := a.Action; act == "reshape" || act == "frozen" || sysStr("/sys/block/"+a.Dev+"/md/reshape_position") != "none" {
						run("systemctl", "stop", "mdadm-grow-continue@"+a.Dev)
						args := []string{"--grow", "--continue", "/dev/" + a.Dev}
						if _, err := os.Stat(backupFile(v)); err == nil {
							args = append(args, "--backup-file="+backupFile(v))
						}
						run("mdadm", args...)
					}
				}
				if err := driveMD(func(string) {}, v.Name); err != nil {
					event("error", "無法完成 "+v.Name+" 的變更："+err.Error())
				} else {
					event("info", v.Name+" 變更完成")
				}
				return
			}
			if err := growToFit(func(string) {}, v); err != nil {
				event("warn", "無法完成 "+v.Name+" 的擴充："+err.Error())
			}
		}()
	}
}
