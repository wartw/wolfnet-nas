package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/smtp"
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
	T     int64   `json:"t"`
	CPU   float64 `json:"cpu"`
	Mem   float64 `json:"mem"`
	RX    float64 `json:"rx"`
	TX    float64 `json:"tx"`
	Read  float64 `json:"read"`
	Write float64 `json:"write"`
}

var samples struct {
	sync.Mutex
	list []Sample
}

type counters struct {
	at                        time.Time
	busy, total               float64
	rx, tx, readB, writeB     float64
	memTotal, memAvail, swapU int64
}

func readCounters() counters {
	c := counters{at: time.Now()}
	b, _ := os.ReadFile("/proc/stat")
	if l, _, ok := strings.Cut(string(b), "\n"); ok {
		for i, f := range strings.Fields(l)[1:] {
			v, _ := strconv.ParseFloat(f, 64)
			if i < 8 {
				c.total += v
				if i != 3 && i != 4 {
					c.busy += v
				}
			}
		}
	}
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
	b, _ = os.ReadFile("/proc/diskstats")
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 10 {
			continue
		}
		if _, err := os.Stat("/sys/block/" + f[2] + "/device"); err != nil {
			continue
		}
		r, _ := strconv.ParseFloat(f[5], 64)
		w, _ := strconv.ParseFloat(f[9], 64)
		c.readB += r * 512
		c.writeB += w * 512
	}
	c.memTotal, c.memAvail = memInfo()
	return c
}

func physicalNIC(n string) bool {
	_, err := os.Stat("/sys/class/net/" + n + "/device")
	return err == nil
}

func memInfo() (total, avail int64) {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseInt(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			total = v * 1024
		case "MemAvailable:":
			avail = v * 1024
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
		if c.memTotal > 0 {
			s.Mem = float64(c.memTotal-c.memAvail) / float64(c.memTotal) * 100
		}
		samples.Lock()
		samples.list = append(samples.list, s)
		if len(samples.list) > 180 {
			samples.list = samples.list[1:]
		}
		samples.Unlock()
		p = c
	}
}

func overview() map[string]any {
	host, _ := os.Hostname()
	up, _, _ := strings.Cut(sysStr("/proc/uptime"), ".")
	upSec, _ := strconv.ParseInt(up, 10, 64)
	total, avail := memInfo()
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
	temp := 0
	zs, _ := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	for _, z := range zs {
		t, _ := strconv.Atoi(sysStr(z))
		temp = max(temp, t/1000)
	}
	samples.Lock()
	hist := append([]Sample{}, samples.list...)
	samples.Unlock()
	return map[string]any{"host": host, "uptime": upSec, "cpu": cpu, "cores": cores, "memTotal": total, "memAvail": avail,
		"os": osName, "kernel": sysStr("/proc/sys/kernel/osrelease"), "temp": temp, "load": strings.Fields(sysStr("/proc/loadavg") + " 0 0 0")[:3],
		"history": hist, "version": version, "time": time.Now().Format(time.RFC3339), "net": interfaces()}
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
}

var evMu sync.Mutex

func eventFile() string { return filepath.Join(stateDir, "events.jsonl") }

func event(level, msg string) {
	e := Event{time.Now(), level, msg}
	b, _ := json.Marshal(e)
	evMu.Lock()
	if fi, err := os.Stat(eventFile()); err == nil && fi.Size() > 4<<20 {
		os.Rename(eventFile(), eventFile()+".1")
	}
	if f, err := os.OpenFile(eventFile(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Write(append(b, '\n'))
		f.Close()
	}
	evMu.Unlock()
	fmt.Println(level+":", msg)
	if level != "info" {
		go func() {
			if err := notify(view().Notify, e); err != nil {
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
			out = append(out, e)
		}
	}
	return out
}

func notify(n Notify, e Event) error {
	host, _ := os.Hostname()
	text := fmt.Sprintf("[%s] %s", host, e.Msg)
	var first error
	if n.Webhook != "" {
		// "text" and "content" cover Slack, Mattermost and Discord.
		b, _ := json.Marshal(map[string]any{"text": text, "content": text, "level": e.Level, "time": e.T})
		c := http.Client{Timeout: 15 * time.Second}
		r, err := c.Post(n.Webhook, "application/json", bytes.NewReader(b))
		if err == nil {
			r.Body.Close()
			if r.StatusCode >= 300 {
				err = fmt.Errorf("Webhook 回應 %s", r.Status)
			}
		}
		first = err
	}
	if n.SMTPHost != "" && n.To != "" {
		var auth smtp.Auth
		if n.SMTPUser != "" {
			auth = smtp.PlainAuth("", n.SMTPUser, n.SMTPPass, n.SMTPHost)
		}
		msg := "From: " + n.From + "\r\nTo: " + n.To + "\r\nSubject: =?UTF-8?B?" + b64(text) + "?=\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + text + "\r\n"
		if err := smtp.SendMail(fmt.Sprintf("%s:%d", n.SMTPHost, n.SMTPPort), auth, n.From, []string{n.To}, []byte(msg)); err != nil && first == nil {
			first = err
		}
	}
	return first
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
		event(level, msg)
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
