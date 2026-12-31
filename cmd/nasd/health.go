package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

/*
How likely is a disk to die soon?

Changing a volume reads and writes every disk from end to end, so that is when
a weak one gives up. The own verdict of a disk ("PASSED") comes too late: in
Backblaze's fleet 77 % of the disks that failed had a count above zero in SMART
5, 187, 188, 197 or 198 before, against 4 % of the healthy ones, and Google
found that the first bad sector already raises the odds many times. So the
counts are judged here, and also whether they grow. About a quarter of all
failures still comes without any sign.
*/

type HealthConf struct {
	Set     bool `json:"set"`
	Realloc int  `json:"realloc"` // replaced sectors from which a disk counts as failing
	Temp    int  `json:"temp"`    // °C
	Wear    int  `json:"wear"`    // percent of the life of an SSD
}

func (c HealthConf) orDefault() HealthConf {
	if !c.Set {
		return HealthConf{Realloc: 10, Temp: 55, Wear: 90}
	}
	return c
}

func (c HealthConf) check() error {
	if c.Realloc < 1 || c.Realloc > 1000 || c.Temp < 40 || c.Temp > 70 || c.Wear < 50 || c.Wear > 100 {
		return errors.New("重新配置磁區要在 1 到 1000 之間，溫度 40 到 70 度，SSD 磨損 50 到 100%")
	}
	return nil
}

// Verdict on one disk. bad: must not take part in a change. watch: may, after
// a warning. unknown: no SMART.
type Verdict struct {
	Level string   `json:"level"` // ok, watch, bad, unknown
	Why   []string `json:"why"`
}

// counts are kept per disk and day to see whether they grow.
type counts struct {
	Day     string `json:"day"`
	Realloc int64  `json:"r"`
	Bad     int64  `json:"b"` // sectors and reads that failed for good
	CRC     int64  `json:"c"`
}

func (s Smart) counts(day time.Time) counts {
	return counts{day.Format("2006-01-02"), s.Reallocated, s.Pending + s.Offline + s.Reported + s.Media, s.CRC}
}

// judge also looks at what hangs on the disk: with data on it, a system disk
// takes the system along when it wears out, so that is said earlier.
func (d Disk) judge(past []counts, c HealthConf) Verdict {
	both := d.Use == "system" && d.Volume != ""
	if both {
		c.Wear = min(c.Wear, sysWear)
	}
	v := judge(d.Smart, past, c)
	if both && (v.Level == "bad" || v.Level == "watch" && d.Smart.Wear >= c.Wear) {
		v.Why = append(v.Why, "系統和 "+d.Volume+" 的資料都在這顆硬碟上，壞掉時會一起失效，請先備份並準備更換")
	}
	return v
}

func judge(s Smart, past []counts, c HealthConf) Verdict {
	bad, watch := []string{}, []string{}
	if s.OK != nil && !*s.OK {
		bad = append(bad, "硬碟自己判定即將故障")
	}
	for _, f := range s.Failing {
		bad = append(bad, "SMART 項目 "+f+" 低於廠商門檻")
	}
	n := func(x int64, text string) {
		if x > 0 {
			bad = append(bad, fmt.Sprintf(text, x))
		}
	}
	n(s.Pending, "有 %d 個磁區讀不出來")
	n(s.Offline, "有 %d 個磁區無法修正")
	n(s.Reported, "發生過 %d 次無法修正的讀取錯誤")
	n(s.Media, "發生過 %d 次無法修正的資料錯誤")
	if s.TestFailed {
		bad = append(bad, "上次自我檢測沒有通過")
	}
	if s.Critical {
		bad = append(bad, "SSD 發出嚴重警告")
	}
	switch {
	case s.Reallocated >= int64(c.Realloc):
		bad = append(bad, fmt.Sprintf("已替換 %d 個壞磁區，達到門檻 %d", s.Reallocated, c.Realloc))
	case s.Reallocated > 0:
		watch = append(watch, fmt.Sprintf("已替換 %d 個壞磁區", s.Reallocated))
	}
	if len(past) > 0 {
		now := s.counts(time.Now())
		if d := now.Realloc - past[0].Realloc; d > 0 {
			bad = append(bad, fmt.Sprintf("壞磁區在 30 天內增加 %d 個", d))
		}
		if d := now.CRC - past[0].CRC; d > 0 {
			watch = append(watch, fmt.Sprintf("30 天內有 %d 次傳輸錯誤，請檢查線材和接頭", d))
		}
	}
	switch {
	case s.Wear >= 100:
		bad = append(bad, fmt.Sprintf("SSD 壽命已用完（%d%%）", s.Wear))
	case s.Wear >= c.Wear:
		watch = append(watch, fmt.Sprintf("SSD 壽命已用 %d%%", s.Wear))
	}
	switch {
	case s.Temp >= c.Temp+10:
		bad = append(bad, fmt.Sprintf("溫度 %d°C，過熱", s.Temp))
	case s.Temp >= c.Temp:
		watch = append(watch, fmt.Sprintf("溫度 %d°C，偏高", s.Temp))
	}
	if s.Timeouts > 100 {
		watch = append(watch, fmt.Sprintf("指令逾時 %d 次", s.Timeouts))
	}
	if s.Hours > 5*365*24 {
		watch = append(watch, fmt.Sprintf("已使用約 %d 年", s.Hours/(365*24)))
	}
	switch {
	case len(bad) > 0:
		return Verdict{"bad", append(bad, watch...)}
	case len(watch) > 0:
		return Verdict{"watch", watch}
	case s.OK == nil:
		return Verdict{"unknown", []string{"讀不到 SMART"}}
	}
	return Verdict{"ok", []string{}}
}

// ---- history ----

var histMu sync.Mutex

func histFile() string { return filepath.Join(stateDir, "smart.json") }

func histRead() map[string][]counts {
	m := map[string][]counts{}
	b, _ := os.ReadFile(histFile())
	json.Unmarshal(b, &m)
	return m
}

// smartPast gives what is known from the last 30 days, oldest first.
func smartPast(id string) []counts {
	histMu.Lock()
	defer histMu.Unlock()
	return histRead()[id]
}

// remember keeps the first reading of each day for 30 days.
func remember(l []counts, n counts, now time.Time) []counts {
	first := now.AddDate(0, 0, -30).Format("2006-01-02")
	l = slices.DeleteFunc(slices.Clone(l), func(c counts) bool { return c.Day < first || c.Day > n.Day })
	if len(l) == 0 || l[len(l)-1].Day != n.Day {
		l = append(l, n)
	}
	return l
}

func rememberSmart(ds []Disk) {
	histMu.Lock()
	defer histMu.Unlock()
	m, now, changed := histRead(), time.Now(), false
	for _, d := range ds {
		if d.Smart.OK == nil {
			continue
		}
		n := remember(m[d.ID], d.Smart.counts(now), now)
		if len(n) != len(m[d.ID]) || n[len(n)-1] != m[d.ID][len(n)-1] {
			m[d.ID], changed = n, true
		}
	}
	if changed {
		b, _ := json.Marshal(m)
		writeFile(histFile(), string(b), 0o600)
	}
}

// ---- before a change ----

// careful judges a disk on numbers read now, even if that wakes it.
func careful(d Disk) Verdict {
	smartMu <- struct{}{}
	delete(smartCache, d.ID)
	<-smartMu
	return judge(readSmart(d, false), smartPast(d.ID), view().Health.orDefault())
}

func names(ds []Disk) string {
	l := []string{}
	for _, d := range ds {
		l = append(l, d.Name)
	}
	return strings.Join(l, "、")
}

// refuseWeak stops a disk with any trace of damage from joining a volume.
func refuseWeak(ds []Disk) error {
	for _, d := range ds {
		s := careful(d)
		if s.Level == "bad" || readSmart(d, true).Reallocated > 0 {
			return fmt.Errorf("%s 有故障風險，不能加入儲存空間：%s", d.Name, strings.Join(s.Why, "、"))
		}
	}
	return nil
}

// selfTest runs the short test of every disk at once and judges them again.
// Disks that cannot do it are left to the numbers.
func selfTest(ds []Disk, log func(string)) error {
	log("開始前先檢測硬碟：" + names(ds) + "\n")
	running := []Disk{}
	for _, d := range ds {
		if _, err := run("smartctl", "-t", "short", d.Path); err != nil {
			log(d.Name + " 不支援自我檢測，只看 SMART 數值\n")
		} else {
			running = append(running, d)
		}
	}
	for end := time.Now().Add(15 * time.Minute); len(running) > 0 && time.Now().Before(end); {
		time.Sleep(10 * time.Second)
		running = slices.DeleteFunc(running, func(d Disk) bool { return !readSmart(d, false).Testing })
	}
	if len(running) > 0 {
		return errors.New("硬碟檢測太久沒有完成，沒有做任何變更：" + names(running))
	}
	for _, d := range ds {
		if v := careful(d); v.Level == "bad" {
			return fmt.Errorf("%s 沒有通過檢測，沒有做任何變更：%s", d.Name, strings.Join(v.Why, "、"))
		}
	}
	log("硬碟檢測通過\n")
	return nil
}
