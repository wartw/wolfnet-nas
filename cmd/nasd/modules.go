package main

import (
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

/*
Modules

Parts of the NAS that not everybody needs are modules: without one its icon is
gone, its services do not run and its addresses answer with an error. All but
the virtual machines are in the installation already, so adding one works
without the internet. Removing one stops it and leaves its settings and data,
unless the person asks to delete them too.

An update must not take anything away: a module that the settings show in use
counts as added the first time this version runs.
*/

const modulesSince = "0.7.11" // older versions expect Docker and libvirt to run

type Module struct {
	On  bool     `json:"on"`
	Was []string `json:"was,omitempty"` // what ran when it was removed
}

var modIDs = []string{"s3", "san", "vms", "docker", "fns", "tail"}

var modNames = map[string]string{"s3": "S3 伺服器", "san": "區塊儲存", "vms": "虛擬機", "docker": "Docker 容器", "fns": "無伺服器", "tail": "Tailscale"}

var (
	modMu     sync.Mutex // one module at a time
	dockerDir = "/var/lib/docker"
)

// has tells whether a module is there. What has not been decided yet is.
func (s *State) has(id string) bool {
	m, ok := s.Modules[id]
	return !ok || m.On
}

// inUse looks for anything that belongs to a module in the settings of a
// version that did not know modules.
func (s *State) inUse(id string) bool {
	switch id {
	case "s3":
		return s.S3.Enabled || s.S3.Share != "" || len(s.S3.Keys) > 0
	case "san":
		return s.SAN.Enabled || s.SAN.IQN != "" || len(s.SAN.LUNs)+len(s.SAN.Hosts) > 0
	case "vms":
		return len(s.VMs) > 0 || vmReady()
	case "docker":
		if len(s.Apps) > 0 {
			return true
		}
		for _, d := range []string{"containers", "volumes"} { // also what was made without the NAS
			es, _ := os.ReadDir(filepath.Join(dockerDir, d))
			if slices.ContainsFunc(es, func(e os.DirEntry) bool { return e.IsDir() }) {
				return true
			}
		}
		return false
	case "fns":
		return len(s.Fns) > 0
	case "tail":
		return s.Tail.On || s.Tail.Joined || s.Tail.Server != ""
	}
	return false
}

// revived: a module that was removed here can run again after the NAS went
// back to an older version for a while.
func (s *State) revived(id string) bool {
	switch id {
	case "s3":
		return s.S3.Enabled
	case "san":
		return s.SAN.Enabled
	case "vms":
		return slices.ContainsFunc(slices.Collect(maps.Values(domStates())), func(x string) bool { return x != "off" })
	case "docker":
		return len(s.Apps) > 0
	case "fns":
		return slices.ContainsFunc(s.Fns, func(f Fn) bool { return f.On })
	case "tail":
		return s.Tail.On
	}
	return false
}

// decide fills in what is not known, and tells whether anything changed.
func (s *State) decide(used, again func(string) bool) bool {
	changed := false
	if s.Modules == nil {
		s.Modules = map[string]Module{}
	}
	for _, id := range modIDs {
		m, ok := s.Modules[id]
		if on := !ok && used(id) || !m.On && ok && again(id); on || !ok {
			s.Modules[id] = Module{On: on}
			changed = true
		}
	}
	return changed
}

// findModules runs before anything else is started.
func findModules() {
	s := view()
	if !s.decide(s.inUse, s.revived) {
		return
	}
	if err := update(func(x *State) error { x.Modules = s.Modules; return nil }); err != nil {
		log.Print("模組：", err)
	}
}

// restModules switches off the services of the system that belong to modules
// that are not there. It waits until an update has succeeded, because the
// version before needs them.
func restModules() {
	for end := time.Now().Add(time.Hour); time.Now().Before(end); time.Sleep(5 * time.Second) {
		if _, err := os.Stat(updDir + "/old"); err != nil {
			break
		}
	}
	modMu.Lock()
	defer modMu.Unlock()
	s := view()
	if s.has("docker") {
		wakeDocker()
	} else {
		restDocker()
	}
	if vmReady() {
		if s.has("vms") {
			run("systemctl", "enable", "--now", "libvirtd")
		} else {
			restVMs()
		}
	}
}

var (
	dockerUnits = []string{"docker.socket", "docker.service"}
	vmUnits     = []string{"libvirt-guests.service", "libvirtd.service", "libvirtd.socket", "libvirtd-ro.socket", "libvirtd-admin.socket"}
)

func wakeDocker() error {
	if unitActive("docker") {
		return nil
	}
	if _, err := run("systemctl", append([]string{"enable", "--now"}, dockerUnits...)...); err != nil {
		return fmt.Errorf("Docker 沒有啟動：%w", err)
	}
	return nil
}

func restDocker() {
	run("systemctl", append([]string{"disable", "--now"}, dockerUnits...)...)
	run("systemctl", "stop", "containerd") // nothing else uses it; Docker starts it again
}

func restVMs() {
	if out, err := virsh("net-list", "--name"); err == nil {
		for _, n := range strings.Fields(out) {
			virsh("net-destroy", n)
		}
	}
	run("systemctl", append([]string{"disable", "--now"}, vmUnits...)...)
}

// wakeForOlder is for going back to a version that knows no modules.
func wakeForOlder(to string) {
	if to != "" && !newer(modulesSince, to) {
		return
	}
	wakeDocker()
	if vmReady() {
		run("systemctl", "enable", "--now", "libvirtd", "libvirt-guests")
	}
}

// ---- addresses ----

// moduleOf tells which module an address belongs to. The store itself and the
// installation of an app work without Docker, which is then added on the way.
func moduleOf(method, p string) string {
	first, rest, _ := strings.Cut(strings.TrimPrefix(p, "/api/"), "/")
	switch first {
	case "s3", "san", "vms", "fns":
		return first
	case "isos":
		return "vms"
	case "pci": // the list is also for the graphics cards that apps use
		if method != "GET" {
			return "vms"
		}
	case "tailscale":
		return "tail"
	case "containers", "images":
		return "docker"
	case "apps":
		if rest != "" || method != "GET" && method != "POST" {
			return "docker"
		}
	}
	return ""
}

func (s *State) refuse(method, p string) error {
	if id := moduleOf(method, p); id != "" && !s.has(id) {
		return errors.New("還沒有安裝「" + modNames[id] + "」，請先到「應用商店」安裝")
	}
	return nil
}

// hint is added to errors about things that only show with their module.
func (s *State) hint(id string) string {
	if s.has(id) {
		return ""
	}
	return "。它是解除安裝「" + modNames[id] + "」時保留下來的，請先到「應用商店」重新安裝"
}

// ---- adding ----

func setModule(id string, m Module) error {
	return update(func(s *State) error {
		if s.Modules == nil {
			s.Modules = map[string]Module{}
		}
		s.Modules[id] = m
		return nil
	})
}

func addModule(id, by string, pin bool) (*Job, error) {
	if modNames[id] == "" {
		return nil, errors.New("沒有這個模組")
	}
	if s := view(); s.has(id) {
		return nil, errors.New("已經安裝了")
	}
	if id == "tail" && tailForeign() {
		return nil, errTailForeign
	}
	return startOnce(modJob(id), func(log func(string)) error {
		if err := turnOn(id, log); err != nil {
			return err
		}
		if pin {
			return pinIcon(by, id)
		}
		return nil
	}), nil
}

func modJob(id string) string { return "安裝 " + modNames[id] }

// turnOn adds a module and starts what ran when it was removed. When a part
// of that does not start, the module is there all the same, with its page to
// put things right.
func turnOn(id string, log func(string)) error {
	modMu.Lock()
	defer modMu.Unlock()
	s := view()
	if s.has(id) {
		return nil
	}
	was := s.Modules[id].Was
	switch id {
	case "docker":
		log("啟動 Docker\n")
		if err := wakeDocker(); err != nil {
			return err
		}
	case "vms":
		if err := prepareVMs(log); err != nil {
			return err
		}
	}
	if err := setModule(id, Module{On: true}); err != nil {
		return err
	}
	later := func(err error) {
		if err != nil {
			log(err.Error() + "\n")
			eventIn(catApp, "warn", "「"+modNames[id]+"」已安裝，但沒有接回原本的設定："+err.Error())
		}
	}
	if len(was) > 0 {
		log("接回原本的設定\n")
		switch id {
		case "s3":
			c := s.S3
			c.Enabled = true
			later(saveS3(c))
		case "san":
			c := s.SAN
			c.Enabled = true
			later(saveSAN(c))
		case "tail":
			c := s.Tail
			c.On = true
			later(saveTail(c))
		case "fns":
			for _, f := range was {
				if s.fn(f) != nil {
					later(powerFn(f, true))
				}
			}
		}
	}
	if id == "s3" || id == "fns" || id == "tail" {
		applyFirewall()
	}
	return nil
}

// online tells early that a download cannot work, in plain words.
func online(url string) error {
	c := http.Client{Timeout: 15 * time.Second}
	r, err := c.Head(url)
	if err != nil {
		return errors.New("NAS 現在連不上網路，這一項要從網路下載。請檢查網路後再試一次")
	}
	r.Body.Close()
	return nil
}

// ---- removing ----

// Removal tells what removing something would do, before it is done.
type Removal struct {
	Block string `json:"block"` // why it cannot be removed now
	Warn  string `json:"warn"`
	Data  string `json:"data"`  // what stays, or goes when asked for
	Keeps string `json:"keeps"` // what stays in any case
}

func removal(id, client string) (r Removal) {
	s := view()
	switch id {
	case "s3":
		r.Data, r.Keeps = "金鑰和設定", "儲存桶裡的檔案都在共享資料夾裡，不會刪除。"
		for _, f := range s.Fns {
			if len(f.Buckets) > 0 {
				r.Block = "函式「" + f.Name + "」要用到 S3 伺服器，請先移除它的儲存桶設定。"
			}
		}
		if s.S3.Enabled && len(s.S3.Keys) > 0 {
			r.Warn = fmt.Sprintf("使用這 %d 組金鑰的程式和備份會立刻無法連線。", len(s.S3.Keys))
		}
	case "san":
		r.Data = "所有 LUN 和裡面的資料"
		n := 0
		for _, c := range sanSessions(s) {
			if c > 0 {
				n++
			}
		}
		if n > 0 {
			r.Warn = fmt.Sprintf("有 %d 台主機正在連線，磁碟會立刻中斷，可能損壞裡面的資料。請先在主機上卸載。", n)
		}
	case "vms":
		r.Data, r.Keeps = "所有虛擬機、磁碟、快照和安裝光碟", "下載過的元件（約 500 MB）會留著，重新安裝不用再下載。"
		n := 0
		for _, x := range domStates() {
			if x != "off" {
				n++
			}
		}
		if n > 0 {
			r.Warn = fmt.Sprintf("有 %d 台虛擬機正在執行，會先正常關機。", n)
		}
	case "docker":
		r.Data = "自己建立的容器、磁碟區和下載的映像檔"
		if len(s.Apps) > 0 {
			l := []string{}
			for _, a := range s.Apps {
				l = append(l, appName(a.ID))
			}
			r.Block = strings.Join(l, "、") + " 要用到 Docker 容器，請先解除安裝這些應用。"
		} else if ps, err := dockerPS(); err == nil {
			n := 0
			for _, p := range ps {
				if p["state"] == "running" {
					n++
				}
			}
			if n > 0 {
				r.Warn = fmt.Sprintf("有 %d 個容器正在執行，會停止。", n)
			}
		}
	case "fns":
		r.Data = "所有函式、KV 和 D1 資料庫"
		if n := len(runningFns(s)); n > 0 {
			r.Warn = fmt.Sprintf("有 %d 個函式正在執行，它們的網址會立刻無法使用。", n)
		}
	case "tail":
		r.Data = "這台 NAS 在 Tailscale 的登入資料"
		if ip, err := netip.ParseAddr(client); err == nil && isTail(ip) {
			r.Warn = "你現在就是經由 Tailscale 連線，解除安裝後會立刻斷線，要回到家裡才能再打開。"
		} else if s.Tail.On {
			r.Warn = "在外面就不能再用 Tailscale 連回這台 NAS。"
		}
	default:
		r.Data, r.Keeps = "設定和資料", "共享資料夾裡的檔案不會刪除。"
	}
	return r
}

func runningFns(s State) (l []string) {
	for _, f := range s.Fns {
		if f.On {
			l = append(l, f.ID)
		}
	}
	return l
}

func dropModule(id, client string, wipe bool) (*Job, error) {
	if modNames[id] == "" {
		return nil, errors.New("沒有這個模組")
	}
	if s := view(); !s.has(id) {
		return nil, errors.New("還沒有安裝")
	}
	if b := removal(id, client).Block; b != "" {
		return nil, errors.New(b)
	}
	if runningJob(modJob(id)) != nil {
		return nil, errors.New("正在安裝，請等它完成")
	}
	return startOnce("解除安裝 "+modNames[id], func(log func(string)) error {
		modMu.Lock()
		defer modMu.Unlock()
		if wipe {
			if err := wipeModule(id, log); err != nil {
				return err
			}
		}
		was, err := turnOff(id, log)
		if err != nil {
			return err
		}
		if err := setModule(id, Module{Was: was}); err != nil {
			return err
		}
		if id == "s3" || id == "fns" || id == "tail" {
			applyFirewall()
		}
		return unpinIcon(id)
	}), nil
}

// turnOff stops a module and tells what ran.
func turnOff(id string, log func(string)) (was []string, err error) {
	s := view()
	switch id {
	case "s3":
		if s.S3.Enabled {
			return []string{"on"}, saveS3(S3Conf{})
		}
	case "san":
		if s.SAN.Enabled {
			c := s.SAN
			c.Enabled = false
			return []string{"on"}, saveSAN(c)
		}
	case "tail":
		if s.Tail.On {
			c := s.Tail
			c.On = false
			return []string{"on"}, saveTail(c)
		}
	case "fns":
		was = runningFns(s)
		for _, f := range was {
			if err := powerFn(f, false); err != nil {
				return nil, err
			}
		}
	case "vms":
		log("關閉執行中的虛擬機\n")
		if err := shutVMs(3 * time.Minute); err != nil {
			return nil, err
		}
		restVMs()
	case "docker":
		log("停止 Docker\n")
		restDocker()
	}
	return was, nil
}

// shutVMs asks all machines to shut down and never pulls the plug.
func shutVMs(wait time.Duration) error {
	on := func() (l []string) {
		for id, x := range domStates() {
			if x != "off" {
				l = append(l, id)
			}
		}
		return l
	}
	s := view()
	for _, id := range on() {
		if v := s.vm(id); v != nil {
			virsh("resume", v.dom())
			virsh("shutdown", v.dom())
		}
	}
	for end := time.Now().Add(wait); len(on()) > 0; time.Sleep(2 * time.Second) {
		if time.Now().After(end) {
			l := []string{}
			for _, id := range on() {
				if v := s.vm(id); v != nil {
					l = append(l, "「"+v.Name+"」")
				}
			}
			return errors.New(strings.Join(l, "、") + " 沒有自己關機，所以沒有解除安裝。請先到「虛擬機」把它關掉")
		}
	}
	return nil
}

// wipeModule deletes the settings and the data. It goes the same way as
// deleting them one by one on the page, so the same checks hold.
func wipeModule(id string, log func(string)) error {
	s := view()
	switch id {
	case "s3":
		if err := saveS3(S3Conf{}); err != nil {
			return err
		}
		os.RemoveAll(filepath.Join(stateDir, "s3iam"))
		os.Remove(filepath.Join(stateDir, "s3.env"))
		return update(func(s *State) error { s.S3 = S3Conf{Port: 7070, Region: "us-east-1"}; return nil })
	case "san":
		for _, h := range s.SAN.Hosts {
			if err := deleteHost(h.ID); err != nil {
				return err
			}
		}
		for _, l := range s.SAN.LUNs {
			log("刪除 LUN " + l.Name + "\n")
			if err := deleteLUN(l.Name); err != nil {
				return err
			}
		}
		c := view().SAN
		c.Enabled = false
		if err := saveSAN(c); err != nil {
			return err
		}
		return update(func(s *State) error { s.SAN = SAN{}; return nil })
	case "vms":
		if err := shutVMs(3 * time.Minute); err != nil {
			return err
		}
		for _, v := range s.VMs {
			log("刪除虛擬機 " + v.Name + "\n")
			if err := deleteVM(v.ID); err != nil {
				return err
			}
		}
		for _, i := range listISOs() {
			if err := deleteISO(i.Volume, i.Name); err != nil {
				return err
			}
		}
	case "docker":
		if out, err := run("docker", "ps", "-aq"); err == nil && strings.TrimSpace(out) != "" {
			if _, err := run("docker", append([]string{"rm", "-f"}, strings.Fields(out)...)...); err != nil {
				return err
			}
		}
		log("刪除映像檔和磁碟區\n")
		_, err := runOpt(cmdOpt{Timeout: 30 * time.Minute}, "docker", "system", "prune", "-a", "-f", "--volumes")
		if err != nil {
			return err
		}
		if out, err := run("docker", "volume", "ls", "-q"); err == nil && strings.TrimSpace(out) != "" {
			_, err = run("docker", append([]string{"volume", "rm"}, strings.Fields(out)...)...)
			return err
		}
	case "fns":
		for _, f := range s.Fns {
			log("刪除函式 " + f.Name + "\n")
			if err := deleteFn(f.ID); err != nil {
				return err
			}
		}
	case "tail":
		return tailLogout()
	}
	return nil
}

// ---- the store ----

type StoreItem struct {
	AppInfo
	Module bool     `json:"module"`
	Kept   string   `json:"kept,omitempty"` // data of an earlier installation: its volume, or "yes"
	Need   []string `json:"need,omitempty"` // shared folders that it asks for
	MB     int      `json:"mb,omitempty"`   // to download
	Local  bool     `json:"local"`          // is on the NAS already
	Job    *Job     `json:"job,omitempty"`
}

func appName(id string) string {
	b, err := appFS.ReadFile("apps/" + id + ".yml")
	if err != nil {
		return id
	}
	return parseApp(id, string(b)).Name
}

func storeItems() []StoreItem {
	s := view()
	out := []StoreItem{}
	job := func(names ...string) *Job {
		for _, n := range names {
			if j := runningJob(n); j != nil {
				l := strings.Split(strings.TrimSpace(j.Log), "\n")
				j.Log = l[len(l)-1]
				return j
			}
		}
		return nil
	}
	for _, id := range modIDs {
		i := StoreItem{AppInfo: AppInfo{ID: id, Name: modNames[id], Installed: s.has(id)}, Module: true, Local: id != "vms" || vmReady(), Job: job(modJob(id), "解除安裝 "+modNames[id])}
		if !i.Local {
			i.MB = 500
		}
		if !i.Installed && id != "docker" && s.inUse(id) && (id != "vms" || len(s.VMs) > 0) {
			i.Kept = "yes"
		}
		i.Running = i.Installed && modRunning(s, id)
		out = append(out, i)
	}
	for _, a := range listApps() {
		i := StoreItem{AppInfo: a, Job: job("安裝 "+a.ID, "移除 "+a.ID, "更新 "+a.ID, "啟動 "+a.ID, "停止 "+a.ID)}
		if b, err := appFS.ReadFile("apps/" + a.ID + ".yml"); err == nil {
			i.Need = appShares(string(b))
		}
		if !a.Installed {
			for _, v := range s.Volumes {
				if _, err := os.Stat(appDir(App{ID: a.ID, Volume: v.Name}) + "/compose.yml"); err == nil {
					i.Kept = v.Name
				}
			}
		}
		out = append(out, i)
	}
	return out
}

func modRunning(s State, id string) bool {
	switch id {
	case "s3":
		return s.S3.Enabled
	case "san":
		return s.SAN.Enabled
	case "tail":
		return s.Tail.On
	case "docker":
		return unitActive("docker")
	}
	return true
}

// oldSecret finds the password that an app got when it was installed before.
// Its database, which was kept, still wants it.
func oldSecret(template, old string) string {
	for _, l := range strings.Split(template, "\n") {
		at := strings.Index(l, "{{secret}}")
		if at < 0 {
			continue
		}
		head := l[:at]
		if i := strings.LastIndexAny(head, " {,"); i >= 0 { // from the start of the last word
			if j := strings.LastIndexAny(strings.TrimRight(head[:i], " :"), " {,"); strings.HasSuffix(head[:i], ":") && j >= 0 {
				i = j
			}
			head = head[i+1:]
		}
		if m := regexp.MustCompile(regexp.QuoteMeta(head) + `([A-Za-z0-9]{8,64})\b`).FindStringSubmatch(old); m != nil {
			return m[1]
		}
	}
	return ""
}

func dropApp(id string, wipe bool) (*Job, error) {
	a, err := appByID(id)
	if err != nil {
		return nil, err
	}
	if runningJob("安裝 "+id) != nil {
		return nil, errors.New("正在安裝，請等它完成")
	}
	return startOnce("移除 "+id, func(log func(string)) error {
		if err := compose(a, log, "down"); err != nil {
			return err
		}
		if err := update(func(s *State) error {
			s.Apps = slices.DeleteFunc(s.Apps, func(x App) bool { return x.ID == id })
			return nil
		}); err != nil {
			return err
		}
		if err := unpinIcon(id); err != nil {
			return err
		}
		if d := appDir(a); wipe && isMounted("/"+a.Volume) && path.Base(path.Dir(d)) == ".apps" {
			log("刪除資料\n")
			return os.RemoveAll(d)
		}
		return nil
	}), nil
}
