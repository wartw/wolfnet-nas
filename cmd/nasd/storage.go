package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

/*
Storage layout

md volumes:   disk -> GPT partitions -> one or more md arrays -> LVM volume group
              -> LV "data" -> btrfs/ext4/xfs -> /<vol>
              Hybrid RAID slices disks of different sizes into layers, one
              array per layer, so the extra space of larger disks is usable.
zfs volumes:  whole disks -> zpool <vol> -> one dataset per shared folder
*/

type level struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
	Min  int    `json:"min"`
	Desc string `json:"desc"`
}

var levels = []level{
	{"zfs", "mirror", "ZFS 鏡像", 2, "每份資料存在所有硬碟，只剩一顆也能讀"},
	{"zfs", "raidz1", "ZFS RAID-Z1", 3, "可壞 1 顆，類似 RAID 5"},
	{"zfs", "raidz2", "ZFS RAID-Z2", 4, "可壞 2 顆，類似 RAID 6"},
	{"zfs", "raidz3", "ZFS RAID-Z3", 5, "可壞 3 顆"},
	{"zfs", "raid10", "ZFS 鏡像條帶", 4, "兩兩鏡像再合併，每組可壞 1 顆；需偶數顆"},
	{"zfs", "stripe", "ZFS 單碟／條帶", 1, "沒有容錯，任何一顆壞掉就全毀"},
	{"md", "hybrid1", "混合 RAID（可壞 1 顆）", 2, "不同容量的硬碟可混用，類似群暉 SHR-1"},
	{"md", "hybrid2", "混合 RAID（可壞 2 顆）", 4, "不同容量的硬碟可混用，類似群暉 SHR-2"},
	{"md", "raid1", "RAID 1", 2, "每顆內容相同"},
	{"md", "raid5", "RAID 5", 3, "可壞 1 顆"},
	{"md", "raid6", "RAID 6", 4, "可壞 2 顆"},
	{"md", "raid10", "RAID 10", 4, "兩兩鏡像再合併；需偶數顆"},
	{"md", "raid0", "RAID 0", 2, "速度快，沒有容錯"},
	{"md", "linear", "JBOD", 2, "容量相加，沒有容錯"},
	{"md", "basic", "Basic（單碟）", 1, "沒有容錯，之後可加碟變成 RAID 1"},
}

func findLevel(kind, id string) *level {
	for i := range levels {
		if levels[i].Kind == kind && levels[i].ID == id {
			return &levels[i]
		}
	}
	return nil
}

type blockDev struct {
	Name     string     `json:"name"`
	Path     string     `json:"path"`
	Size     int64      `json:"size"`
	Type     string     `json:"type"`
	Model    string     `json:"model"`
	Serial   string     `json:"serial"`
	WWN      string     `json:"wwn"`
	Rota     bool       `json:"rota"`
	Tran     string     `json:"tran"`
	Label    string     `json:"label"`
	PartName string     `json:"partlabel"`
	FSType   string     `json:"fstype"`
	Mounts   []string   `json:"mountpoints"`
	RO       bool       `json:"ro"`
	RM       bool       `json:"rm"`
	Children []blockDev `json:"children"`
}

type Smart struct {
	OK          *bool    `json:"ok"`
	Temp        int      `json:"temp"`
	Hours       int      `json:"hours"`
	Reallocated int64    `json:"reallocated"`
	Pending     int64    `json:"pending"`
	Wear        int      `json:"wear"`
	SelfTest    string   `json:"selfTest"`
	Offline     int64    `json:"offline"`  // sectors that cannot be corrected
	Reported    int64    `json:"reported"` // reads that could not be corrected
	Timeouts    int64    `json:"timeouts"`
	CRC         int64    `json:"crc"`
	Media       int64    `json:"media"` // NVMe and SAS: uncorrected errors
	Critical    bool     `json:"critical"`
	TestFailed  bool     `json:"testFailed"`
	Testing     bool     `json:"testing"`
	Failing     []string `json:"failing"` // attributes below the maker's threshold
	at          time.Time
}

type Disk struct {
	Name   string  `json:"name"`
	Path   string  `json:"path"`
	ID     string  `json:"id"` // stable identifier used by the API
	Size   int64   `json:"size"`
	Model  string  `json:"model"`
	Serial string  `json:"serial"`
	SSD    bool    `json:"ssd"`
	Tran   string  `json:"tran"`
	Use    string  `json:"use"` // free, foreign, volume, system
	Volume string  `json:"volume"`
	Smart  Smart   `json:"smart"`
	Health Verdict `json:"health"`
}

func lsblk() ([]blockDev, error) {
	out, err := run("lsblk", "-J", "-b", "-o", "NAME,PATH,SIZE,TYPE,MODEL,SERIAL,WWN,ROTA,TRAN,FSTYPE,LABEL,PARTLABEL,MOUNTPOINTS,RO,RM")
	if err != nil {
		return nil, err
	}
	var r struct {
		D []blockDev `json:"blockdevices"`
	}
	return r.D, json.Unmarshal([]byte(out), &r)
}

func (b blockDev) walk(fn func(blockDev)) {
	fn(b)
	for _, c := range b.Children {
		c.walk(fn)
	}
}

func listDisks() ([]Disk, error) {
	devs, err := lsblk()
	if err != nil {
		return nil, err
	}
	s := view()
	zfsOwner := map[string]string{}
	for _, v := range s.Volumes {
		if v.Kind == "zfs" {
			for _, d := range zpoolStatus(v.Name).Devs {
				zfsOwner[d.Disk] = v.Name
			}
		}
	}
	out := []Disk{}
	sys := []string{}
	for _, b := range devs {
		if slices.ContainsFunc(b.Children, func(c blockDev) bool { return c.PartName == dataName }) {
			sys = systemDisks()
			break
		}
	}
	for _, b := range devs {
		if b.Type != "disk" || b.Size < 64<<20 || strings.HasPrefix(b.Name, "zd") || strings.HasPrefix(b.Name, "zram") || strings.HasPrefix(b.Name, "nbd") {
			continue
		}
		d := Disk{Name: b.Name, Path: b.Path, Size: b.Size, Model: strings.TrimSpace(b.Model), Serial: strings.TrimSpace(b.Serial), SSD: !b.Rota, Tran: b.Tran, Use: "free"}
		d.ID = d.Serial
		if d.ID == "" {
			d.ID = b.WWN
		}
		if d.ID == "" {
			d.ID = d.Name
		}
		b.walk(func(c blockDev) {
			if c.FSType != "" || c.Type != "disk" {
				if d.Use == "free" {
					d.Use = "foreign"
				}
			}
			for _, m := range c.Mounts {
				if m != "" && d.Use != "volume" {
					d.Use = "system"
				}
			}
			if c.Type == "lvm" {
				for _, v := range s.Volumes {
					if v.Kind == "md" && c.Name == v.vg()+"-data" {
						d.Use, d.Volume = "volume", v.Name
					}
				}
			}
			// A hot spare or a member of an array that has not started.
			if (strings.HasPrefix(c.Type, "raid") || c.Type == "md") && d.Use != "volume" {
				if v := mdVolume(c.Name, s.Volumes); v != "" {
					d.Use, d.Volume = "volume", v
				}
			}
		})
		if v := zfsOwner[b.Name]; v != "" {
			d.Use, d.Volume = "volume", v
		}
		if b.RO && d.Use != "system" || slices.Contains(sys, b.Name) {
			d.Use = "system" // also with a volume on it
		}
		d.Smart = smartInfo(d)
		d.Health = d.judge(smartPast(d.ID), s.Health.orDefault())
		out = append(out, d)
	}
	return out, nil
}

// ---- SMART ----

var smartCache = map[string]Smart{}
var smartMu = make(chan struct{}, 1)

func smartInfo(d Disk) Smart { return readSmart(d, true) }

// readSmart asks a disk. cached: up to 10 minutes old is fine, and a sleeping
// disk is not woken only to read its temperature.
func readSmart(d Disk, cached bool) Smart {
	smartMu <- struct{}{}
	defer func() { <-smartMu }()
	a := []string{"-j", "-a", d.Path}
	if cached {
		if c, ok := smartCache[d.ID]; ok && time.Since(c.at) < 10*time.Minute {
			return c
		}
		a = append([]string{"-n", "standby"}, a...)
	}
	out, _ := runOpt(cmdOpt{Timeout: 40 * time.Second}, "smartctl", a...)
	r := parseSmart([]byte(out))
	if r.OK == nil && cached {
		if c, ok := smartCache[d.ID]; ok { // asleep: what is known still counts
			r = c
		}
	}
	r.at = time.Now()
	smartCache[d.ID] = r
	return r
}

func parseSmart(b []byte) Smart {
	var j struct {
		Rate   int `json:"rotation_rate"`
		Status *struct {
			Passed bool `json:"passed"`
		} `json:"smart_status"`
		Temp struct {
			Current int `json:"current"`
		} `json:"temperature"`
		Power struct {
			Hours int `json:"hours"`
		} `json:"power_on_time"`
		ATA struct {
			Table []struct {
				ID     int    `json:"id"`
				Name   string `json:"name"`
				Value  int    `json:"value"`
				Failed string `json:"when_failed"`
				Raw    struct {
					Value int64 `json:"value"`
				} `json:"raw"`
			} `json:"table"`
		} `json:"ata_smart_attributes"`
		NVMe struct {
			Used     int   `json:"percentage_used"`
			Critical int   `json:"critical_warning"`
			Spare    int   `json:"available_spare"`
			Least    int   `json:"available_spare_threshold"`
			Media    int64 `json:"media_errors"`
		} `json:"nvme_smart_health_information_log"`
		Data struct {
			Self struct {
				Status struct {
					Value  int    `json:"value"`
					String string `json:"string"`
				} `json:"status"`
			} `json:"self_test"`
		} `json:"ata_smart_data"`
		NVMeTest struct {
			Now struct {
				Value int `json:"value"`
			} `json:"current_self_test_operation"`
			Table []struct {
				Result struct {
					Value int `json:"value"`
				} `json:"self_test_result"`
			} `json:"table"`
		} `json:"nvme_self_test_log"`
		Defects int64 `json:"scsi_grown_defect_list"`
		SCSI    map[string]struct {
			Bad int64 `json:"total_uncorrected_errors"`
		} `json:"scsi_error_counter_log"`
	}
	var s Smart
	if json.Unmarshal(b, &j) != nil {
		return s
	}
	if j.Status != nil {
		s.OK = &j.Status.Passed
	}
	s.Temp, s.Hours, s.Wear, s.SelfTest = j.Temp.Current, j.Power.Hours, j.NVMe.Used, j.Data.Self.Status.String
	// Bits 4 to 7: 15 is running, 3 to 8 are failures. 1 and 2 were stopped.
	st := j.Data.Self.Status.Value >> 4
	s.Testing, s.TestFailed = st == 15 || j.NVMeTest.Now.Value > 0, st >= 3 && st <= 8
	if t := j.NVMeTest.Table; len(t) > 0 && t[0].Result.Value >= 5 && t[0].Result.Value <= 7 {
		s.TestFailed = true
	}
	n := j.NVMe
	s.Media, s.Critical = n.Media, n.Critical != 0 || n.Least > 0 && n.Spare < n.Least
	s.Reallocated = j.Defects
	for _, e := range j.SCSI {
		s.Media += e.Bad
	}
	left := map[int]int{}
	for _, a := range j.ATA.Table {
		if a.Failed == "now" {
			s.Failing = append(s.Failing, a.Name)
		}
		switch a.ID {
		case 187:
			s.Reported = a.Raw.Value
		case 188:
			s.Timeouts = a.Raw.Value & 0xffff // Seagate packs three counters
		case 198:
			s.Offline = a.Raw.Value
		case 199:
			s.CRC = a.Raw.Value
		case 177, 231, 233:
			left[a.ID] = a.Value
		case 5:
			s.Reallocated = a.Raw.Value
		case 197:
			s.Pending = a.Raw.Value
		}
	}
	for _, id := range []int{231, 233, 177} { // life left of a SATA SSD
		if v, ok := left[id]; ok && j.Rate == 0 && v > 0 && v <= 100 {
			s.Wear = 100 - v
			break
		}
	}
	return s
}

// ---- volume status ----

type Member struct {
	Disk  string `json:"disk"`
	State string `json:"state"`
	Role  string `json:"role"`
}

type VolumeInfo struct {
	Volume
	LevelName string   `json:"levelName"`
	Mounted   bool     `json:"mounted"`
	Size      int64    `json:"size"`
	Used      int64    `json:"used"`
	Avail     int64    `json:"avail"`
	Health    string   `json:"health"` // healthy, degraded, rebuilding, changing, failed
	Detail    string   `json:"detail"`
	Progress  float64  `json:"progress"`
	Members   []Member `json:"members"`
	Actions   []string `json:"actions"`
	OnSystem  string   `json:"onSystem"` // see placeOf
}

func volumeInfo(v Volume) VolumeInfo {
	i := VolumeInfo{Volume: v, Health: "healthy", Members: []Member{}, Progress: -1}
	if l := findLevel(v.Kind, v.Level); l != nil {
		i.LevelName = l.Name
	}
	i.Mounted = isMounted("/" + v.Name)
	parts := []string{}
	if v.Kind == "zfs" {
		parts = volumeParts(v)
		z := zpoolStatus(v.Name)
		i.Health, i.Detail, i.Progress = z.Health, z.Scan, z.Progress
		for _, d := range z.Devs {
			i.Members = append(i.Members, Member{d.Disk, d.State, d.Role})
		}
		if out, err := run("zfs", "get", "-Hp", "-o", "value", "used,available", v.Name); err == nil {
			f := strings.Fields(out)
			if len(f) == 2 {
				i.Used, _ = strconv.ParseInt(f[0], 10, 64)
				i.Avail, _ = strconv.ParseInt(f[1], 10, 64)
				i.Size = i.Used + i.Avail
			}
		}
		i.Actions = []string{"scrub", "spare", "cache"}
		if v.Level != "stripe" {
			i.Actions = append(i.Actions, "replace")
		}
		i.Actions = append(i.Actions, "change")
	} else {
		arrays := mdArrays(v)
		if len(arrays) == 0 {
			i.Health, i.Detail = "failed", "找不到磁碟陣列"
		}
		for _, a := range arrays {
			for _, m := range a.Members {
				parts = append(parts, m.Part)
				i.Members = append(i.Members, Member{m.Disk, m.State, a.Dev + " " + a.Level})
			}
			if a.Action != "" && a.Action != "idle" && a.Action != "frozen" {
				i.Detail = map[string]string{"recover": "重建中", "resync": "初始同步中", "reshape": "變更中", "check": "檢查中", "repair": "修復中"}[a.Action]
				i.Progress = a.Progress
			}
			if a.Failed {
				i.Health = "failed"
			} else if a.Degraded > 0 && i.Health != "failed" {
				i.Health = "degraded"
				if a.Action == "recover" {
					i.Health = "rebuilding"
				} else if v.Goal != nil && a.Action == "reshape" && len(a.Members) >= v.Goal.N && !slices.ContainsFunc(a.Members, func(m mdMember) bool { return strings.Contains(m.State, "faulty") }) {
					i.Health = "changing" // RAID 5 to 6 counts as degraded until the second parity is written
				}
			}
		}
		if i.Mounted {
			i.Size, i.Used, i.Avail = statfs("/" + v.Name)
		}
		i.Actions = []string{"scrub"}
		switch v.Level {
		case "raid1", "raid5", "raid6":
			i.Actions = append(i.Actions, "replace", "spare")
		case "raid10":
			i.Actions = append(i.Actions, "replace", "spare")
		case "hybrid1", "hybrid2":
			i.Actions = append(i.Actions, "replace")
		}
	}
	if v.Kind == "md" {
		i.Actions = append(i.Actions, "change")
	}
	if i.OnSystem = placeOf(parts); i.OnSystem != "" {
		i.Actions = []string{"scrub"} // its disks come and go with the system
	}
	if v.Goal != nil && i.Detail == "" {
		i.Detail = "正在變更成 " + findLevel(v.Kind, v.Goal.Level).Name
	}
	if !i.Mounted {
		i.Health = "failed"
		if i.Detail == "" {
			i.Detail = "尚未掛載"
		}
	}
	rememberInfo(i)
	return i
}

type zdev struct{ Disk, State, Role string }
type zstat struct {
	Health, Scan string
	Progress     float64
	Devs         []zdev
}

func zpoolStatus(pool string) zstat {
	out, err := run("zpool", "status", "-PL", pool)
	if err != nil {
		return zstat{Health: "failed", Scan: "找不到儲存池", Progress: -1}
	}
	return parseZpool(out, pool)
}

var rePct = regexp.MustCompile(`([\d.]+)% done`)

func parseZpool(out, pool string) zstat {
	z := zstat{Health: "failed", Progress: -1}
	in, role := false, "資料"
	for _, l := range strings.Split(out, "\n") {
		t := strings.TrimSpace(l)
		if m := rePct.FindStringSubmatch(t); m != nil {
			z.Progress, _ = strconv.ParseFloat(m[1], 64)
		}
		switch {
		case strings.HasPrefix(t, "state:"):
			switch strings.TrimSpace(t[6:]) {
			case "ONLINE":
				z.Health = "healthy"
			case "DEGRADED":
				z.Health = "degraded"
			}
		case strings.HasPrefix(t, "scan:"):
			s := strings.TrimSpace(t[5:])
			switch {
			case strings.HasPrefix(s, "resilver in progress"):
				z.Scan = "重建中"
			case strings.HasPrefix(s, "scrub in progress"):
				z.Scan = "檢查中"
			case strings.HasPrefix(s, "scrub repaired"):
				z.Scan = "上次檢查：" + strings.TrimPrefix(s, "scrub ")
			}
		case strings.HasPrefix(t, "config:"):
			in = true
		case strings.HasPrefix(t, "errors:"):
			in = false
		case in && t != "":
			f := strings.Fields(t)
			switch f[0] {
			case "NAME", pool:
			case "cache":
				role = "快取"
			case "spares":
				role = "熱備援"
			case "logs":
				role = "寫入日誌"
			default:
				grp := strings.HasPrefix(f[0], "mirror-") || strings.HasPrefix(f[0], "raidz") || strings.HasPrefix(f[0], "replacing-") || strings.HasPrefix(f[0], "spare-")
				if !grp && len(f) > 1 {
					z.Devs = append(z.Devs, zdev{baseDisk(filepath.Base(f[0])), f[1], role})
				}
			}
		}
	}
	if z.Health == "degraded" && z.Scan == "重建中" {
		z.Health = "rebuilding"
	}
	return z
}

var rePart = regexp.MustCompile(`^(sd[a-z]+|vd[a-z]+|hd[a-z]+|xvd[a-z]+)\d+$|^(nvme\d+n\d+|mmcblk\d+|loop\d+)p\d+$`)

func baseDisk(n string) string {
	if m := rePart.FindStringSubmatch(n); m != nil {
		return m[1] + m[2]
	}
	return n
}

type mdMember struct{ Part, Disk, State string }
type mdArray struct {
	Dev, Name, Level, Action string
	Degraded                 int
	Failed                   bool
	Progress                 float64
	Members                  []mdMember
}

func mdName(dev string) string {
	out, _ := run("mdadm", "--detail", "--export", "/dev/"+dev)
	for _, l := range strings.Split(out, "\n") {
		if n, ok := strings.CutPrefix(l, "MD_NAME="); ok {
			if i := strings.LastIndex(n, ":"); i >= 0 {
				n = n[i+1:]
			}
			return n
		}
	}
	return ""
}

func mdVolume(dev string, vols []Volume) string {
	real := dev
	if p, err := filepath.EvalSymlinks("/dev/md/" + dev); err == nil {
		real = filepath.Base(p)
	}
	n := mdName(real)
	for _, v := range vols {
		if v.Kind == "md" && strings.HasPrefix(n, v.md()) {
			return v.Name
		}
	}
	return ""
}

func sysStr(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

func mdArrays(v Volume) []mdArray {
	return arraysNamed(func(n string) bool { return strings.HasPrefix(n, v.md()) })
}

func arraysNamed(mine func(string) bool) []mdArray {
	out := []mdArray{}
	dirs, _ := filepath.Glob("/sys/block/md*/md")
	for _, d := range dirs {
		dev := filepath.Base(filepath.Dir(d))
		n := mdName(dev)
		if !mine(n) {
			continue
		}
		a := mdArray{Dev: dev, Name: n, Level: sysStr(d + "/level"), Action: sysStr(d + "/sync_action"), Progress: -1}
		a.Degraded, _ = strconv.Atoi(sysStr(d + "/degraded"))
		switch sysStr(d + "/array_state") {
		case "inactive", "broken", "clear":
			a.Failed = true
		}
		if f := strings.Fields(sysStr(d + "/sync_completed")); len(f) == 3 {
			x, _ := strconv.ParseFloat(f[0], 64)
			y, _ := strconv.ParseFloat(f[2], 64)
			if y > 0 {
				a.Progress = float64(int(x/y*1000)) / 10
			}
		}
		ms, _ := filepath.Glob(d + "/dev-*")
		for _, m := range ms {
			p := strings.TrimPrefix(filepath.Base(m), "dev-")
			a.Members = append(a.Members, mdMember{p, baseDisk(p), sysStr(m + "/state")})
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// ---- create ----

type layer struct {
	Level string
	Disks []int // indexes into the disk list
	Start int64 // MiB
	Size  int64 // MiB
}

const mib = 1 << 20

// planLayers decides how disks are cut into arrays. sizes are in bytes.
func planLayers(lv string, sizes []int64) ([]layer, error) {
	n := len(sizes)
	usable := make([]int64, n)
	for i, s := range sizes {
		// Leave some space so that a replacement disk that is slightly
		// smaller than the original still fits.
		slack := int64(100)
		if s < 100<<30 {
			slack = 16
		}
		usable[i] = s/mib - 2 - slack
		if usable[i] < 512 {
			return nil, errors.New("硬碟太小")
		}
	}
	all := make([]int, n)
	low := usable[0]
	for i := range all {
		all[i] = i
		low = min(low, usable[i])
	}
	if lv != "hybrid1" && lv != "hybrid2" {
		if lv == "linear" {
			// One array per disk is not needed: linear accepts mixed sizes,
			// so each partition simply uses its whole disk.
			return []layer{{Level: "linear", Disks: all, Start: 1, Size: 0}}, nil
		}
		m := map[string]string{"basic": "raid1", "raid0": "raid0", "raid1": "raid1", "raid5": "raid5", "raid6": "raid6", "raid10": "raid10"}[lv]
		if m == "" {
			return nil, errors.New("不支援的 RAID 類型")
		}
		return []layer{{Level: m, Disks: all, Start: 1, Size: low}}, nil
	}
	sorted := append([]int64(nil), usable...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	var out []layer
	prev := int64(0)
	for _, s := range sorted {
		if s-prev < 512 {
			continue
		}
		var who []int
		for i, u := range usable {
			if u >= s {
				who = append(who, i)
			}
		}
		l := ""
		switch {
		case lv == "hybrid1" && len(who) == 2:
			l = "raid1"
		case lv == "hybrid1" && len(who) > 2:
			l = "raid5"
		case lv == "hybrid2" && len(who) == 3:
			l = "raid1"
		case lv == "hybrid2" && len(who) > 3:
			l = "raid6"
		}
		if l == "" {
			break // the rest exists on too few disks to be protected
		}
		out = append(out, layer{l, who, 1 + prev, s - prev})
		prev = s
	}
	if len(out) == 0 {
		return nil, errors.New("這些硬碟的容量無法組成混合 RAID")
	}
	return out, nil
}

func partPath(disk string, n int) string {
	c := disk[len(disk)-1]
	if c >= '0' && c <= '9' {
		return fmt.Sprintf("%sp%d", disk, n)
	}
	return fmt.Sprintf("%s%d", disk, n)
}

func byID(d Disk) string {
	links, _ := filepath.Glob("/dev/disk/by-id/*")
	best := ""
	for _, l := range links {
		if t, err := filepath.EvalSymlinks(l); err == nil && t == d.Path {
			b := filepath.Base(l)
			if best == "" || strings.HasPrefix(b, "ata-") || strings.HasPrefix(b, "nvme-") && !strings.HasPrefix(b, "nvme-eui") {
				best = l
			}
		}
	}
	if best == "" {
		return d.Path
	}
	return best
}

func pickDisks(ids []string, wipe bool) ([]Disk, error) {
	all, err := listDisks()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []Disk{}
	for _, id := range ids {
		if seen[id] {
			return nil, errors.New("同一顆硬碟選了兩次")
		}
		seen[id] = true
		var hit []Disk
		for _, d := range all {
			if d.ID == id {
				hit = append(hit, d)
			}
		}
		if len(hit) != 1 {
			return nil, fmt.Errorf("找不到硬碟，或有兩顆硬碟的序號相同：%s", id)
		}
		switch d := hit[0]; {
		case d.Use == "system":
			return nil, fmt.Errorf("%s 正由系統使用，不能選", d.Name)
		case d.Use == "volume":
			return nil, fmt.Errorf("%s 已屬於 %s", d.Name, d.Volume)
		case d.Use == "foreign" && !wipe:
			return nil, fmt.Errorf("%s 上有舊資料，請先勾選「清除硬碟上的資料」", d.Name)
		}
		if hit[0].Use == "foreign" {
			if err := diskLocked(hit[0]); err != nil {
				return nil, err
			}
		}
		out = append(out, hit[0])
	}
	return out, nil
}

// cleanDisk removes everything that could make the kernel claim the disk again.
func cleanDisk(log func(string), d Disk) error {
	devs, err := lsblk()
	if err != nil {
		return err
	}
	for _, b := range devs {
		if b.Path != d.Path {
			continue
		}
		var parts, mds []string
		b.walk(func(c blockDev) {
			switch {
			case c.Type == "part":
				parts = append(parts, c.Path)
			case strings.HasPrefix(c.Type, "raid") || c.Type == "linear" || c.Type == "md":
				mds = append(mds, c.Path)
			case c.Type == "lvm":
				runOpt(cmdOpt{Log: log}, "dmsetup", "remove", "--retry", c.Path)
			}
		})
		for _, m := range mds {
			run("wipefs", "-a", m) // or its old contents would show up in the next array
			run("mdadm", "--stop", m)
		}
		for _, p := range parts {
			run("mdadm", "--zero-superblock", p)
			run("wipefs", "-a", p)
		}
	}
	run("mdadm", "--zero-superblock", d.Path)
	run("zpool", "labelclear", "-f", d.Path)
	if err := steps(log, []string{"wipefs", "-a", d.Path}, []string{"sgdisk", "-Z", d.Path}); err != nil {
		return fmt.Errorf("%s 仍被占用，無法清除：%w", d.Name, err)
	}
	run("partprobe", d.Path)
	run("udevadm", "settle")
	return nil
}

func makePart(log func(string), d Disk, n int, start, size int64) error {
	end := "0"
	if size > 0 {
		end = fmt.Sprintf("+%dM", size)
	}
	if err := steps(log, []string{"sgdisk", "-n", fmt.Sprintf("%d:%dM:%s", n, start, end), "-t", fmt.Sprintf("%d:fd00", n), d.Path}); err != nil {
		return err
	}
	run("partprobe", d.Path)
	run("udevadm", "settle")
	p := partPath(d.Path, n)
	for i := 0; i < 50; i++ {
		if _, err := os.Stat(p); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	run("mdadm", "--stop", "/dev/disk/by-partlabel/none")
	run("mdadm", "--zero-superblock", p)
	return steps(log, []string{"wipefs", "-a", p})
}

type VolumeReq struct {
	Kind  string   `json:"kind"`
	Level string   `json:"level"`
	FS    string   `json:"fs"`
	Disks []string `json:"disks"`
	Wipe  bool     `json:"wipe"`
}

func createVolume(r VolumeReq) (*Job, error) {
	lv := findLevel(r.Kind, r.Level)
	if lv == nil {
		return nil, errors.New("不支援的 RAID 類型")
	}
	if len(r.Disks) < lv.Min {
		return nil, fmt.Errorf("%s 至少需要 %d 顆硬碟", lv.Name, lv.Min)
	}
	if r.Level == "raid10" && len(r.Disks)%2 != 0 {
		return nil, errors.New("RAID 10 需要偶數顆硬碟")
	}
	if r.Level == "basic" && len(r.Disks) != 1 {
		return nil, errors.New("Basic 只能選一顆硬碟")
	}
	if r.Kind == "md" && r.FS != "btrfs" && r.FS != "ext4" && r.FS != "xfs" {
		return nil, errors.New("不支援的檔案系統")
	}
	if ds, err := pickDisks(r.Disks, r.Wipe); err != nil {
		return nil, err
	} else if err := refuseWeak(ds); err != nil {
		return nil, err
	}
	return startJob("建立儲存空間", func(log func(string)) error {
		opMu.Lock()
		defer opMu.Unlock()
		// Check again under the lock: another job may have taken a disk.
		disks, err := pickDisks(r.Disks, r.Wipe)
		if err != nil {
			return err
		}
		for _, d := range disks {
			if err := cleanDisk(log, d); err != nil {
				return err
			}
		}
		v := Volume{Name: freeVolumeName(), Kind: r.Kind, Level: r.Level, FS: r.FS}
		if r.Kind == "zfs" {
			v.FS = "zfs"
			err = createZFS(log, v, disks)
		} else {
			err = createMD(log, &v, disks)
		}
		if err != nil {
			return err
		}
		return addVolume(v)
	}), nil
}

func freeVolumeName() string {
	s := view()
	for i := 1; ; i++ {
		n := fmt.Sprintf("volume%d", i)
		if s.volume(n) == nil && !isMounted("/"+n) && dirEmpty("/"+n) {
			return n
		}
	}
}

func addVolume(v Volume) error {
	os.MkdirAll("/"+v.Name+"/.apps", 0o755)
	return update(func(s *State) error { s.Volumes = append(s.Volumes, v); return nil })
}

func dirEmpty(p string) bool {
	e, err := os.ReadDir(p)
	return errors.Is(err, os.ErrNotExist) || err == nil && len(e) == 0
}

// zfsSpec builds the vdev part of zpool create / zpool add.
func zfsSpec(lv string, paths []string) []string {
	switch lv {
	case "stripe":
		return paths
	case "raid10":
		var out []string
		for i := 0; i+1 < len(paths); i += 2 {
			out = append(out, "mirror", paths[i], paths[i+1])
		}
		return out
	}
	return append([]string{lv}, paths...)
}

func createZFS(log func(string), v Volume, disks []Disk) error {
	var paths []string
	for _, d := range disks {
		paths = append(paths, byID(d))
	}
	return createPool(log, v, paths)
}

func createPool(log func(string), v Volume, paths []string) error {
	run("modprobe", "zfs")
	prepareMountpoint("/" + v.Name)
	a := []string{"zpool", "create", "-f", "-o", "ashift=12", "-O", "acltype=posixacl", "-O", "xattr=sa",
		"-O", "compression=lz4", "-O", "atime=off", "-m", "/" + v.Name, v.Name}
	return steps(log, append(a, zfsSpec(v.Level, paths)...))
}

// prepareMountpoint makes the empty directory immutable, so that nothing is
// written to the system disk when the volume is missing.
func prepareMountpoint(p string) {
	os.MkdirAll(p, 0o755)
	run("chattr", "+i", p)
}

func mdCreateArgs(name, level string, parts []string) []string {
	a := []string{"mdadm", "--create", "/dev/md/" + name, "--run", "--force", "--metadata=1.2", "--homehost=any", "--name=" + name,
		"--level=" + level, fmt.Sprintf("--raid-devices=%d", len(parts))}
	if level != "raid0" && level != "linear" {
		a = append(a, "--bitmap=internal")
	}
	return append(a, parts...)
}

func createMD(log func(string), v *Volume, disks []Disk) error {
	for _, m := range []string{"raid0", "raid1", "raid456", "raid10", "linear", "dm_mod"} {
		run("modprobe", m)
	}
	var sizes []int64
	for _, d := range disks {
		sizes = append(sizes, d.Size)
	}
	plan, err := planLayers(v.Level, sizes)
	if err != nil {
		return err
	}
	v.Tag = randHex(2)
	var pvs []string
	next := make([]int, len(disks))
	for i, l := range plan {
		var parts []string
		for _, k := range l.Disks {
			next[k]++
			if err := makePart(log, disks[k], next[k], l.Start, l.Size); err != nil {
				return err
			}
			parts = append(parts, partPath(disks[k].Path, next[k]))
		}
		md := fmt.Sprintf("%s%d", v.md(), i)
		if err := makeArray(log, md, l.Level, parts); err != nil {
			return err
		}
		pvs = append(pvs, "/dev/md/"+md)
	}
	return finishMD(log, v, pvs)
}

func makeArray(log func(string), md, level string, parts []string) error {
	return steps(log, mdCreateArgs(md, level, parts), []string{"udevadm", "settle"}, []string{"wipefs", "-a", "/dev/md/" + md}, []string{"pvcreate", "-ff", "-y", "/dev/md/" + md})
}

// finishMD puts the volume group, the file system and the mount on the arrays.
func finishMD(log func(string), v *Volume, pvs []string) error {
	vg := v.vg()
	dev := "/dev/" + vg + "/data"
	mkfs := map[string][]string{
		"btrfs": {"mkfs.btrfs", "-f", "-L", v.Name, dev},
		"ext4":  {"mkfs.ext4", "-F", "-q", "-m", "1", "-L", v.Name, dev},
		"xfs":   {"mkfs.xfs", "-f", "-q", "-L", v.Name, dev},
	}[v.FS]
	if err := steps(log, append([]string{"vgcreate", vg}, pvs...),
		[]string{"lvcreate", "-y", "-W", "y", "-l", "100%FREE", "-n", "data", vg}, mkfs, []string{"udevadm", "settle"}); err != nil {
		return err
	}
	out, err := run("blkid", "-p", "-s", "UUID", "-o", "value", dev)
	if err != nil {
		return err
	}
	v.UUID = strings.TrimSpace(out)
	prepareMountpoint("/" + v.Name)
	if err := editFstab(v.Name, fmt.Sprintf("UUID=%s /%s %s noatime,nofail,x-systemd.device-timeout=30s 0 0", v.UUID, v.Name, v.FS)); err != nil {
		return err
	}
	return steps(log, []string{"systemctl", "daemon-reload"}, []string{"mount", "/" + v.Name})
}

// editFstab replaces the line of one volume; an empty line removes it.
func editFstab(vol, line string) error {
	return changeFstab(func(tab string) string { return fstabEdit(tab, vol, line) })
}

var fstabMu sync.Mutex

// changeFstab is the only way to write it, so that no change gets lost.
func changeFstab(edit func(string) string) error {
	fstabMu.Lock()
	defer fstabMu.Unlock()
	b, err := os.ReadFile("/etc/fstab")
	if err != nil {
		return err
	}
	n := edit(string(b))
	if n == string(b) {
		return nil
	}
	return writeFile("/etc/fstab", n, 0o644)
}

func fstabEdit(cur, vol, line string) string {
	var keep []string
	for _, l := range strings.Split(strings.TrimRight(cur, "\n"), "\n") {
		if f := strings.Fields(l); len(f) > 1 && !strings.HasPrefix(l, "#") && f[1] == "/"+vol {
			continue
		}
		keep = append(keep, l)
	}
	if line != "" {
		keep = append(keep, line)
	}
	return strings.Join(keep, "\n") + "\n"
}

// ---- change ----

func deleteVolume(name string) (*Job, error) {
	s := view()
	v := s.volume(name)
	if v == nil {
		return nil, errors.New("找不到儲存空間")
	}
	for _, h := range s.Shares {
		if h.Volume == name {
			return nil, fmt.Errorf("請先刪除共享資料夾「%s」", h.Name)
		}
	}
	for _, l := range s.SAN.LUNs {
		if l.Volume == name {
			return nil, fmt.Errorf("請先刪除 LUN「%s」%s", l.Name, s.hint("san"))
		}
	}
	for _, a := range s.Apps {
		if a.Volume == name {
			return nil, fmt.Errorf("請先移除應用程式 %s", a.ID)
		}
	}
	for _, v := range s.VMs {
		if slices.Contains(v.vols(), name) {
			return nil, fmt.Errorf("請先刪除虛擬機「%s」%s", v.Name, s.hint("vms"))
		}
	}
	for _, h := range s.PCs {
		if h.Volume == name {
			return nil, fmt.Errorf("請先刪除電腦「%s」的備份", h.Name)
		}
	}
	if err := liveVolume(name); err != nil {
		return nil, err
	}
	return startJob("刪除儲存空間 "+name, func(log func(string)) error {
		if !claim(name) {
			return errBusy
		}
		defer release(name)
		opMu.Lock()
		defer opMu.Unlock()
		all, err := listDisks()
		if err != nil {
			return err
		}
		// On the disks of a system only one part belongs to the volume.
		parts := slices.DeleteFunc(volumeParts(*v), func(p string) bool { return partName(p) != dataName })
		if v.Kind == "zfs" {
			if err := steps(log, []string{"zpool", "destroy", name}); err != nil {
				return err
			}
		} else {
			if isMounted("/" + name) {
				if err := steps(log, []string{"umount", "/" + name}); err != nil {
					return err
				}
			}
			if err := editFstab(name, ""); err != nil {
				return err
			}
			arr := mdArrays(*v)
			if err := steps(log, []string{"vgremove", "-f", "-y", v.vg()}); err != nil {
				return err
			}
			for _, a := range arr {
				run("pvremove", "-ff", "-y", "/dev/"+a.Dev)
				if err := steps(log, []string{"mdadm", "--stop", "/dev/" + a.Dev}); err != nil {
					return err
				}
			}
			run("systemctl", "daemon-reload")
		}
		careForget(name) // the name can be used again
		run("chattr", "-i", "/"+name)
		os.Remove("/" + name)
		for _, p := range parts {
			if err := cleanPart(log, p); err != nil {
				return err
			}
		}
		for _, d := range all {
			if d.Volume == name && d.Use != "system" && !slices.ContainsFunc(parts, func(p string) bool { return baseDisk(p) == d.Name }) {
				if err := cleanDisk(log, d); err != nil {
					return err
				}
			}
		}
		return update(func(s *State) error {
			for i := range s.Volumes {
				if s.Volumes[i].Name == name {
					s.Volumes = append(s.Volumes[:i], s.Volumes[i+1:]...)
					break
				}
			}
			return nil
		})
	}), nil
}

type DiskOp struct {
	Action string   `json:"action"` // replace, spare, cache
	Disks  []string `json:"disks"`
	Old    string   `json:"old"` // kernel name of the disk to replace
	Wipe   bool     `json:"wipe"`
}

func volumeDiskOp(name string, r DiskOp) (*Job, error) {
	s := view()
	v := s.volume(name)
	if v == nil {
		return nil, errors.New("找不到儲存空間")
	}
	info := volumeInfo(*v)
	ok := false
	for _, a := range info.Actions {
		ok = ok || a == r.Action
	}
	if !ok {
		return nil, errors.New("這種儲存空間不支援此操作")
	}
	if len(r.Disks) != 1 {
		return nil, errors.New("請選擇一顆硬碟")
	}
	if ds, err := pickDisks(r.Disks, r.Wipe); err != nil {
		return nil, err
	} else if err := refuseWeak(ds); err != nil {
		return nil, err
	}
	title := map[string]string{"replace": "更換硬碟", "spare": "加入熱備援", "cache": "加入 SSD 快取"}[r.Action]
	return startJob(title+" "+name, func(log func(string)) error {
		if !claim(name) {
			return errBusy
		}
		defer release(name)
		opMu.Lock()
		defer opMu.Unlock()
		disks, err := pickDisks(r.Disks, r.Wipe)
		if err != nil {
			return err
		}
		if v.Kind == "md" && r.Action != "replace" {
			for _, a := range mdArrays(*v) {
				if a.Action == "reshape" {
					return errors.New("陣列正在重組，請等它完成")
				}
			}
		}
		for _, d := range disks {
			if err := cleanDisk(log, d); err != nil {
				return err
			}
		}
		if v.Kind == "zfs" {
			return zfsDiskOp(log, *v, r, disks)
		}
		return mdDiskOp(log, *v, r, disks)
	}), nil
}

func zfsDiskOp(log func(string), v Volume, r DiskOp, disks []Disk) error {
	var paths []string
	for _, d := range disks {
		paths = append(paths, byID(d))
	}
	switch r.Action {
	case "spare":
		return steps(log, append([]string{"zpool", "add", "-f", v.Name, "spare"}, paths...))
	case "cache":
		return steps(log, append([]string{"zpool", "add", "-f", v.Name, "cache"}, paths...))
	}
	// replace: ask zpool for its own name of the old device, which also works
	// when the disk is already gone.
	real, err := run("zpool", "status", "-PL", v.Name)
	if err != nil {
		return err
	}
	raw, err := run("zpool", "status", "-P", v.Name)
	if err != nil {
		return err
	}
	a, b := strings.Split(real, "\n"), strings.Split(raw, "\n")
	old := ""
	for i := range a {
		if f := strings.Fields(a[i]); i < len(b) && len(f) > 1 && baseDisk(filepath.Base(f[0])) == r.Old {
			old = strings.Fields(b[i])[0]
		}
	}
	if old == "" {
		return errors.New("找不到要更換的硬碟")
	}
	return steps(log, []string{"zpool", "replace", "-f", v.Name, old, paths[0]})
}

func partGeometry(part string) (start, size int64) {
	s, _ := strconv.ParseInt(sysStr("/sys/class/block/"+part+"/start"), 10, 64)
	n, _ := strconv.ParseInt(sysStr("/sys/class/block/"+part+"/size"), 10, 64)
	return s * 512 / mib, n * 512 / mib
}

func healthy(m mdMember) bool {
	return m.State != "" && !strings.Contains(m.State, "faulty")
}

func mdDiskOp(log func(string), v Volume, r DiskOp, disks []Disk) error {
	arr := mdArrays(v)
	if len(arr) == 0 {
		return errors.New("找不到磁碟陣列")
	}
	if r.Action == "replace" {
		if r.Old != "" && r.Old == disks[0].Name {
			return errors.New("新舊硬碟不能相同")
		}
		next := 0
		for _, a := range arr {
			// Copy the partition size from a member that still works.
			var ref string
			oldPart := ""
			for _, m := range a.Members {
				if m.Disk == r.Old && r.Old != "" {
					oldPart = m.Part
				}
				if healthy(m) && (ref == "" || m.Disk != r.Old) {
					ref = m.Part
				}
			}
			if oldPart == "" && a.Degraded == 0 {
				continue // this layer does not use the old disk
			}
			start, size := partGeometry(ref)
			if (start+size+1)*mib > disks[0].Size {
				return errors.New("新硬碟太小，容量至少要和原本的一樣")
			}
			next++
			if err := makePart(log, disks[0], next, start, size); err != nil {
				return err
			}
			md, np := "/dev/"+a.Dev, partPath(disks[0].Path, next)
			if err := steps(log, []string{"mdadm", md, "--add", np}); err != nil {
				return err
			}
			if oldPart == "" {
				// Forget members whose disk was pulled out.
				run("mdadm", md, "--remove", "failed")
				run("mdadm", md, "--remove", "detached")
				continue // already missing: the new part rebuilds at once
			}
			alive := false
			for _, m := range a.Members {
				alive = alive || m.Part == oldPart && strings.Contains(m.State, "in_sync")
			}
			if alive && a.Degraded == 0 {
				// The old disk still works: copy from it, so that redundancy
				// is never lost while the new disk is filled.
				if err := steps(log, []string{"mdadm", md, "--replace", "/dev/" + oldPart, "--with", np}); err != nil {
					return err
				}
				if err := waitMD(log, a.Dev); err != nil {
					return err
				}
			} else {
				run("mdadm", md, "--fail", "/dev/"+oldPart)
			}
			if err := steps(log, []string{"mdadm", md, "--remove", "/dev/" + oldPart}); err != nil {
				return err
			}
			run("mdadm", "--zero-superblock", "/dev/"+oldPart)
		}
		if next == 0 {
			return errors.New("這個儲存空間沒有用到所選的舊硬碟，也沒有缺少硬碟")
		}
		return nil
	}

	a := arr[0]
	ref := ""
	for _, m := range a.Members {
		if healthy(m) {
			ref = m.Part
		}
	}
	start, size := partGeometry(ref)
	md := "/dev/" + a.Dev
	for _, d := range disks {
		if (start+size+1)*mib > d.Size {
			return fmt.Errorf("%s 太小，容量至少要和原本的硬碟一樣", d.Name)
		}
		if err := makePart(log, d, 1, start, size); err != nil {
			return err
		}
		if err := steps(log, []string{"mdadm", md, "--add", partPath(d.Path, 1)}); err != nil {
			return err
		}
	}
	return nil
}

// growToFit gives the file system all the space its arrays have. It does
// nothing when there is none left, so it is also run at every start, in case
// the machine was restarted while an array was still reshaping.
func growToFit(log func(string), v Volume) error {
	for _, a := range mdArrays(v) {
		if _, err := run("pvresize", "/dev/"+a.Dev); err != nil {
			return err
		}
	}
	out, err := run("vgs", "--noheadings", "-o", "vg_free_count", v.vg())
	if err != nil || strings.TrimSpace(out) == "0" {
		return err
	}
	grow := map[string][]string{
		"btrfs": {"btrfs", "filesystem", "resize", "max", "/" + v.Name},
		"ext4":  {"resize2fs", "/dev/" + v.vg() + "/data"},
		"xfs":   {"xfs_growfs", "/" + v.Name},
	}[v.FS]
	return steps(log, []string{"lvextend", "-l", "+100%FREE", v.vg() + "/data"}, grow)
}

// Rebuilding takes hours or days, so opMu is released meanwhile. claim keeps
// a second disk operation away from the same volume.
var busy = struct {
	sync.Mutex
	m map[string]bool
}{m: map[string]bool{}}

func claim(vol string) bool {
	busy.Lock()
	defer busy.Unlock()
	if busy.m[vol] {
		return false
	}
	busy.m[vol] = true
	return true
}

func release(vol string) {
	busy.Lock()
	delete(busy.m, vol)
	busy.Unlock()
}

var errBusy = errors.New("這個儲存空間正在檢查資料或進行另一項硬碟操作，請先停止檢查或等它完成")

// waitMD waits until an array is idle. The caller holds opMu.
func waitMD(log func(string), dev string) error {
	opMu.Unlock()
	defer opMu.Lock()
	last := -10.0
	time.Sleep(2 * time.Second)
	for {
		d := "/sys/block/" + dev + "/md"
		act := sysStr(d + "/sync_action")
		if act == "" {
			if sysStr(d+"/level") != "" {
				return nil // RAID 0 has nothing to sync
			}
			return errors.New("陣列已停止")
		}
		if act == "idle" || act == "frozen" {
			return nil
		}
		if f := strings.Fields(sysStr(d + "/sync_completed")); len(f) == 3 {
			x, _ := strconv.ParseFloat(f[0], 64)
			y, _ := strconv.ParseFloat(f[2], 64)
			if p := x / y * 100; y > 0 && p-last >= 5 {
				log(fmt.Sprintf("%s %.0f%%\n", act, p))
				last = p
			}
		}
		time.Sleep(2 * time.Second)
	}
}
