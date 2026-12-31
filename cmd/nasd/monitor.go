package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

func statfs(p string) (size, used, avail int64) {
	var f syscall.Statfs_t
	if syscall.Statfs(p, &f) != nil {
		return
	}
	b := int64(f.Bsize)
	return int64(f.Blocks) * b, int64(f.Blocks-f.Bfree) * b, int64(f.Bavail) * b
}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

// mounts returns mountpoint -> root of the mount inside its file system.
func mounts() map[string]string {
	out := map[string]string{}
	b, _ := os.ReadFile("/proc/self/mountinfo")
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 5 {
			out[unescapeMount(f[4])] = unescapeMount(f[3])
		}
	}
	return out
}

func isMounted(p string) bool { _, ok := mounts()[p]; return ok }

// ---- live statistics ----

type Sample struct {
	T     int64             `json:"t"`
	CPU   float64           `json:"cpu"`
	Mem   float64           `json:"mem"`
	Swap  float64           `json:"swap"`
	RX    float64           `json:"rx"`
	TX    float64           `json:"tx"`
	Read  float64           `json:"read"`
	Write float64           `json:"write"`
	io    map[string]ioRate // by the ID of the unit
}

var samples struct {
	sync.Mutex
	list  []Sample
	disks map[string]ioRate // the latest speed of each single disk
}

type counters struct {
	at                    time.Time
	busy, total           float64
	cores                 [][2]float64 // the same for each
	rx, tx, readB, writeB float64
	mem                   memory
	units                 []ioUnit
	io                    map[string]ioCount    // by the ID of the unit
	disks                 map[string][2]float64 // by the name of the disk
}

func (c counters) since(p counters) (units, disks map[string]ioRate) {
	sec := c.at.Sub(p.at).Seconds()
	units, disks = map[string]ioRate{}, map[string]ioRate{}
	for id, x := range c.io {
		if old, ok := p.io[id]; ok {
			units[id] = x.since(old, sec)
		}
	}
	for n, x := range c.disks {
		if old, ok := p.disks[n]; ok {
			disks[n] = ioCount{r: x[0], w: x[1]}.since(ioCount{r: old[0], w: old[1]}, sec)
		}
	}
	return
}

// cpuTimes reads /proc/stat: the time in use and the whole time, of the
// processor and of each of its cores.
func cpuTimes(stat string) (busy, total float64, cores [][2]float64) {
	for _, l := range strings.Split(stat, "\n") {
		f := strings.Fields(l)
		if len(f) < 9 || !strings.HasPrefix(f[0], "cpu") {
			break
		}
		var x [2]float64
		for i, s := range f[1:9] {
			v, _ := strconv.ParseFloat(s, 64)
			x[1] += v
			if i != 3 && i != 4 { // idle, and waiting for a disk
				x[0] += v
			}
		}
		if f[0] == "cpu" {
			busy, total = x[0], x[1]
		} else {
			cores = append(cores, x)
		}
	}
	return
}

func readCounters() counters {
	c := counters{at: time.Now()}
	b, _ := os.ReadFile("/proc/stat")
	c.busy, c.total, c.cores = cpuTimes(string(b))
	b, _ = os.ReadFile("/proc/net/dev")
	for _, l := range strings.Split(string(b), "\n") {
		n, rest, ok := strings.Cut(l, ":")
		n = strings.TrimSpace(n)
		if f := strings.Fields(rest); ok && len(f) > 8 && physicalNIC(n) {
			r, _ := strconv.ParseFloat(f[0], 64)
			t, _ := strconv.ParseFloat(f[8], 64)
			c.rx += r
			c.tx += t
		}
	}
	us, disks := currentUnits()
	t := sysTree{}
	ds := t.diskstats()
	c.units, c.io, c.disks = us, map[string]ioCount{}, map[string][2]float64{}
	for _, d := range disks {
		c.disks[d] = ds[d]
		c.readB += ds[d][0]
		c.writeB += ds[d][1]
	}
	for _, u := range us {
		c.io[u.ID] = t.count(u, ds)
	}
	c.mem = memNow()
	return c
}

func physicalNIC(n string) bool {
	_, err := os.Stat("/sys/class/net/" + n + "/device")
	return err == nil
}

type memory struct{ total, avail, swapTotal, swapFree int64 }

func memNow() memory {
	b, _ := os.ReadFile("/proc/meminfo")
	return parseMem(string(b))
}

func memInfo() (total, avail int64) {
	m := memNow()
	return m.total, m.avail
}

func parseMem(b string) (m memory) {
	for _, l := range strings.Split(b, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseInt(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			m.total = v * 1024
		case "MemAvailable:":
			m.avail = v * 1024
		case "SwapTotal:":
			m.swapTotal = v * 1024
		case "SwapFree:":
			m.swapFree = v * 1024
		}
	}
	return
}

func sampler() {
	p := readCounters()
	for range time.Tick(5 * time.Second) {
		c := readCounters()
		dt := c.at.Sub(p.at).Seconds()
		s := Sample{T: c.at.Unix(), RX: max(0, c.rx-p.rx) / dt, TX: max(0, c.tx-p.tx) / dt, Read: max(0, c.readB-p.readB) / dt, Write: max(0, c.writeB-p.writeB) / dt}
		if d := c.total - p.total; d > 0 {
			s.CPU = (c.busy - p.busy) / d * 100
		}
		if m := c.mem; m.total > 0 {
			s.Mem = float64(m.total-m.avail) / float64(m.total) * 100
		}
		if m := c.mem; m.swapTotal > 0 {
			s.Swap = float64(m.swapTotal-m.swapFree) / float64(m.swapTotal) * 100
		}
		var single map[string]ioRate
		s.io, single = c.since(p)
		samples.Lock()
		samples.disks = single
		samples.list = append(samples.list, s)
		if len(samples.list) > 180 {
			samples.list = samples.list[1:]
		}
		samples.Unlock()
		p = c
	}
}

func cpuTemp() (temp int) {
	zs, _ := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	for _, z := range zs {
		t, _ := strconv.Atoi(sysStr(z))
		temp = max(temp, t/1000)
	}
	return
}

func overview() map[string]any {
	host, _ := os.Hostname()
	up, _, _ := strings.Cut(sysStr("/proc/uptime"), ".")
	upSec, _ := strconv.ParseInt(up, 10, 64)
	mem := memNow()
	cpu, cores := "", 0
	f, err := os.Open("/proc/cpuinfo")
	if err == nil {
		for sc := bufio.NewScanner(f); sc.Scan(); {
			k, v, _ := strings.Cut(sc.Text(), ":")
			switch strings.TrimSpace(k) {
			case "model name":
				cpu = strings.TrimSpace(v)
			case "processor":
				cores++
			}
		}
		f.Close()
	}
	osName := ""
	for _, l := range strings.Split(sysStr("/etc/os-release"), "\n") {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			osName = strings.Trim(v, `"`)
		}
	}
	temp := cpuTemp()
	samples.Lock()
	hist, single := append([]Sample{}, samples.list...), samples.disks
	samples.Unlock()
	units, disks := currentUnits()
	return map[string]any{"host": host, "uptime": upSec, "cpu": cpu, "cores": cores, "memTotal": mem.total, "memAvail": mem.avail, "swapTotal": mem.swapTotal, "swapFree": mem.swapFree,
		"os": osName, "kernel": sysStr("/proc/sys/kernel/osrelease"), "temp": temp, "load": strings.Fields(sysStr("/proc/loadavg") + " 0 0 0")[:3],
		"history": hist, "units": unitHistories(units, hist), "disks": sysTree{}.speeds(units, disks, single), "version": version, "time": time.Now().Format(time.RFC3339), "net": interfaces()}
}

func interfaces() []map[string]any {
	out := []map[string]any{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagLoopback != 0 || strings.HasPrefix(i.Name, "veth") || strings.HasPrefix(i.Name, "br-") || strings.HasPrefix(i.Name, "vnet") || strings.HasPrefix(i.Name, "macvtap") || strings.HasPrefix(i.Name, "vb-") || strings.HasPrefix(i.Name, "virbr") || i.Name == "docker0" {
			continue
		}
		ips := []string{}
		as, _ := i.Addrs()
		// A port that machines share keeps its address on the bridge.
		if m := linkBase("/sys/class/net/" + i.Name + "/master"); strings.HasPrefix(m, "vb-") {
			if b, err := net.InterfaceByName(m); err == nil {
				as, _ = b.Addrs()
			}
		}
		for _, a := range as {
			ips = append(ips, a.String())
		}
		speed, _ := strconv.Atoi(sysStr("/sys/class/net/" + i.Name + "/speed"))
		out = append(out, map[string]any{"name": i.Name, "mac": i.HardwareAddr.String(), "up": i.Flags&net.FlagRunning != 0, "ips": ips, "speed": speed})
	}
	return out
}

// ---- events and notifications ----

type Event struct {
	T     time.Time `json:"t"`
	Level string    `json:"level"` // info, warn, error
	Msg   string    `json:"msg"`
	Cat   string    `json:"cat,omitempty"`  // one of logCats
	User  string    `json:"user,omitempty"` // who did it, and from where
	IP    string    `json:"ip,omitempty"`
}

var evMu sync.Mutex

func eventFile() string { return filepath.Join(stateDir, "events.jsonl") }

func event(level, msg string) { logEvent(Event{Level: level, Msg: msg}) }

// eventIn is for a text that does not tell what it is about.
func eventIn(cat, level, msg string) { logEvent(Event{Level: level, Msg: msg, Cat: cat}) }

// The journal takes the level from this prefix.
var journalLevel = func() map[string]string {
	if os.Getenv("JOURNAL_STREAM") == "" {
		return nil
	}
	return map[string]string{"error": "<3>", "warn": "<4>"}
}()

func logEvent(e Event) {
	e.T = time.Now()
	e.fill()
	b, _ := json.Marshal(e)
	evMu.Lock()
	if fi, err := os.Stat(eventFile()); err == nil && fi.Size() > eventMax {
		os.Rename(eventFile(), eventFile()+".1")
	}
	if f, err := os.OpenFile(eventFile(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Write(append(b, '\n'))
		f.Close()
	}
	evMu.Unlock()
	changed()
	fmt.Println(journalLevel[e.Level]+e.Level+":", e.Msg)
	if e.Level != "info" {
		go func() {
			if err := notify(view().Notify, e, ""); err != nil {
				fmt.Println("notify:", err)
			}
		}()
	}
}

func recentEvents(n int) []Event {
	evMu.Lock()
	b, _ := os.ReadFile(eventFile())
	evMu.Unlock()
	ls := bytes.Split(bytes.TrimSpace(b), []byte("\n"))
	out := []Event{}
	for i := len(ls) - 1; i >= 0 && len(out) < n; i-- {
		var e Event
		if json.Unmarshal(ls[i], &e) == nil {
			e.fill()
			out = append(out, e)
		}
	}
	return out
}

// ---- health checks ----

var (
	alertMu sync.Mutex
	alerted = map[string]string{}
)

// wasAlerted forgets a condition that is over, and tells whether there was one.
func wasAlerted(key string) bool {
	alertMu.Lock()
	defer alertMu.Unlock()
	was := alerted[key] != ""
	alerted[key] = ""
	return was
}

// alert reports a condition once, and again when it changes.
func alert(key, val, level, msg string) {
	alertMu.Lock()
	same := alerted[key] == val
	alerted[key] = val
	alertMu.Unlock()
	if same {
		return
	}
	if msg != "" {
		eventIn(startCat(alertCats, key), level, msg)
	}
}

func healthLoop() {
	for {
		for _, v := range view().Volumes {
			i := volumeInfo(v)
			switch i.Health {
			case "healthy":
				if wasAlerted("vol:" + v.Name) {
					event("info", v.Name+" 已恢復正常")
				}
			case "rebuilding":
				alert("vol:"+v.Name, "rebuilding", "warn", v.Name+" 正在重建")
			case "changing":
			case "degraded":
				alert("vol:"+v.Name, "degraded", "error", v.Name+" 已降級，有硬碟故障或遺失，請盡快更換")
			default:
				alert("vol:"+v.Name, "failed", "error", v.Name+" 無法使用："+i.Detail)
			}
			full := ""
			if i.Size > 0 && float64(i.Used)/float64(i.Size) > 0.9 {
				full = "full"
			}
			m := ""
			if full != "" {
				m = v.Name + " 已使用超過 90%"
			}
			alert("full:"+v.Name, full, "warn", m)
		}
		watchSystem()
		rejoin()
		if ds, err := listDisks(); err == nil {
			rememberSmart(ds)
			for _, d := range ds {
				h := d.Health
				if h.Level == "bad" {
					msg := fmt.Sprintf("硬碟 %s（%s）有故障風險，請備份並盡快更換：%s", d.Name, d.Serial, strings.Join(h.Why, "、"))
					alert("smart:"+d.ID, msg, "error", msg)
				} else if h.Level == "watch" {
					// The temperature changes all the time, so it is not part of the key.
					key := strings.Join(slices.DeleteFunc(slices.Clone(h.Why), func(s string) bool { return strings.HasPrefix(s, "溫度") }), "、")
					alert("smart:"+d.ID, "watch"+key, "warn", fmt.Sprintf("硬碟 %s（%s）需要留意：%s", d.Name, d.Serial, strings.Join(h.Why, "、")))
				} else {
					alert("smart:"+d.ID, "", "", "")
				}
			}
		}
		time.Sleep(time.Minute)
	}
}
