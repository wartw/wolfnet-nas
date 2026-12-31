package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

/*
Changing a volume: more or fewer disks, another RAID level

  1. changeOptions lists what this kind of volume can become, and says why
     something is not possible.
  2. planChange runs every check and lists every risk. It changes nothing.
  3. startChange accepts only a plan that was just made, with each risk ticked
     and the name of the volume typed, and runs all checks once more.

The work itself is in change_md.go and change_zfs.go. A change of an md array
is written down as a Goal first, so it goes on after a power failure.
*/

type ChangeOpt struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Desc  string `json:"desc"`
	Level string `json:"level"`         // afterwards
	Add   int    `json:"add"`           // at least this many new disks
	Mult  int    `json:"mult"`          // new disks come in multiples of this
	Max   int    `json:"max"`           // at most this many; 0 = no limit
	Drop  int    `json:"drop"`          // exactly this many are taken out; -1 = the user decides
	Keep  int    `json:"keep"`          // at least this many stay
	Why   string `json:"why,omitempty"` // not possible, and the reason
}

const noDirect = "這種模式不能直接轉換。請用其他硬碟建立新的儲存空間，再把資料複製過去"

// changeOptions knows nothing about the state of the disks. n counts data disks.
func changeOptions(v Volume, n int) []ChangeOpt {
	shrink := func(o ChangeOpt) ChangeOpt {
		if v.FS != "btrfs" {
			o.Why = "容量會變小，只有 Btrfs 能在使用中縮小。" + map[string]string{"xfs": "XFS 完全不能縮小", "ext4": "ext4 要先卸載才能縮小，目前不支援"}[v.FS]
		} else if o.Keep > 0 && n <= o.Keep {
			o.Why = fmt.Sprintf("至少要保留 %d 顆硬碟", o.Keep)
		}
		return o
	}
	min := func(o ChangeOpt) ChangeOpt {
		if n <= o.Keep {
			o.Why = fmt.Sprintf("至少要保留 %d 顆硬碟", o.Keep)
		}
		return o
	}
	if v.Kind == "md" {
		switch v.Level {
		case "basic":
			return []ChangeOpt{{ID: "to:raid1", Title: "升級成 RAID 1", Desc: "加入硬碟當副本，壞一顆不會掉資料。容量不變", Level: "raid1", Add: 1}}
		case "raid1":
			r5 := ChangeOpt{ID: "to:raid5", Title: "升級成 RAID 5", Desc: "加入硬碟增加容量，仍可壞 1 顆", Level: "raid5", Add: 1}
			if n != 2 {
				r5.Why = "只有兩顆硬碟的 RAID 1 能直接升級，請先移除多的副本"
			}
			return []ChangeOpt{{ID: "add", Title: "新增副本", Desc: "每多一顆就能多壞一顆。容量不變", Level: "raid1", Add: 1}, r5,
				min(ChangeOpt{ID: "remove", Title: "移除副本", Desc: "容量不變，容錯變少", Level: "raid1", Drop: -1, Keep: 2}),
				{ID: "to:basic", Title: "降級成 Basic（單碟）", Desc: "只留一顆硬碟，沒有容錯", Level: "basic", Drop: n - 1}}
		case "raid5":
			r1 := shrink(ChangeOpt{ID: "to:raid1", Title: "降級成 RAID 1", Desc: "拿掉一顆硬碟，容量減半，仍可壞 1 顆", Level: "raid1", Drop: 1})
			if n != 3 {
				r1.Why = "只有三顆硬碟的 RAID 5 能直接降級，請先移除硬碟"
			}
			return []ChangeOpt{{ID: "add", Title: "新增硬碟", Desc: "容量變大，仍可壞 1 顆", Level: "raid5", Add: 1},
				{ID: "to:raid6", Title: "升級成 RAID 6", Desc: "加入硬碟，改成可壞 2 顆", Level: "raid6", Add: 1},
				shrink(ChangeOpt{ID: "remove", Title: "移除硬碟", Desc: "容量變小，仍可壞 1 顆", Level: "raid5", Drop: -1, Keep: 3}), r1}
		case "raid6":
			return []ChangeOpt{{ID: "add", Title: "新增硬碟", Desc: "容量變大，仍可壞 2 顆", Level: "raid6", Add: 1},
				{ID: "to:raid5", Title: "降級成 RAID 5", Desc: "拿掉一顆硬碟，容量不變，只剩可壞 1 顆", Level: "raid5", Drop: 1},
				shrink(ChangeOpt{ID: "remove", Title: "移除硬碟", Desc: "容量變小，仍可壞 2 顆", Level: "raid6", Drop: -1, Keep: 4})}
		case "raid0":
			return []ChangeOpt{{ID: "to:raid5", Title: "升級成 RAID 5", Desc: "加入硬碟，改成可壞 1 顆", Level: "raid5", Add: 1}}
		case "hybrid1", "hybrid2":
			return []ChangeOpt{{ID: "add", Title: "新增硬碟或用上多出的空間", Desc: "可加入任何容量的硬碟。換成較大的硬碟後，不選硬碟也能執行，把多出的空間用上", Level: v.Level},
				{ID: "remove", Title: "移除硬碟", Level: v.Level, Why: "混合 RAID 不能移除硬碟"}}
		}
		return []ChangeOpt{{ID: "to", Title: "變更模式", Level: v.Level, Why: noDirect}}
	}
	move := ChangeOpt{ID: "move", Title: "搬到新硬碟並改成其他模式", Desc: "把全部資料複製到新硬碟，核對後才切換。舊硬碟的資料會留著，由你決定何時清除"}
	switch v.Level {
	case "stripe":
		mir := ChangeOpt{ID: "to:mirror", Title: "升級成鏡像", Desc: "加入硬碟當副本，壞一顆不會掉資料。容量不變", Level: "mirror", Add: 1}
		r10 := ChangeOpt{ID: "to:raid10", Title: "升級成鏡像條帶", Desc: "每顆硬碟各配一顆副本。容量不變", Level: "raid10", Add: n, Max: n}
		o := []ChangeOpt{{ID: "add", Title: "新增硬碟", Desc: "容量變大，但沒有容錯，任何一顆壞掉就全毀", Level: "stripe", Add: 1}}
		if n == 1 {
			o = append(o, mir)
		} else {
			o = append(o, r10)
		}
		return append(o, min(ChangeOpt{ID: "remove", Title: "移除硬碟", Desc: "先把資料搬到其他硬碟，容量變小", Level: "stripe", Drop: -1, Keep: 1}), move)
	case "mirror":
		r10 := ChangeOpt{ID: "to:raid10", Title: "擴充成鏡像條帶", Desc: "一次加兩顆，容量變大，每組可壞 1 顆", Level: "raid10", Add: 2, Mult: 2}
		if n != 2 {
			r10.Why = "只有兩顆硬碟的鏡像能直接擴充，請先移除多的副本"
		}
		return []ChangeOpt{{ID: "add", Title: "新增副本", Desc: "每多一顆就能多壞一顆。容量不變", Level: "mirror", Add: 1}, r10,
			min(ChangeOpt{ID: "remove", Title: "移除副本", Desc: "容量不變，容錯變少", Level: "mirror", Drop: -1, Keep: 2}),
			{ID: "to:stripe", Title: "降級成單碟", Desc: "只留一顆硬碟，沒有容錯", Level: "stripe", Drop: n - 1}, move}
	case "raid10":
		return []ChangeOpt{{ID: "add", Title: "新增一組鏡像", Desc: "一次加兩顆，容量變大", Level: "raid10", Add: 2, Mult: 2},
			min(ChangeOpt{ID: "remove", Title: "移除一組鏡像", Desc: "要選同一組的兩顆。先把資料搬到其他硬碟，容量變小", Level: "raid10", Drop: -1, Keep: 2}),
			{ID: "to:stripe", Title: "降級成條帶", Desc: "每組拿掉一顆，容量不變，沒有容錯", Level: "stripe", Drop: n / 2}, move}
	}
	min3 := findLevel("zfs", v.Level).Min
	return []ChangeOpt{{ID: "add", Title: "新增一組硬碟", Desc: fmt.Sprintf("RAID-Z 要整組加入，至少 %d 顆。加入後不能再移除", min3), Level: v.Level, Add: min3},
		{ID: "remove", Title: "移除硬碟", Level: v.Level, Why: "ZFS 的 RAID-Z 不能移除硬碟。要減少硬碟請用「搬到新硬碟」"},
		{ID: "to", Title: "直接升級或降級", Level: v.Level, Why: "ZFS 的 RAID-Z 不能原地改變等級。請用「搬到新硬碟」"}, move}
}

// failures tells how many disks may fail without losing data.
func failures(level string, n int) int {
	switch level {
	case "raid1", "mirror":
		return n - 1
	case "raid5", "raidz1", "raid10", "hybrid1":
		return 1
	case "raid6", "raidz2", "hybrid2":
		return 2
	case "raidz3":
		return 3
	}
	return 0
}

// dataDisks tells how many disks' worth of space a level gives.
func dataDisks(level string, n int) int {
	switch level {
	case "raid1", "mirror", "basic":
		return 1
	case "raid5", "raidz1":
		return n - 1
	case "raid6", "raidz2":
		return n - 2
	case "raidz3":
		return n - 3
	case "raid10":
		return n / 2
	}
	return n
}

type ChangeReq struct {
	ID    string   `json:"id"`
	Level string   `json:"level"` // only for "move"
	Disks []string `json:"disks"` // new ones, by id
	Drop  []string `json:"drop"`  // kernel names

	Token   string   `json:"token"`
	Accept  []string `json:"accept"`
	Confirm string   `json:"confirm"`
}

type Check struct {
	State string `json:"state"` // ok, warn, block
	Text  string `json:"text"`
}

type Risk struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type Side struct {
	Level    string `json:"level"`
	Disks    int    `json:"disks"`
	Size     int64  `json:"size"`
	Failures int    `json:"failures"`
}

type ChangePlan struct {
	Token   string  `json:"token,omitempty"`
	Title   string  `json:"title"`
	Before  Side    `json:"before"`
	After   Side    `json:"after"`
	Hours   float64 `json:"hours"`
	Checks  []Check `json:"checks"`
	Risks   []Risk  `json:"risks"`
	Blocked bool    `json:"blocked"`

	opt      ChangeOpt
	new, old []Disk // disks to add and to take out
	part     []Disk // disks that have to live through it
	weakPart bool   // one of them is failing, and this gets the data off it
	n        int    // data disks afterwards
}

func (p *ChangePlan) check(ok bool, state, good, bad string) {
	if ok {
		if good != "" {
			p.Checks = append(p.Checks, Check{"ok", good})
		}
		return
	}
	p.Checks = append(p.Checks, Check{state, bad})
	p.Blocked = p.Blocked || state == "block"
}

func (p *ChangePlan) risk(id, text string) { p.Risks = append(p.Risks, Risk{id, text}) }

// dataMembers lists the disks that hold data, without spares and cache.
func dataMembers(v Volume) []string {
	var l []string
	if v.Kind == "zfs" {
		for _, d := range zpoolStatus(v.Name).Devs {
			if d.Role == "資料" {
				l = append(l, d.Disk)
			}
		}
	} else {
		for _, a := range mdArrays(v) {
			for _, m := range a.Members {
				if !strings.Contains(m.State, "spare") && !slices.Contains(l, m.Disk) {
					l = append(l, m.Disk)
				}
			}
		}
	}
	slices.Sort(l)
	return l
}

func gb(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/1e9) }

func planChange(name string, r ChangeReq) (*ChangePlan, error) {
	s := view()
	v := s.volume(name)
	if v == nil {
		return nil, errors.New("找不到儲存空間")
	}
	members := dataMembers(*v)
	n := len(members)
	var opt *ChangeOpt
	for _, o := range changeOptions(*v, n) {
		if o.ID == r.ID {
			opt = &o
		}
	}
	if opt == nil {
		return nil, errors.New("這種儲存空間不支援此操作")
	}
	if opt.Why != "" {
		return nil, errors.New(opt.Why)
	}
	if r.ID == "move" {
		l := findLevel("zfs", r.Level)
		if l == nil {
			return nil, errors.New("請選擇新的模式")
		}
		opt.Level, opt.Add = l.ID, l.Min
		if l.ID == "raid10" {
			opt.Mult = 2
		}
	}
	add, drop := len(r.Disks), len(r.Drop)
	switch {
	case add < opt.Add:
		return nil, fmt.Errorf("至少要選 %d 顆新硬碟", opt.Add)
	case opt.Max > 0 && add > opt.Max:
		return nil, fmt.Errorf("最多選 %d 顆新硬碟", opt.Max)
	case opt.Mult > 0 && add%opt.Mult != 0:
		return nil, fmt.Errorf("新硬碟的數量要是 %d 的倍數", opt.Mult)
	case opt.Add == 0 && add > 0 && opt.Drop != 0:
		return nil, errors.New("這個操作不需要新硬碟")
	case opt.Drop >= 0 && drop != opt.Drop:
		return nil, fmt.Errorf("要選 %d 顆移除的硬碟", opt.Drop)
	case opt.Drop < 0 && drop < 1:
		return nil, errors.New("請選擇要移除的硬碟")
	case opt.Drop < 0 && n-drop < opt.Keep:
		return nil, fmt.Errorf("至少要保留 %d 顆硬碟", opt.Keep)
	}
	info := volumeInfo(*v)
	if info.OnSystem != "" {
		return nil, errOnSystem
	}
	p := &ChangePlan{Title: opt.Title, opt: *opt, Checks: []Check{}, Risks: []Risk{}}
	all, err := listDisks()
	if err != nil {
		return nil, err
	}
	for i, d := range r.Drop {
		k := slices.IndexFunc(all, func(x Disk) bool { return x.Name == d })
		if k < 0 || !slices.Contains(members, d) || slices.Contains(r.Drop[:i], d) {
			return nil, fmt.Errorf("%s 不是這個儲存空間的硬碟", d)
		}
		p.old = append(p.old, all[k])
	}
	if p.new, err = pickDisks(r.Disks, true); err != nil {
		return nil, err
	}
	p.n = n + add - drop
	if r.ID == "move" {
		p.n = add
	}
	p.Before = Side{info.LevelName, n, info.Size, failures(v.Level, n)}
	p.After = Side{findLevel(v.Kind, opt.Level).Name, p.n, info.Size, failures(opt.Level, p.n)}

	// ---- checks ----
	p.check(info.Health == "healthy", "block", "儲存空間健康，沒有缺少硬碟", "儲存空間目前不健康或正在重建，請先修復")
	p.check(info.Progress < 0, "block", "沒有進行中的重建或檢查", "正在"+strings.TrimSuffix(info.Detail, "中")+"，請等它完成")
	p.check(v.Goal == nil, "block", "", "上一次變更還沒完成")
	bad, weak := []string{}, []string{}
	// Copying away from a failing disk is what one should do with it.
	rescue := r.ID == "move" || add > 0 && (opt.Level == "raid1" || opt.Level == "mirror")
	for _, d := range all {
		mine := slices.Contains(members, d.Name) && !slices.Contains(r.Drop, d.Name)
		fresh := slices.ContainsFunc(p.new, func(x Disk) bool { return x.Name == d.Name })
		if !mine && !fresh {
			continue
		}
		p.part = append(p.part, d)
		h := careful(d)
		text := d.Name + "（" + strings.Join(h.Why, "，") + "）"
		switch {
		case h.Level == "ok":
		case h.Level == "bad" && !(mine && rescue), fresh && readSmart(d, true).Reallocated > 0:
			bad = append(bad, text)
		case h.Level == "bad":
			weak = append(weak, text)
			p.weakPart = true
		default:
			weak = append(weak, text)
		}
	}
	p.check(len(bad) == 0, "block", "硬碟的 SMART 數值都在門檻內", "這些硬碟有故障風險，變更時的大量讀寫可能讓它們故障。請先用「更換硬碟」換掉："+strings.Join(bad, "、"))
	p.check(len(weak) == 0, "warn", "", "這些硬碟需要留意，過程中可能故障："+strings.Join(weak, "、"))
	if v.Kind == "md" {
		planMD(p, *v, info)
	} else {
		planZFS(p, *v, info, r)
	}
	upsNow.Lock()
	ups := upsNow.s.Status
	upsNow.Unlock()
	p.check(ups == "online", "warn", "UPS 正常供電", "沒有運作中的 UPS。過程中停電，資料有風險")
	backed, live := map[string]bool{}, 0
	for _, t := range s.Tasks {
		if t.Type == "backup" && t.LastOK && time.Since(t.LastRun) < 8*24*time.Hour {
			for _, h := range t.Shares {
				backed[h] = true
			}
		}
	}
	missing := []string{}
	for _, h := range s.Shares {
		if h.Volume == name {
			live++
			if !backed[h.Name] {
				missing = append(missing, h.Name)
			}
		}
	}
	if live > 0 {
		p.check(len(missing) == 0, "warn", "所有共享資料夾在 8 天內都有成功的版本備份", "這些資料夾在 8 天內沒有成功的版本備份："+strings.Join(missing, "、"))
	}
	for _, l := range s.SAN.LUNs {
		if l.Volume == name {
			p.check(false, "warn", "", "這裡有 LUN「"+l.Name+"」。過程中會變慢，請先在使用它的主機上做好備份")
		}
	}

	// ---- risks, each has to be ticked ----
	p.risk("backup", "我已經有另一份備份。這個操作若遇到停電或硬碟故障，可能失去 "+name+" 的全部資料。")
	if len(p.new) > 0 {
		var l []string
		for _, d := range p.new {
			t := d.Name + "（" + d.Model + " " + d.Serial + "）"
			if d.Use == "foreign" {
				t += "，上面有舊資料"
			}
			l = append(l, t)
		}
		p.risk("wipe", "這些新硬碟會被清空："+strings.Join(l, "；")+"。")
	}
	if len(p.old) > 0 {
		var l []string
		for _, d := range p.old {
			l = append(l, d.Name+"（"+d.Model+" "+d.Serial+"）")
		}
		p.risk("drop", "這些硬碟會退出 "+name+" 並清空："+strings.Join(l, "；")+"。完成前不要拔。")
	}
	if p.After.Failures < p.Before.Failures {
		t := fmt.Sprintf("容錯會變少：原本可壞 %d 顆，之後只能壞 %d 顆。", p.Before.Failures, p.After.Failures)
		if p.After.Failures == 0 {
			t = fmt.Sprintf("容錯會消失：原本可壞 %d 顆，之後任何一顆壞掉就會失去全部資料。", p.Before.Failures)
		}
		p.risk("weaker", t)
	}
	if p.After.Size < p.Before.Size*98/100 {
		p.risk("smaller", "容量會從 "+gb(p.Before.Size)+" 變成約 "+gb(p.After.Size)+"。")
	}
	if r.ID != "move" {
		p.risk("nostop", "開始後不能取消，也不能還原。期間可以使用，但會變慢，請不要拔硬碟或強制關機。")
	}
	return p, nil
}

// Plans that were shown to someone and may be started.
var plans = struct {
	sync.Mutex
	m map[string]savedPlan
}{m: map[string]savedPlan{}}

type savedPlan struct {
	vol  string
	req  ChangeReq
	plan *ChangePlan
	at   time.Time
}

func offerPlan(vol string, r ChangeReq) (*ChangePlan, error) {
	p, err := planChange(vol, r)
	if err != nil || p.Blocked {
		return p, err
	}
	p.Token = randID(16)
	plans.Lock()
	defer plans.Unlock()
	for k, o := range plans.m {
		if time.Since(o.at) > 15*time.Minute {
			delete(plans.m, k)
		}
	}
	plans.m[p.Token] = savedPlan{vol, r, p, time.Now()}
	return p, nil
}

// takePlan checks the confirmations. A plan can be used only once.
func takePlan(vol string, r ChangeReq) (savedPlan, error) {
	plans.Lock()
	defer plans.Unlock()
	o, ok := plans.m[r.Token]
	if !ok || o.vol != vol || time.Since(o.at) > 15*time.Minute {
		return o, errors.New("檢查結果已過期，請重新檢查")
	}
	for _, k := range o.plan.Risks {
		if !slices.Contains(r.Accept, k.ID) {
			return o, errors.New("還有風險沒有勾選確認：" + k.Text)
		}
	}
	if r.Confirm != vol {
		return o, errors.New("請輸入儲存空間的名稱來確認")
	}
	delete(plans.m, r.Token)
	return o, nil
}

func startChange(vol string, r ChangeReq) (*Job, error) {
	o, err := takePlan(vol, r)
	if err != nil {
		return nil, err
	}
	return startJob(o.plan.Title+" "+vol, func(log func(string)) error {
		if !claim(vol) {
			return errBusy
		}
		defer release(vol)
		opMu.Lock()
		defer opMu.Unlock()
		p, err := planChange(vol, o.req)
		if err != nil {
			return err
		}
		if p.Blocked {
			for _, c := range p.Checks {
				if c.State == "block" {
					return errors.New(c.Text)
				}
			}
		}
		if len(p.Risks) != len(o.plan.Risks) {
			return errors.New("情況和檢查時不同，請重新檢查")
		}
		if p.weakPart {
			log("有硬碟即將故障，略過檢測，直接開始複製\n")
		} else if err := selfTest(p.part, log); err != nil {
			return err
		}
		s := view()
		v := *s.volume(vol)
		if v.Kind == "zfs" {
			return changeZFS(log, v, p, o.req)
		}
		return changeMD(log, v, p)
	}), nil
}
