package main

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
)

/*
Settings of the machine that people used to make on the command line of Ubuntu.
Nobody can log in there once root is locked, so everything has to be here.
*/

type SysConf struct {
	Proxy   string      `json:"proxy"`   // http://user:pass@host:port for outgoing connections
	NoProxy string      `json:"noProxy"` // hosts reached directly
	Mirror  string      `json:"mirror"`  // where Ubuntu packages come from
	Docker  []string    `json:"docker"`  // mirrors of Docker Hub
	Sleep   int         `json:"sleep"`   // minutes until idle hard disks stop; 0 = never
	Power   []PowerRule `json:"power"`
	Hosts   []HostLine  `json:"hosts"`
	Syslog  string      `json:"syslog"`  // udp://, tcp:// or tls://host:port
	Journal int         `json:"journal"` // MB kept of the system log; 0 = automatic
	ARC     int         `json:"arc"`     // MB of memory ZFS may use; 0 = automatic
}

type PowerRule struct {
	Act  string `json:"act"` // on, off, reboot
	Days []int  `json:"days"`
	Hour int    `json:"hour"`
	Min  int    `json:"min"`
}

type HostLine struct {
	IP    string `json:"ip"`
	Names string `json:"names"`
}

var (
	reHostNames = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*( [A-Za-z0-9][A-Za-z0-9._-]*)*$`)
	reNoProxy   = regexp.MustCompile(`^[A-Za-z0-9.*:/_,-]*$`)
	sleepTimes  = []int{0, 10, 20, 30, 60, 120, 180, 300}
)

func webURL(s string, schemes ...string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || !slices.Contains(schemes, u.Scheme) || u.Host == "" || strings.ContainsAny(s, " \t\r\n\"'\\%$`") {
		return nil, errors.New("網址不正確：" + s)
	}
	return u, nil
}

func (c *SysConf) check() error {
	c.Mirror = strings.TrimRight(c.Mirror, "/")
	c.NoProxy = strings.ReplaceAll(c.NoProxy, " ", "")
	if c.Proxy != "" {
		if u, err := webURL(c.Proxy, "http"); err != nil || u.Port() == "" || strings.Trim(u.Path, "/") != "" {
			return errors.New("代理伺服器要寫成 http://主機:連接埠。帳號或密碼不能有 % 等特殊符號")
		}
	}
	if !reNoProxy.MatchString(c.NoProxy) {
		return errors.New("不經代理的主機用逗號分開")
	}
	if c.Mirror != "" {
		if _, err := webURL(c.Mirror, "http", "https"); err != nil {
			return err
		}
	}
	for i, m := range c.Docker {
		c.Docker[i] = strings.TrimRight(m, "/")
		if u, err := webURL(m, "https", "http"); err != nil || strings.Trim(u.Path, "/") != "" {
			return errors.New("Docker 映像來源要寫成 https://主機")
		}
	}
	if !slices.Contains(sleepTimes, c.Sleep) {
		return errors.New("休眠時間不正確")
	}
	for _, p := range c.Power {
		if p.Act != "on" && p.Act != "off" && p.Act != "reboot" || len(p.Days) == 0 || p.Hour < 0 || p.Hour > 23 || p.Min < 0 || p.Min > 59 || slices.ContainsFunc(p.Days, func(d int) bool { return d < 0 || d > 6 }) {
			return errors.New("定時開關機至少要選一天，時間也要正確")
		}
	}
	for i, l := range c.Hosts {
		c.Hosts[i].Names = strings.Join(strings.Fields(l.Names), " ")
		if a, err := netip.ParseAddr(l.IP); err != nil || a.Zone() != "" || !reHostNames.MatchString(c.Hosts[i].Names) {
			return errors.New("主機對照表的 IP 或名稱不正確：" + l.IP + " " + l.Names)
		}
	}
	if c.Syslog != "" {
		if u, err := webURL(c.Syslog, "udp", "tcp", "tls"); err != nil || u.Port() == "" {
			return errors.New("記錄伺服器要寫成 udp://主機:514，也可以用 tcp 或 tls")
		}
	}
	if c.Journal != 0 && (c.Journal < 50 || c.Journal > 100000) {
		return errors.New("系統記錄要保留 50 MB 以上")
	}
	total, _ := memInfo()
	if c.ARC != 0 && (c.ARC < 256 || int64(c.ARC)<<20 > total*9/10) {
		return errors.New("ZFS 快取要在 256 MB 到記憶體的九成之間")
	}
	return nil
}

// ---- outgoing proxy ----

var proxyConf struct {
	sync.RWMutex
	f func(*url.URL) (*url.URL, error)
}

func init() {
	t := http.DefaultTransport.(*http.Transport)
	t.Proxy = func(r *http.Request) (*url.URL, error) {
		proxyConf.RLock()
		defer proxyConf.RUnlock()
		if proxyConf.f == nil {
			return http.ProxyFromEnvironment(r)
		}
		return proxyConf.f(r.URL)
	}
}

const (
	aptProxy    = "/etc/apt/apt.conf.d/95nas-proxy"
	dockerProxy = "/etc/systemd/system/docker.service.d/nas-proxy.conf"
	hostsBegin  = "# nas begin"
	hostsEnd    = "# nas end"
)

func (c SysConf) direct() string {
	l := "localhost,127.0.0.0/8,::1,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,.local"
	if c.NoProxy != "" {
		l += "," + c.NoProxy
	}
	return l
}

// setProxy tells this program and everything that it starts.
func setProxy(c SysConf) {
	proxyConf.Lock()
	defer proxyConf.Unlock()
	if c.Proxy == "" {
		if proxyConf.f != nil {
			for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY"} {
				os.Unsetenv(k)
				os.Unsetenv(strings.ToLower(k))
			}
		}
		proxyConf.f = nil
		return
	}
	for k, v := range map[string]string{"HTTP_PROXY": c.Proxy, "HTTPS_PROXY": c.Proxy, "NO_PROXY": c.direct()} {
		os.Setenv(k, v)
		os.Setenv(strings.ToLower(k), v)
	}
	proxyConf.f = (&httpproxy.Config{HTTPProxy: c.Proxy, HTTPSProxy: c.Proxy, NoProxy: c.direct()}).ProxyFunc()
}

// putFile writes a settings file, or removes it when there is nothing to say.
// It tells whether anything changed.
func putFile(path, data string, mode os.FileMode) (bool, error) {
	old, err := os.ReadFile(path)
	if data == "" {
		if err != nil {
			return false, nil
		}
		return true, os.Remove(path)
	}
	if err == nil && string(old) == data {
		return false, nil
	}
	if err := os.MkdirAll(path[:strings.LastIndex(path, "/")], 0o755); err != nil {
		return false, err
	}
	return true, writeFile(path, data, mode)
}

// ---- apply ----

// applySystem brings the machine in line with the settings. It is also run at
// every start, so it only touches what differs.
func applySystem(c SysConf) error {
	var errs []error
	add := func(what string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("%s：%w", what, err))
		}
	}
	setProxy(c)
	t := ""
	if c.Proxy != "" {
		t = fmt.Sprintf("Acquire::http::Proxy %q;\nAcquire::https::Proxy %q;\n", c.Proxy, c.Proxy)
	}
	_, err := putFile(aptProxy, t, 0o600)
	add("套件的代理伺服器", err)
	if t = ""; c.Proxy != "" {
		t = fmt.Sprintf("[Service]\nEnvironment=\"HTTP_PROXY=%s\" \"HTTPS_PROXY=%s\" \"NO_PROXY=%s\"\n", c.Proxy, c.Proxy, c.direct())
	}
	changed, err := putFile(dockerProxy, t, 0o600)
	add("Docker 的代理伺服器", err)
	if changed {
		run("systemctl", "daemon-reload")
		if _, err := run("systemctl", "is-active", "docker"); err == nil {
			_, err = run("systemctl", "restart", "docker")
			add("重新啟動 Docker", err)
		}
	}
	add("Docker 映像來源", dockerMirrors(c.Docker))
	b, err := os.ReadFile("/etc/hosts")
	if err == nil {
		if n := hostsFile(string(b), c.Hosts); n != string(b) {
			err = writeFile("/etc/hosts", n, 0o644)
		}
	}
	add("主機對照表", err)
	if t = ""; c.Journal > 0 {
		t = fmt.Sprintf("[Journal]\nSystemMaxUse=%dM\n", c.Journal)
	}
	if changed, err = putFile("/etc/systemd/journald.conf.d/nas.conf", t, 0o644); changed {
		run("systemctl", "restart", "systemd-journald")
	}
	add("系統記錄", err)
	if t = ""; c.ARC > 0 {
		t = fmt.Sprintf("options zfs zfs_arc_max=%d\n", int64(c.ARC)<<20)
	}
	if changed, err = putFile("/etc/modprobe.d/nas-zfs.conf", t, 0o644); changed {
		os.WriteFile("/sys/module/zfs/parameters/zfs_arc_max", []byte(strconv.FormatInt(int64(c.ARC)<<20, 10)), 0)
	}
	add("ZFS 快取", err)
	diskSleep(c.Sleep)
	setSyslog(c.Syslog)
	setAlarm(c.Power)
	return errors.Join(errs...)
}

func hostsFile(old string, l []HostLine) string {
	if a, b, ok := strings.Cut(old, hostsBegin+"\n"); ok {
		_, b, _ = strings.Cut(b, hostsEnd+"\n")
		old = a + b
	}
	if len(l) == 0 {
		return old
	}
	if old != "" && !strings.HasSuffix(old, "\n") {
		old += "\n"
	}
	old += hostsBegin + "\n"
	for _, x := range l {
		old += x.IP + "\t" + x.Names + "\n"
	}
	return old + hostsEnd + "\n"
}

func dockerMirrors(l []string) error {
	const f = "/etc/docker/daemon.json"
	m := map[string]any{}
	b, err := os.ReadFile(f)
	if err == nil && len(strings.TrimSpace(string(b))) > 0 {
		if err := json.Unmarshal(b, &m); err != nil {
			return err
		}
	}
	if len(l) > 0 {
		m["registry-mirrors"] = l
	} else {
		if _, ok := m["registry-mirrors"]; !ok {
			return nil
		}
		delete(m, "registry-mirrors")
	}
	n, _ := json.MarshalIndent(m, "", "  ")
	changed, err := putFile(f, string(n)+"\n", 0o644)
	if changed && err == nil {
		if _, e := run("systemctl", "is-active", "docker"); e == nil {
			_, err = run("systemctl", "reload", "docker") // containers go on
		}
	}
	return err
}

// ---- package source ----

const ubuntuSources = "/etc/apt/sources.list.d/ubuntu.sources"

func sourcesFile(mirror, suite string) string {
	if mirror == "" {
		mirror = "http://archive.ubuntu.com/ubuntu"
	}
	s := "# Written by nasd. Change the source in the web page.\n"
	// Security fixes always come from Ubuntu itself, a mirror can be days late.
	for _, x := range [][2]string{{mirror, suite + " " + suite + "-updates"}, {"http://security.ubuntu.com/ubuntu", suite + "-security"}} {
		s += "Types: deb\nURIs: " + x[0] + "/\nSuites: " + x[1] + "\nComponents: main restricted universe multiverse\nSigned-By: /usr/share/keyrings/ubuntu-archive-keyring.gpg\n\n"
	}
	return s
}

func setMirror(mirror string) error {
	suite := osRelease("VERSION_CODENAME")
	if suite == "" {
		return errors.New("無法確認 Ubuntu 版本")
	}
	old, oldErr := os.ReadFile(ubuntuSources)
	list, listErr := os.ReadFile("/etc/apt/sources.list")
	if mirror == "" && !strings.Contains(string(old), "Written by nasd") {
		return nil
	}
	if err := writeFile(ubuntuSources, sourcesFile(mirror, suite), 0o644); err != nil {
		return err
	}
	if listErr == nil {
		writeFile("/etc/apt/sources.list", "# Ubuntu is in sources.list.d/ubuntu.sources\n", 0o644)
	}
	out, err := runOpt(cmdOpt{Timeout: 10 * time.Minute}, "apt-get", "-o", "DPkg::Lock::Timeout=300", "-o", "APT::Update::Error-Mode=any", "update")
	if err != nil {
		if oldErr == nil {
			writeFile(ubuntuSources, string(old), 0o644)
		} else {
			os.Remove(ubuntuSources)
		}
		if listErr == nil {
			writeFile("/etc/apt/sources.list", string(list), 0o644)
		}
		return fmt.Errorf("這個來源不能用，已改回原本的來源：%w", errors.Join(err, errors.New(out[max(0, len(out)-300):])))
	}
	return nil
}

// ---- disks at rest ----

// standbyCode is how hdparm -S writes a time.
func standbyCode(min int) int {
	if min <= 20 {
		return min * 12
	}
	return 240 + min/30
}

func diskSleep(min int) {
	ds, _ := listDisks()
	for _, d := range ds {
		if !d.SSD && d.Tran != "usb" {
			run("hdparm", "-q", "-S", strconv.Itoa(standbyCode(min)), d.Path)
		}
	}
}

// ---- power ----

func nextPower(l []PowerRule, act string, now time.Time) time.Time {
	var next time.Time
	for _, p := range l {
		if p.Act != act {
			continue
		}
		for d := 0; d <= 7; d++ {
			t := time.Date(now.Year(), now.Month(), now.Day()+d, p.Hour, p.Min, 0, 0, now.Location())
			if t.After(now) && slices.Contains(p.Days, int(t.Weekday())) {
				if next.IsZero() || t.Before(next) {
					next = t
				}
				break
			}
		}
	}
	return next
}

// setAlarm leaves the next start in the clock of the main board.
func setAlarm(l []PowerRule) {
	if t := nextPower(l, "on", time.Now()); !t.IsZero() {
		if _, err := run("rtcwake", "-m", "no", "-t", strconv.FormatInt(t.Unix(), 10)); err != nil {
			alert("rtc", "bad", "warn", "主機板不支援定時開機："+err.Error())
		}
	} else if _, err := os.Stat("/sys/class/rtc/rtc0/wakealarm"); err == nil && !slices.ContainsFunc(l, func(p PowerRule) bool { return p.Act == "on" }) {
		os.WriteFile("/sys/class/rtc/rtc0/wakealarm", []byte("0"), 0)
	}
}

func powerLoop() {
	last, n := time.Now(), 0
	due := "" // off or reboot, waiting for a job to end
	for ; ; time.Sleep(20 * time.Second) {
		now, c := time.Now(), view().Sys
		// A jump of the clock must not switch the NAS off.
		if d := now.Sub(last); d > 0 && d < 5*time.Minute {
			for act, text := range map[string]string{"reboot": "重新開機", "off": "關機"} {
				if t := nextPower(c.Power, act, last); !t.IsZero() && !t.After(now) && due != "off" {
					due = act
					event("info", "到了設定的"+text+"時間")
				}
			}
		}
		last = now
		if n++; n%180 == 0 { // new disks, a changed alarm
			diskSleep(c.Sleep)
			setAlarm(c.Power)
		}
		if due == "" {
			continue
		}
		if !slices.ContainsFunc(c.Power, func(p PowerRule) bool { return p.Act == due }) {
			due = ""
			continue
		}
		if w := working(); w != "" {
			alert("off", w, "info", "還在「"+w+"」，完成後才會關機或重新開機")
			continue
		}
		setAlarm(c.Power)
		if due == "reboot" {
			event("info", "定時重新開機")
			run("systemctl", "reboot")
		} else {
			event("info", "定時關機")
			run("systemctl", "poweroff")
		}
		return
	}
}

// working names a job that a shutdown would cut off.
func working() string {
	for _, j := range listJobs() {
		if j.State == "running" {
			return j.Title
		}
	}
	for _, v := range view().Volumes {
		if v.Goal != nil {
			return "變更 " + v.Name
		}
	}
	return ""
}

// ---- log server ----

var sysLog struct {
	sync.Mutex
	to   string
	stop context.CancelFunc
}

func setSyslog(to string) {
	sysLog.Lock()
	defer sysLog.Unlock()
	if sysLog.to == to {
		return
	}
	if sysLog.stop != nil {
		sysLog.stop()
		sysLog.stop = nil
	}
	if sysLog.to = to; to == "" {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	sysLog.stop = stop
	go func() {
		since := time.Now()
		for ctx.Err() == nil {
			begin := time.Now()
			err := sendLog(ctx, to, since)
			if ctx.Err() != nil {
				return
			}
			since = begin
			if err != nil {
				alert("syslog", "bad", "warn", "無法把記錄送到 "+to+"："+err.Error())
			}
			select {
			case <-ctx.Done():
			case <-time.After(30 * time.Second):
			}
		}
	}()
}

func dialLog(to string) (net.Conn, error) {
	u, err := url.Parse(to)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{Timeout: 10 * time.Second}
	if u.Scheme == "tls" {
		return tls.DialWithDialer(d, "tcp", u.Host, &tls.Config{ServerName: u.Hostname()})
	}
	return d.Dial(u.Scheme, u.Host)
}

func sendLog(ctx context.Context, to string, since time.Time) error {
	c, err := dialLog(to)
	if err != nil {
		return err
	}
	defer c.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p := exec.CommandContext(ctx, "journalctl", "-f", "-o", "json", "--since", "@"+strconv.FormatInt(since.Unix(), 10))
	out, err := p.StdoutPipe()
	if err != nil {
		return err
	}
	if err := p.Start(); err != nil {
		return err
	}
	defer p.Wait()
	defer cancel()
	alert("syslog", "", "", "")
	host, _ := os.Hostname()
	r := bufio.NewReaderSize(out, 1<<20)
	for {
		l, err := r.ReadBytes('\n')
		if err != nil {
			return err
		}
		m := syslogLine(l, host)
		if m == "" {
			continue
		}
		if !strings.HasPrefix(to, "udp:") {
			m = strconv.Itoa(len(m)) + " " + m // RFC 6587
		}
		c.SetWriteDeadline(time.Now().Add(20 * time.Second))
		if _, err := io.WriteString(c, m); err != nil {
			return err
		}
	}
}

// syslogLine turns an entry of the journal into RFC 5424.
func syslogLine(b []byte, host string) string {
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	s := func(k string) string { x, _ := m[k].(string); return x }
	msg := s("MESSAGE")
	if msg == "" {
		return ""
	}
	pri, err := strconv.Atoi(s("PRIORITY"))
	if err != nil || pri < 0 || pri > 7 {
		pri = 6
	}
	us, _ := strconv.ParseInt(s("__REALTIME_TIMESTAMP"), 10, 64)
	name := strings.Map(func(r rune) rune {
		if r <= ' ' || r > '~' {
			return '_'
		}
		return r
	}, s("SYSLOG_IDENTIFIER"))
	if name == "" {
		name = "-"
	}
	pid := s("_PID")
	if pid == "" {
		pid = "-"
	}
	if len(msg) > 1500 {
		msg = strings.ToValidUTF8(msg[:1500], "")
	}
	return fmt.Sprintf("<%d>1 %s %s %.48s %s - - %s", 3*8+pri, time.UnixMicro(us).UTC().Format("2006-01-02T15:04:05.000Z"), host, name, pid, strings.ReplaceAll(msg, "\n", " "))
}

// ---- report for support ----

func diagnose(w io.Writer) error {
	z := gzip.NewWriter(w)
	t := tar.NewWriter(z)
	put := func(name, data string) error {
		if err := t.WriteHeader(&tar.Header{Name: "nas-report/" + name, Mode: 0o644, Size: int64(len(data)), ModTime: time.Now()}); err != nil {
			return err
		}
		_, err := io.WriteString(t, data)
		return err
	}
	for _, x := range []struct {
		name string
		cmd  []string
	}{
		{"nasd.log", []string{"journalctl", "-u", "nasd", "-n", "20000", "--no-pager"}},
		{"system-errors.log", []string{"journalctl", "-p", "warning", "-n", "20000", "--no-pager"}},
		{"kernel.log", []string{"journalctl", "-k", "-b", "--no-pager"}},
		{"disks.txt", []string{"lsblk", "-o", "NAME,SIZE,TYPE,FSTYPE,LABEL,MOUNTPOINTS,MODEL,SERIAL,ROTA,TRAN"}},
		{"raid.txt", []string{"cat", "/proc/mdstat"}},
		{"lvm.txt", []string{"lvs", "-a", "-o", "+devices"}},
		{"zfs.txt", []string{"zpool", "status", "-v"}},
		{"space.txt", []string{"df", "-hT"}},
		{"network.txt", []string{"ip", "addr"}},
		{"routes.txt", []string{"ip", "route"}},
		{"services.txt", []string{"systemctl", "list-units", "--all", "--no-pager"}},
		{"packages.txt", []string{"dpkg", "-l"}},
		{"pci.txt", []string{"lspci", "-nnk"}},
		{"containers.txt", []string{"docker", "ps", "-a"}},
		{"system.txt", []string{"uname", "-a"}},
	} {
		out, err := runOpt(cmdOpt{Timeout: time.Minute}, x.cmd[0], x.cmd[1:]...)
		if err != nil {
			out += "\n" + err.Error() + "\n"
		}
		if err := put(x.name, out); err != nil {
			return err
		}
	}
	ds, _ := listDisks()
	for _, d := range ds {
		out, _ := runOpt(cmdOpt{Timeout: 30 * time.Second}, "smartctl", "-n", "standby", "-x", d.Path)
		if err := put("smart-"+d.Name+".txt", out); err != nil {
			return err
		}
	}
	b, _ := json.MarshalIndent(recentEvents(2000), "", " ")
	if err := put("events.json", string(b)); err != nil {
		return err
	}
	if err := put("version.txt", "NAS "+version+"\n"); err != nil {
		return err
	}
	return errors.Join(t.Close(), z.Close())
}

// ---- commands in a container ----

func containerExec(id, cmd string) (string, error) {
	if !reCID.MatchString(id) {
		return "", errors.New("容器編號不正確")
	}
	if strings.TrimSpace(cmd) == "" {
		return "", errors.New("請輸入指令")
	}
	var b strings.Builder
	var mu sync.Mutex
	_, err := runOpt(cmdOpt{Timeout: 2 * time.Minute, Log: func(s string) {
		mu.Lock()
		defer mu.Unlock()
		if b.Len() < 1<<20 {
			b.WriteString(s)
		}
	}}, "docker", "exec", id, "sh", "-c", cmd)
	mu.Lock()
	defer mu.Unlock()
	if err != nil && b.Len() > 0 {
		return b.String() + "\n（指令沒有成功結束）", nil // its own words are enough
	}
	return b.String(), err
}
