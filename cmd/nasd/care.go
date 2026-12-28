package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

/*
Care of the disks

A check reads everything on a volume, compares it with checksums and parity and
repairs what it can. By default it runs on the first Sunday of each month. Once
a week the NAS tidies up: it tells SSDs which blocks are free, gives nearly
empty Btrfs blocks back, sets the caches and starts a short self-test of every
disk. nasd does this itself, so the timers of mdadm and ZFS are turned off.
*/

type CareConf struct {
	Set       bool `json:"set"` // false: the times below are not chosen yet
	NoCheck   bool `json:"noCheck"`
	CheckDow  int  `json:"checkDow"` // the first such day of a month
	CheckHour int  `json:"checkHour"`
	Every     int  `json:"every"` // months: 1, 2, 3, 6
	NoTidy    bool `json:"noTidy"`
	TidyDow   int  `json:"tidyDow"`
	TidyHour  int  `json:"tidyHour"`
}

func (c CareConf) orDefault() CareConf {
	if !c.Set {
		c.CheckDow, c.CheckHour, c.Every, c.TidyDow, c.TidyHour = 0, 1, 1, 3, 3
	}
	return c
}

func (c CareConf) check() error {
	if c.CheckDow < 0 || c.CheckDow > 6 || c.TidyDow < 0 || c.TidyDow > 6 || c.CheckHour < 0 || c.CheckHour > 23 || c.TidyHour < 0 || c.TidyHour > 23 || !slices.Contains([]int{1, 2, 3, 6}, c.Every) {
		return errors.New("時間不正確")
	}
	return nil
}

// checkDue also catches up when the NAS was off on the day. last is the start
// of the newest check, zero when there was none yet.
func (c CareConf) checkDue(now, last time.Time) bool {
	if c.NoCheck || int(now.Weekday()) != c.CheckDow || now.Hour() != c.CheckHour || now.Sub(last) < 20*time.Hour {
		return false
	}
	return now.Day() <= 7 && (int(now.Month())-1)%c.Every == 0 || !last.IsZero() && now.Sub(last) > time.Duration(c.Every*31+7)*24*time.Hour
}

func (c CareConf) tidyDue(now, last time.Time) bool {
	return !c.NoTidy && int(now.Weekday()) == c.TidyDow && now.Hour() == c.TidyHour && now.Sub(last) > 20*time.Hour
}

// Care is what the page shows about one volume.
type Care struct {
	Running bool      `json:"running"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	State   string    `json:"state"` // ok, fixed, bad, skipped
	Msg     string    `json:"msg"`
	Files   []string  `json:"files"` // damaged beyond repair
	Tidied  time.Time `json:"tidied"`
	TidyMsg string    `json:"tidyMsg"`
}

var (
	careMu   sync.Mutex
	careStop = map[string]bool{}
)

func careFile() string { return filepath.Join(stateDir, "care.json") }

func careAll() map[string]Care {
	careMu.Lock()
	defer careMu.Unlock()
	return careRead()
}

func careRead() map[string]Care {
	m := map[string]Care{}
	b, _ := os.ReadFile(careFile())
	json.Unmarshal(b, &m)
	return m
}

func careSet(name string, f func(*Care)) {
	careMu.Lock()
	defer careMu.Unlock()
	m := careRead()
	c := m[name]
	f(&c)
	m[name] = c
	b, _ := json.Marshal(m)
	writeFile(careFile(), string(b), 0o600)
}

func careForget(name string) {
	careMu.Lock()
	defer careMu.Unlock()
	m := careRead()
	delete(m, name)
	b, _ := json.Marshal(m)
	writeFile(careFile(), string(b), 0o600)
}

func stopWanted(name string) bool {
	careMu.Lock()
	defer careMu.Unlock()
	return careStop[name]
}

// careTarget is a volume, or the disks that the NAS itself starts from.
type careTarget struct {
	Name, Kind, FS, Path string
	arrays               func() []mdArray
}

const systemCare = "系統硬碟"

func careTargets() []careTarget {
	l := []careTarget{}
	for _, v := range view().Volumes {
		l = append(l, careTarget{v.Name, v.Kind, v.FS, "/" + v.Name, func() []mdArray { return mdArrays(v) }})
	}
	if _, err := run("zpool", "list", "-H", sysPool); err == nil {
		l = append(l, careTarget{Name: systemCare, Kind: "zfs", FS: "zfs", Path: "/"})
	} else if len(sysArrays()) > 0 {
		l = append(l, careTarget{systemCare, "md", "ext4", "/", sysArrays})
	}
	return l
}

func (t careTarget) pool() string {
	if t.Name == systemCare {
		return sysPool
	}
	return t.Name
}

// sysArrays are the mirrors made by the installer.
func sysArrays() []mdArray {
	return arraysNamed(func(n string) bool { return n == "nas-boot" || n == "nas-root" })
}

var errStopped = errors.New("檢查已停止")

// checkVolume checks and repairs one volume and waits for the end.
func checkVolume(name string, log func(string)) error {
	var t *careTarget
	for _, x := range careTargets() {
		if x.Name == name {
			t = &x
		}
	}
	if t == nil {
		return errors.New("找不到儲存空間")
	}
	if !claim(name) {
		return errBusy
	}
	defer release(name)
	careMu.Lock()
	delete(careStop, name)
	careMu.Unlock()
	begin := time.Now()
	careSet(name, func(c *Care) { c.Running, c.Start = true, begin })
	r, err := t.check(log)
	careSet(name, func(c *Care) {
		c.Running, c.End, c.State, c.Msg, c.Files = false, time.Now(), r.State, r.Msg, r.Files
		if err != nil {
			c.State, c.Msg = "skipped", err.Error()
		}
	})
	if err != nil {
		if err != errStopped {
			event("warn", name+" 沒有完成檢查："+err.Error())
		}
		return err
	}
	log(r.Msg + "\n")
	event(map[string]string{"ok": "info", "fixed": "warn", "bad": "error"}[r.State], name+" 檢查完成："+r.Msg)
	return nil
}

func (t careTarget) check(log func(string)) (Care, error) {
	if t.Kind == "zfs" {
		return t.checkZFS(log)
	}
	return t.checkMD(log)
}

var reScrub = regexp.MustCompile(`scan: scrub repaired (\S+) in .* with (\d+) errors on`)

// zfsResult reads the end of a scrub from zpool status -v.
func zfsResult(out string) (Care, bool) {
	m := reScrub.FindStringSubmatch(out)
	if m == nil {
		return Care{}, false
	}
	c := Care{State: "ok", Msg: "資料完整"}
	if m[1] != "0B" && m[1] != "0" {
		c.State, c.Msg = "fixed", "發現損壞的資料並已修復（"+m[1]+"）。請留意硬碟狀況"
	}
	if _, l, ok := strings.Cut(out, "Permanent errors have been detected"); ok {
		for _, f := range strings.Split(l, "\n")[1:] {
			if f = strings.TrimSpace(f); f != "" && len(c.Files) < 200 {
				c.Files = append(c.Files, f)
			}
		}
	}
	if m[2] != "0" || len(c.Files) > 0 {
		c.State, c.Msg = "bad", fmt.Sprintf("有資料損壞而且無法修復（%s 處）。請從備份或快照還原下列檔案，並檢查硬碟", m[2])
	}
	return c, true
}

func (t careTarget) checkZFS(log func(string)) (Care, error) {
	p := t.pool()
	out, err := run("zpool", "status", p)
	if err != nil {
		return Care{}, err
	}
	if strings.Contains(out, "resilver in progress") {
		return Care{}, errors.New("硬碟正在重建，完成時已經檢查過資料")
	}
	if !strings.Contains(out, "scrub in progress") { // it goes on by itself after a restart
		if _, err := run("zpool", "scrub", p); err != nil {
			return Care{}, err
		}
	}
	for last := -10.0; ; time.Sleep(5 * time.Second) {
		z := zpoolStatus(p)
		if z.Scan != "檢查中" {
			break
		}
		if stopWanted(t.Name) {
			run("zpool", "scrub", "-s", p)
			return Care{}, errStopped
		}
		if z.Progress >= last+5 {
			last = z.Progress
			log(fmt.Sprintf("檢查中 %.0f%%\n", z.Progress))
		}
	}
	out, err = run("zpool", "status", "-v", p)
	if err != nil {
		return Care{}, err
	}
	r, ok := zfsResult(out)
	if !ok {
		return r, errors.New("檢查被中斷")
	}
	return r, nil
}

var (
	reRaw  = regexp.MustCompile(`(?m)^\s*(\w+_errors|corrected_errors|uncorrectable_errors):\s*(\d+)`)
	rePath = regexp.MustCompile(`\(path: (.+)\)`)
)

// btrfsResult counts what a scrub found, from btrfs scrub status -R.
func btrfsResult(out string) (fixed, bad int) {
	for _, m := range reRaw.FindAllStringSubmatch(out, -1) {
		n, _ := strconv.Atoi(m[2])
		switch m[1] {
		case "corrected_errors":
			fixed = n
		case "uncorrectable_errors":
			bad = n
		}
	}
	return
}

func (t careTarget) checkMD(log func(string)) (Care, error) {
	as := t.arrays()
	if len(as) == 0 && t.Name != systemCare {
		return Care{}, errors.New("找不到磁碟陣列")
	}
	for _, a := range as {
		if a.Failed || a.Degraded > 0 {
			return Care{}, errors.New("有硬碟故障或遺失，請先更換硬碟再檢查")
		}
		if a.Action != "" && a.Action != "idle" && a.Action != "check" {
			return Care{}, errors.New("硬碟正在同步，完成後再檢查")
		}
	}
	r := Care{State: "ok", Msg: "資料完整"}
	fixed, bad := 0, 0
	// The file system goes first. Only Btrfs knows which data is right, and
	// parity must not be rewritten while data is known to be wrong.
	if t.FS == "btrfs" {
		log("用校驗碼檢查所有檔案\n")
		since := time.Now()
		done := make(chan error, 1)
		go func() {
			_, err := runOpt(cmdOpt{Timeout: 60 * 24 * time.Hour}, "btrfs", "scrub", "start", "-B", t.Path)
			done <- err
		}()
		var err error
	wait:
		for {
			select {
			case err = <-done:
				break wait
			case <-time.After(2 * time.Second):
				if stopWanted(t.Name) {
					run("btrfs", "scrub", "cancel", t.Path)
					<-done
					return Care{}, errStopped
				}
			}
		}
		out, e := run("btrfs", "scrub", "status", "-R", t.Path)
		if e != nil {
			return Care{}, errors.Join(err, e)
		}
		if !strings.Contains(out, "finished") {
			return Care{}, errors.New("檢查被中斷")
		}
		fixed, bad = btrfsResult(out)
		if bad > 0 {
			k, _ := run("journalctl", "-k", "-o", "cat", "--no-pager", "--since", "@"+strconv.FormatInt(since.Unix(), 10))
			for _, m := range rePath.FindAllStringSubmatch(k, -1) {
				if f := t.Path + "/" + m[1]; !slices.Contains(r.Files, f) && len(r.Files) < 200 {
					r.Files = append(r.Files, f)
				}
			}
		}
	}
	odd, unsure := 0, false
	for _, a := range as {
		if !redundant(a.Level) {
			continue
		}
		n, err := t.sync(a, "check", log)
		if err != nil {
			return Care{}, err
		}
		if n == 0 {
			continue
		}
		odd += n
		// With parity the data disks count and the parity is written again.
		// For mirrors nothing tells which copy is right.
		if bad > 0 || a.Level == "raid1" || a.Level == "raid10" {
			unsure = true
			continue
		}
		if _, err := t.sync(a, "repair", log); err != nil {
			return Care{}, err
		}
	}
	switch {
	case bad > 0:
		r.State, r.Msg = "bad", fmt.Sprintf("有資料損壞而且無法修復（%d 處）。請從備份或快照還原下列檔案，並檢查硬碟", bad)
	case unsure:
		r.State, r.Msg = "fixed", fmt.Sprintf("兩份資料有 %d 個磁區不一致。鏡像無法判斷哪一份正確，所以沒有更動。請檢查硬碟的 SMART 狀態", odd)
		if t.FS == "btrfs" {
			r.Msg = fmt.Sprintf("兩份資料有 %d 個磁區不一致，但讀到的檔案校驗都正確。請檢查硬碟的 SMART 狀態", odd)
		}
	case odd > 0 || fixed > 0:
		r.State, r.Msg = "fixed", fmt.Sprintf("發現不一致並已修復（檔案系統 %d 處、同位元 %d 個磁區）。請留意硬碟狀況", fixed, odd)
	case len(as) == 0 || !slices.ContainsFunc(as, func(a mdArray) bool { return redundant(a.Level) }):
		if t.FS != "btrfs" {
			return Care{}, errors.New("這個模式沒有備援，檔案系統也沒有校驗碼，無法檢查")
		}
	}
	return r, nil
}

func redundant(level string) bool {
	return slices.Contains([]string{"raid1", "raid4", "raid5", "raid6", "raid10"}, level)
}

// sync runs a check or repair of one array and tells how many sectors differed.
func (t careTarget) sync(a mdArray, action string, log func(string)) (int, error) {
	d := "/sys/block/" + a.Dev + "/md/"
	if err := os.WriteFile(d+"sync_action", []byte(action), 0); err != nil {
		return 0, err
	}
	what := map[string]string{"check": "比對磁碟陣列 ", "repair": "修正磁碟陣列 "}[action] + a.Dev
	log(what + "\n")
	time.Sleep(time.Second)
	for last := time.Now(); ; time.Sleep(2 * time.Second) {
		now := sysStr(d + "sync_action")
		if now != action {
			if now == "recover" || now == "resync" {
				return 0, errors.New("檢查途中有硬碟需要重建")
			}
			break
		}
		if stopWanted(t.Name) {
			os.WriteFile(d+"sync_action", []byte("idle"), 0)
			return 0, errStopped
		}
		if time.Since(last) > time.Minute {
			last = time.Now()
			if f := strings.Fields(sysStr(d + "sync_completed")); len(f) == 3 {
				x, _ := strconv.ParseFloat(f[0], 64)
				y, _ := strconv.ParseFloat(f[2], 64)
				log(fmt.Sprintf("%s %.0f%%\n", what, x/max(y, 1)*100))
			}
		}
	}
	if sysStr(d+"degraded") != "0" {
		return 0, errors.New("檢查途中有硬碟故障")
	}
	n, _ := strconv.Atoi(sysStr(d + "mismatch_cnt"))
	return n, nil
}

func stopCheck(name string) error {
	if !careAll()[name].Running {
		return errors.New("沒有正在進行的檢查")
	}
	careMu.Lock()
	careStop[name] = true
	careMu.Unlock()
	return nil
}

// tidyVolume keeps a volume fast. It never moves or rewrites files.
func tidyVolume(t careTarget, log func(string)) error {
	if !claim(t.Name) {
		return errBusy
	}
	defer release(t.Name)
	did := []string{}
	tuneMD(t)
	if t.Kind == "zfs" {
		if t.Name != systemCare {
			run("zfs", "set", "atime=off", t.pool())
		}
		run("zpool", "set", "autotrim=on", t.pool())
		if _, err := runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "zpool", "trim", "-w", t.pool()); err == nil {
			did = append(did, "已回收 SSD 的空閒區塊")
		} else {
			did = append(did, "硬碟不支援 TRIM，不需要回收")
		}
	} else {
		if t.FS == "btrfs" {
			before := btrfsSlack(t.Path)
			if before.need() {
				if _, err := runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "btrfs", "balance", "start", "-dusage=50,limit=50", t.Path); err != nil {
					return err
				}
				did = append(did, fmt.Sprintf("整理空間，收回 %.1f GB", float64(max(0, before.slack-btrfsSlack(t.Path).slack))/1e9))
			} else {
				did = append(did, "空間配置良好，不需要整理")
			}
		}
		if out, err := runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "fstrim", "-v", t.Path); err == nil {
			if _, n, ok := strings.Cut(out, ": "); ok {
				n, _, _ = strings.Cut(n, " (")
				did = append(did, "已回收 SSD 的空閒區塊 "+n)
			}
		} else {
			did = append(did, "硬碟或模式不支援 TRIM，不需要回收")
		}
	}
	msg := strings.Join(did, "；")
	careSet(t.Name, func(c *Care) { c.Tidied, c.TidyMsg = time.Now(), msg })
	log(msg + "\n")
	return nil
}

type slack struct{ size, free, slack int64 }

// need: a tenth of the volume is held by half empty blocks, or no block is left.
func (s slack) need() bool {
	return s.size > 0 && s.slack > 2<<30 && (s.slack > s.size/10 || s.free < s.size/20)
}

func btrfsSlack(path string) slack {
	out, _ := run("btrfs", "filesystem", "usage", "-b", path)
	return parseSlack(out)
}

var reUsage = regexp.MustCompile(`Device size:\s+(\d+)|Device unallocated:\s+(\d+)|(?m)^Data,\S+ Size:(\d+), Used:(\d+)`)

func parseSlack(out string) (s slack) {
	for _, m := range reUsage.FindAllStringSubmatch(out, -1) {
		n := func(i int) int64 { x, _ := strconv.ParseInt(m[i], 10, 64); return x }
		switch {
		case m[1] != "":
			s.size = n(1)
		case m[2] != "":
			s.free = n(2)
		case m[3] != "":
			s.slack += n(3) - n(4)
		}
	}
	return
}

// tuneMD gives arrays with parity a larger cache, which mainly helps writing.
func tuneMD(t careTarget) {
	if t.arrays == nil {
		return
	}
	total, _ := memInfo()
	for _, a := range t.arrays() {
		if a.Level == "raid5" || a.Level == "raid6" {
			os.WriteFile("/sys/block/"+a.Dev+"/md/stripe_cache_size", []byte(strconv.Itoa(stripeCache(total, len(a.Members)))), 0)
		}
	}
}

// stripeCache is a number of 4 KiB pages per disk, at most 1/64 of the memory.
func stripeCache(mem int64, disks int) int {
	n := 8192
	for n > 256 && int64(n)*4096*int64(max(disks, 1)) > mem/64 {
		n /= 2
	}
	return n
}

func tidyAll(log func(string)) error {
	var errs []error
	for _, t := range careTargets() {
		log("== " + t.Name + "\n")
		if err := tidyVolume(t, log); err != nil {
			errs = append(errs, fmt.Errorf("%s：%w", t.Name, err))
		}
	}
	if err := refreshBoot(); err != nil {
		errs = append(errs, fmt.Errorf("系統硬碟的開機程式：%w", err))
	}
	ds, _ := listDisks()
	for _, d := range ds {
		if d.Smart.OK != nil {
			run("smartctl", "-t", "short", d.Path)
		}
	}
	return errors.Join(errs...)
}

func checkAll(log func(string)) error {
	var errs []error
	for _, t := range careTargets() {
		log("== " + t.Name + "\n")
		if err := checkVolume(t.Name, log); err != nil {
			errs = append(errs, fmt.Errorf("%s：%w", t.Name, err))
		}
	}
	// The long test also reads the parts that no volume uses. Disks do it by
	// themselves over some hours; the result shows up in the health of the disk.
	ds, _ := listDisks()
	for _, d := range ds {
		if d.Smart.OK != nil {
			run("smartctl", "-t", "long", d.Path)
		}
	}
	return errors.Join(errs...)
}

func careLoop() {
	// The timers of the packages would run the same checks a second time.
	run("systemctl", "disable", "--now", "mdcheck_start.timer", "mdcheck_continue.timer")
	for _, t := range careTargets() {
		tuneMD(t)
		if t.Kind == "zfs" {
			run("zfs", "set", "org.debian:periodic-scrub=disable", t.pool())
			run("zfs", "set", "org.debian:periodic-trim=disable", t.pool())
		}
	}
	time.Sleep(3 * time.Minute)
	for n, c := range careAll() {
		if c.Running { // a restart cut it off
			careSet(n, func(c *Care) { c.Running = false })
			startJob("繼續檢查 "+n, func(log func(string)) error { return checkVolume(n, log) })
		}
	}
	var lastCheck, lastTidy time.Time
	for ; ; time.Sleep(time.Minute) {
		c, now := view().Care.orDefault(), time.Now()
		for _, x := range careAll() {
			if x.Start.After(lastCheck) {
				lastCheck = x.Start
			}
			if x.Tidied.After(lastTidy) {
				lastTidy = x.Tidied
			}
		}
		if c.checkDue(now, lastCheck) && len(careTargets()) > 0 {
			lastCheck = now
			startJob("定期檢查資料", checkAll)
		} else if c.tidyDue(now, lastTidy) {
			lastTidy = now
			startJob("定期最佳化", tidyAll)
		}
	}
}
