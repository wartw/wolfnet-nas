package main

import (
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

/*
Updates

Every hour the NAS asks for new versions. Security fixes from Ubuntu are always
installed; people can only choose about ordinary updates, the bundled tools and
apps. Each replaced part is checked afterwards, and tools and apps go back to
the old version when the new one does not run.
*/

type UpdateConf struct {
	NoSystem  bool `json:"noSystem"`
	NoTools   bool `json:"noTools"`
	NoApps    bool `json:"noApps"`
	NoReboot  bool `json:"noReboot"`  // do not restart for a new kernel
	NoRelease bool `json:"noRelease"` // no upgrade to a new Ubuntu release
	NoSelf    bool `json:"noSelf"`    // the NAS software waits for a person
	// Where new versions of the NAS software are. Only signed ones count.
	Source string `json:"source"`
	Hour   int    `json:"hour"` // when a restart may happen; 0 means 4
	Day    int    `json:"day"`  // 0 = any day, 1 = Monday to 7 = Sunday
	// Versions that failed here and were rolled back, so they are not tried again.
	Bad map[string]string `json:"bad"`
}

func (c UpdateConf) rebootHour() int {
	if c.Hour == 0 {
		return 4
	}
	return c.Hour
}

// rebootNow tells if a needed restart may happen at this time (time zone of the NAS).
func (c UpdateConf) rebootNow(now time.Time, up time.Duration) bool {
	day := (int(now.Weekday())+6)%7 + 1
	return !c.NoReboot && now.Hour() == c.rebootHour() && (c.Day == 0 || c.Day == day) && up > time.Hour
}

type UpdateItem struct {
	Name string    `json:"name"`
	From string    `json:"from"`
	To   string    `json:"to"`
	CVE  []string  `json:"cve,omitempty"`
	Time time.Time `json:"time"`
	Err  string    `json:"error,omitempty"`
	Told bool      `json:"told,omitempty"` // the log has it already; see fallback
}

// OpenCVE groups critical flaws by package; the kernel alone can have dozens.
type OpenCVE struct {
	Pkg string   `json:"pkg"`
	IDs []string `json:"ids"`
}

type UpdateStatus struct {
	Checked  time.Time    `json:"checked"`
	Error    string       `json:"error"`
	Waiting  []string     `json:"waiting"`   // found, not installed because of the settings
	Open     []OpenCVE    `json:"open"`      // critical, no fix published yet
	OpenAt   time.Time    `json:"openAt"`    // when that list was last found to be the newest
	OpenPub  time.Time    `json:"openPub"`   // when Ubuntu published it
	OpenFor  string       `json:"openFor"`   // the Ubuntu release it is about
	OpenPkgs string       `json:"openPkgs"`  // the packages it was made for, see pkgKey
	OpenTag  string       `json:"openTag"`   // the version of Ubuntu's file
	OpenErr  string       `json:"openError"` // why the newest lookup failed
	OpenTry  time.Time    `json:"openTry"`
	Reboot   bool         `json:"reboot"`
	History  []UpdateItem `json:"history"`
	Tools    []UpdateItem `json:"tools"`
	Running  bool         `json:"running"`
	Release  ReleaseState `json:"release"`
	Next     *NextSelf    `json:"next,omitempty"` // the newest NAS software, not installed
	Room     RoomState    `json:"room"`           // for the next kernel
}

var updates = struct {
	sync.Mutex
	st   UpdateStatus
	busy chan struct{}
}{busy: make(chan struct{}, 1)}

func updateFile() string { return filepath.Join(stateDir, "updates.json") }

func updateStatus() UpdateStatus {
	updates.Lock()
	defer updates.Unlock()
	s := updates.st
	s.History = slices.Clone(s.History)
	if s.Next != nil {
		s.Next = &NextSelf{Version: s.Next.Version} // see news for the notes
	}
	s.Running = len(updates.busy) > 0
	_, err := os.Stat("/run/reboot-required")
	s.Reboot = err == nil
	return s
}

func setUpdates(fn func(*UpdateStatus)) {
	updates.Lock()
	defer updates.Unlock()
	fn(&updates.st)
	if n := len(updates.st.History); n > 300 {
		updates.st.History = updates.st.History[n-300:]
	}
	b, _ := json.Marshal(updates.st)
	writeFile(updateFile(), string(b), 0o600)
}

func record(i UpdateItem) {
	i.Time = time.Now()
	setUpdates(func(s *UpdateStatus) { s.History = append(s.History, i) })
	switch {
	case i.Err != "":
		event("warn", fmt.Sprintf("更新 %s 到 %s 失敗，維持舊版：%s", i.Name, i.To, i.Err))
	case len(i.CVE) > 0:
		event("info", fmt.Sprintf("已更新 %s 到 %s，修補 %s", i.Name, i.To, strings.Join(i.CVE, "、")))
	default:
		event("info", fmt.Sprintf("已更新 %s 到 %s", i.Name, i.To))
	}
}

// Image registries limit anonymous requests. After a refusal the hourly rounds
// leave the apps out until this time. Only the holder of updates.busy sets it.
var appsFrom time.Time

func tooMany(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "toomanyrequests") || strings.Contains(s, "too many requests") || strings.Contains(s, "pull rate limit")
}

// loadUpdates comes before anything is recorded. Otherwise the result of the
// update that just ended could get lost, or replace the whole history.
func loadUpdates() {
	if b, err := os.ReadFile(updateFile()); err == nil {
		updates.Lock()
		json.Unmarshal(b, &updates.st)
		updates.Unlock()
	}
}

func updateLoop() {
	// An upgrade of Ubuntu may have ended while nasd was not there.
	for range 3 {
		time.Sleep(time.Minute)
		followRelease()
	}
	for {
		for updateStatus().Release.From != "" { // nothing else is installed meanwhile
			time.Sleep(time.Minute)
			followRelease()
		}
		if err := checkUpdates(time.Now().After(appsFrom), func(string) {}); err != nil {
			alert("update", err.Error(), "warn", "檢查更新時發生錯誤："+err.Error())
		} else {
			wasAlerted("update")
		}
		go listCVEs(false) // only information: nothing waits for it
		if err := selfRound(func(string) {}, false); err != nil {
			alert("selfupdate", err.Error(), "warn", err.Error())
		} else {
			wasAlerted("selfupdate")
		}
		if err := checkRelease(); err != nil {
			alert("release", err.Error(), "info", "查不到 Ubuntu 的新版本："+err.Error())
		} else {
			wasAlerted("release")
		}
		for end := time.Now().Add(time.Hour); time.Now().Before(end); time.Sleep(time.Minute) {
			c := view().Updates
			followRelease()
			if updateStatus().Release.From != "" {
				continue
			}
			if releaseDue(c, time.Now(), sinceBoot()) && !updateStatus().Reboot {
				if err := startRelease(); err != nil {
					event("warn", "Ubuntu 大版本這次沒有自動升級。"+err.Error())
					time.Sleep(time.Hour)
				}
				continue
			}
			if c.rebootNow(time.Now(), sinceBoot()) && updateStatus().Reboot {
				if len(updates.busy) == 0 && !jobsRunning() {
					event("warn", "為了讓系統核心的安全更新生效，現在重新開機")
					run("systemctl", "reboot")
				}
			}
		}
	}
}

// selfRound looks for a new version of the NAS software and notes one that waits.
func selfRound(log func(string), force bool) error {
	w, err := checkSelf(view().Updates, log, force)
	if err == nil && w != "" {
		setUpdates(func(s *UpdateStatus) { s.Waiting = append(s.Waiting, w) })
	}
	return err
}

func jobsRunning() bool {
	return slices.ContainsFunc(listJobs(), func(j Job) bool { return j.State == "running" })
}

func checkUpdates(apps bool, log func(string)) error {
	select {
	case updates.busy <- struct{}{}:
	default:
		return errors.New("正在檢查更新")
	}
	defer func() { <-updates.busy }()
	if updateStatus().Release.From != "" {
		return errors.New("正在升級 Ubuntu 大版本")
	}
	c := view().Updates
	waiting := []string{}
	var errs []error
	w, e := updateSystem(c, log)
	waiting = append(waiting, w...)
	if e != nil {
		errs = append(errs, fmt.Errorf("系統套件：%w", e))
	}
	for _, t := range tools {
		w, err := t.update(c, log)
		if w != "" {
			waiting = append(waiting, w)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s：%w", t.Name, err))
		}
	}
	if apps && !c.NoApps {
		for _, a := range view().Apps {
			err := updateApp(a, log)
			if err != nil && tooMany(err.Error()) {
				appsFrom = time.Now().Add(6 * time.Hour)
				log("映像檔的伺服器暫時限制下載次數，6 小時後再檢查應用程式\n")
				break
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("應用程式 %s：%w", a.ID, err))
			}
		}
	}
	err := errors.Join(errs...)
	setUpdates(func(s *UpdateStatus) {
		s.Checked, s.Waiting, s.Error = time.Now(), waiting, ""
		if err != nil {
			s.Error = err.Error()
		}
	})
	return err
}

// ---- Ubuntu packages ----

type aptPkg struct {
	Name, From, To string
	Security       bool
}

var reInst = regexp.MustCompile(`(?m)^Inst (\S+) \[([^\]]+)\] \((\S+) ([^)]*)\)`)

func parseApt(out string) []aptPkg {
	var l []aptPkg
	for _, m := range reInst.FindAllStringSubmatch(out, -1) {
		l = append(l, aptPkg{m[1], m[2], m[3], strings.Contains(m[4], "-security")})
	}
	return l
}

var aptOpts = []string{"-y", "-q", "-o", "DPkg::Lock::Timeout=600", "-o", "Dpkg::Options::=--force-confdef", "-o", "Dpkg::Options::=--force-confold"}

func updateSystem(c UpdateConf, log func(string)) ([]string, error) {
	ownKernels()
	aptHeal(log)
	tidyKernels(log)
	listRoom()
	if _, err := runOpt(cmdOpt{Timeout: 20 * time.Minute, Log: log}, "apt-get", "update", "-q", "-o", "DPkg::Lock::Timeout=600", "-o", "APT::Update::Error-Mode=any"); err != nil {
		if len(updateStatus().Room.Held) == 0 { // otherwise that is still the state
			checkRoom(nil, "")
		}
		return nil, err
	}
	if err := fixPkgs(log); err != nil {
		log(err.Error() + "\n")
	}
	out, err := run("apt-get", "-s", "--with-new-pkgs", "upgrade")
	if err != nil {
		return nil, err
	}
	var do []aptPkg
	wait := []string{}
	for _, p := range parseApt(out) {
		if p.Security || !c.NoSystem {
			do = append(do, p)
		} else {
			wait = append(wait, p.Name+" "+p.To)
		}
	}
	var held []string
	why := ""
	if len(do) > 0 {
		names := []string{}
		for _, p := range do {
			names = append(names, p.Name)
		}
		held, why, err = installParts(names, log)
		if why != "" {
			log("空間不足，先不安裝 " + strings.Join(held, "、") + "。" + why + "\n")
		}
		for _, p := range do {
			if slices.Contains(held, p.Name) {
				continue
			}
			v, _ := run("dpkg-query", "-W", "-f", "${Version}", p.Name)
			if v == p.To {
				record(UpdateItem{Name: p.Name, From: p.From, To: p.To, CVE: changelogCVEs(p.Name, p.From)})
			} else if err != nil {
				record(UpdateItem{Name: p.Name, From: p.From, To: p.To, Err: "安裝沒有完成"})
			}
		}
	}
	if e := kernelExtras(log); err == nil {
		err = e
	}
	checkInitrds(log)
	if err == nil {
		run("apt-get", "clean") // the files of installed packages would pile up
	}
	checkRoom(held, why)
	return wait, err
}

// aptRun works outside nasd's own service, so that restarting nasd cannot
// interrupt a package in the middle of its installation.
func aptRun(log func(string), args ...string) error {
	return pkgRun(log, append(append([]string{"apt-get"}, aptOpts...), args...)...)
}

func pkgRun(log func(string), args ...string) error {
	a := []string{"--quiet", "--wait", "--collect", "--pipe", "--unit=nas-apt-" + randHex(3), "--setenv=DEBIAN_FRONTEND=noninteractive", "--setenv=NEEDRESTART_MODE=a", "--setenv=LC_ALL=C.UTF-8"}
	for _, k := range []string{"http_proxy", "https_proxy"} {
		if v := os.Getenv(k); v != "" {
			a = append(a, "--setenv="+k+"="+v)
		}
	}
	_, err := runOpt(cmdOpt{Timeout: 3 * time.Hour, Log: log}, "systemd-run", append(a, args...)...)
	return err
}

// aptBroken tells whether an earlier installation was cut off, for example by
// a power cut. apt refuses all work until that is finished.
func aptBroken() bool {
	fs, _ := filepath.Glob("/var/lib/dpkg/updates/[0-9]*")
	out, err := run("dpkg", "--audit")
	return len(fs) > 0 || err != nil || strings.TrimSpace(out) != ""
}

// aptHeal finishes such an installation. When it cannot, the apt call that
// follows reports why, so errors only go to the log. If another apt is at
// work, dpkg finds its lock taken and changes nothing.
func aptHeal(log func(string)) {
	if !aptBroken() {
		return
	}
	log("上次的套件安裝被中斷，先把它完成\n")
	// Finished without room, a kernel gets an initrd that was cut off, and the
	// machine does not start with it. Then the kernel goes, and it comes again
	// once there is room.
	if short := healRoom(log); len(short) > 0 {
		if k := cutKernel(); k != nil {
			log("空間不足，先移除裝到一半的核心 " + k.Rel + "\n")
			if err := pkgRun(log, append([]string{"dpkg", "--purge"}, k.Pkgs...)...); err != nil {
				log(err.Error() + "\n")
			} else {
				ks, _ := listKernels()
				event("warn", "核心 "+k.Rel+" 因為空間不足裝到一半，已先移除，其他更新照常安裝。"+lackText(short, ks))
			}
		}
	}
	if err := pkgRun(log, "dpkg", "--force-confdef", "--force-confold", "--configure", "-a"); err != nil {
		log(err.Error() + "\n")
	}
	if err := aptRun(log, "-f", "install"); err != nil {
		log(err.Error() + "\n")
	}
	checkInitrds(log)
}

// kernelExtras makes sure the next kernel also has the modules for iSCSI,
// Fibre Channel and RAID, which small server images leave out. Since 7.0 they
// are in linux-modules, and there is no package with this name any more.
func kernelExtras(log func(string)) error {
	ks, err := listKernels()
	if err != nil {
		return err
	}
	for i, k := range ks {
		if k.Rel != runningName() && i != len(ks)-1 {
			continue // an old one, which goes some day
		}
		pkg := extraPkg + k.Rel
		if s, _ := run("dpkg-query", "-W", "-f", "${db:Status-Abbrev}", pkg); strings.HasPrefix(s, "ii") {
			continue
		}
		if !hasCandidate(pkg) {
			continue
		}
		ns, err := pkgNeed([]simPkg{{Name: pkg}}, k.Files)
		if err != nil {
			return err
		}
		if short := makeRoom(ks, append(ns, initrdNeed(ks, 1, true)...), false, log); len(short) > 0 {
			return errors.New("空間不足，沒有安裝 " + pkg + "。" + lackText(short, ks))
		}
		if err := aptRun(log, "install", pkg); err != nil {
			return err
		}
	}
	return nil
}

var reCVE = regexp.MustCompile(`CVE-\d{4}-\d{4,}`)
var reEntry = regexp.MustCompile(`^\S+ \(([^)]+)\) `)

// changelogCVEs reads what was fixed since the version that was installed.
func changelogCVEs(pkg, since string) []string {
	pkg, _, _ = strings.Cut(pkg, ":")
	f, err := os.Open("/usr/share/doc/" + pkg + "/changelog.Debian.gz")
	if err != nil {
		return nil
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(z, 4<<20))
	return cvesSince(string(b), since)
}

func cvesSince(text, since string) []string {
	var out []string
	for i, l := range strings.Split(text, "\n") {
		if m := reEntry.FindStringSubmatch(l); m != nil {
			if m[1] == since {
				return out
			}
			continue
		}
		if i > 4000 {
			break
		}
		for _, c := range reCVE.FindAllString(l, -1) {
			if !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return nil // the old version is not in this changelog
}

func osField(k string) string {
	b, _ := os.ReadFile("/etc/os-release")
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, k+"="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

// ---- bundled tools ----

type tool struct {
	Name, Repo, Sums string
	Deb              func(v string) string
	Version          func(bin string) string
	After            func() error
}

// Changed only by tests.
var releaseBase, releaseProto = "https://github.com/", "=https"

// errFetch means that nothing is known about the version itself: try again later.
var errFetch = errors.New("下載失敗，下次檢查時會再試")

var tools = []tool{
	{"versitygw", "versity/versitygw", "checksums.txt", func(v string) string { return "versitygw_" + v + "_linux_amd64.deb" }, toolVersion, func() error {
		if view().S3.Enabled {
			return startS3()
		}
		return nil
	}},
	{"rclone", "rclone/rclone", "SHA256SUMS", func(v string) string { return "rclone-v" + v + "-linux-amd64.deb" }, toolVersion, func() error { return nil }},
	{"lego", "go-acme/lego", "lego_VER_checksums.txt", func(v string) string { return "lego_v" + v + "_linux_amd64.tar.gz" }, toolVersion, func() error { return nil }},
}

var reVer = regexp.MustCompile(`v?(\d+\.\d+\.\d+)`)

func toolVersion(bin string) string {
	arg := "--version"
	if strings.HasSuffix(bin, "rclone") || strings.HasSuffix(bin, "nasd") {
		arg = "version"
	}
	out, err := runOpt(cmdOpt{Timeout: 20 * time.Second}, bin, arg)
	if err != nil {
		return ""
	}
	if m := reVer.FindStringSubmatch(out); m != nil {
		return m[1]
	}
	return ""
}

func (t tool) latest() (string, error) {
	hc := http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := hc.Get(releaseBase + t.Repo + "/releases/latest")
	if err != nil {
		return "", err
	}
	r.Body.Close()
	m := regexp.MustCompile(`/releases/tag/v(\d+\.\d+\.\d+)$`).FindStringSubmatch(r.Header.Get("Location"))
	if m == nil {
		return "", errors.New("讀不到最新版本")
	}
	return m[1], nil
}

func newer(a, b string) bool {
	var x, y [3]int
	fmt.Sscanf(a, "%d.%d.%d", &x[0], &x[1], &x[2])
	fmt.Sscanf(b, "%d.%d.%d", &y[0], &y[1], &y[2])
	return slices.Compare(x[:], y[:]) > 0
}

// update returns a text when a new version is out but not installed.
func (t tool) update(c UpdateConf, log func(string)) (string, error) {
	bin := "/opt/nas/bin/" + t.Name
	have := t.Version(bin)
	want, err := t.latest()
	if err != nil {
		return "", err
	}
	if !newer(want, have) || c.Bad[t.Name] == want {
		return "", nil
	}
	// A new major version may need new settings.
	if strings.Split(want, ".")[0] != strings.Split(have, ".")[0] || c.NoTools {
		return t.Name + " " + want, nil
	}
	log(t.Name + " " + have + " → " + want + "\n")
	err = t.install(bin, want)
	if errors.Is(err, errFetch) {
		return t.Name + " " + want, err
	}
	if err != nil {
		update(func(s *State) error {
			if s.Updates.Bad == nil {
				s.Updates.Bad = map[string]string{}
			}
			s.Updates.Bad[t.Name] = want
			return nil
		})
		record(UpdateItem{Name: t.Name, From: have, To: want, Err: err.Error()})
		return "", nil
	}
	record(UpdateItem{Name: t.Name, From: have, To: want})
	return "", nil
}

func (t tool) install(bin, v string) error {
	d, err := os.MkdirTemp(filepath.Dir(filepath.Dir(bin)), "update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(d)
	base := releaseBase + t.Repo + "/releases/download/v" + v + "/"
	deb := t.Deb(v)
	for _, f := range []string{deb, strings.ReplaceAll(t.Sums, "VER", v)} {
		if _, err := runOpt(cmdOpt{Timeout: 30 * time.Minute}, "curl", "-fsSL", "--proto", releaseProto, "--retry", "2", "-o", d+"/"+f, base+f); err != nil {
			return fmt.Errorf("%w（%v）", errFetch, err)
		}
	}
	sums, err := os.ReadFile(d + "/" + strings.ReplaceAll(t.Sums, "VER", v))
	if err != nil {
		return err
	}
	out, err := run("sha256sum", d+"/"+deb)
	if err != nil {
		return err
	}
	if !sumListed(string(sums), strings.Fields(out)[0], deb) {
		return errors.New("下載的檔案和官方檢查碼不符")
	}
	unpack := []string{"dpkg-deb", "-x", d + "/" + deb, d + "/x"}
	if strings.HasSuffix(deb, ".tar.gz") {
		os.MkdirAll(d+"/x/usr/bin", 0o700)
		unpack = []string{"tar", "-xzf", d + "/" + deb, "-C", d + "/x/usr/bin", "--no-same-owner", t.Name}
	}
	if _, err := run(unpack[0], unpack[1:]...); err != nil {
		return err
	}
	var src string
	filepath.WalkDir(d+"/x", func(p string, e os.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && e.Name() == t.Name && strings.Contains(p, "/bin/") {
			src = p
		}
		return nil
	})
	if src == "" || t.Version(src) != v {
		return errors.New("新版程式無法執行")
	}
	if err := os.Chmod(src, 0o755); err != nil {
		return err
	}
	os.Chown(src, 0, 0)
	prev := bin + ".prev"
	os.Remove(prev)
	if err := os.Link(bin, prev); err != nil {
		return err
	}
	if err := os.Rename(src, bin); err != nil {
		return err
	}
	if err := t.After(); err != nil {
		os.Rename(prev, bin)
		t.After()
		return err
	}
	return nil
}

func sumListed(sums, sum, name string) bool {
	for _, l := range strings.Split(sums, "\n") {
		if f := strings.Fields(l); len(f) == 2 && f[0] == sum && strings.TrimPrefix(f[1], "*") == name {
			return true
		}
	}
	return false
}

// ---- apps ----

type ctr struct {
	ID, Image, Ref, State, Health string
	Restarts                      int
}

func appContainers(a App) ([]ctr, error) {
	out, err := run("docker", "ps", "-aq", "--no-trunc", "--filter", "label=com.docker.compose.project=nas-"+a.ID)
	if err != nil {
		return nil, err
	}
	var l []ctr
	for _, id := range strings.Fields(out) {
		o, err := run("docker", "inspect", "-f", "{{.Image}}|{{.Config.Image}}|{{.State.Status}}|{{if .State.Health}}{{.State.Health.Status}}{{end}}|{{.RestartCount}}", id)
		if err != nil {
			return nil, err
		}
		f := strings.Split(strings.TrimSpace(o), "|")
		if len(f) == 5 {
			c := ctr{ID: id, Image: f[0], Ref: f[1], State: f[2], Health: f[3]}
			fmt.Sscan(f[4], &c.Restarts)
			l = append(l, c)
		}
	}
	return l, nil
}

func imageID(ref string) string {
	o, _ := run("docker", "image", "inspect", "-f", "{{.Id}}", ref)
	return strings.TrimSpace(o)
}

func short(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}

// updateApp pulls the images of a running app and restarts it when one is new.
func updateApp(a App, log func(string)) error {
	old, err := appContainers(a)
	if err != nil || len(old) == 0 {
		return err
	}
	for _, c := range old {
		if c.State != "running" {
			return nil // stopped on purpose, or broken already
		}
	}
	if err := compose(a, log, "pull", "-q", "--ignore-buildable"); err != nil {
		return err
	}
	bad := view().Updates.Bad
	was := map[string]string{}
	for _, c := range old {
		if n := imageID(c.Ref); n != "" && n != c.Image {
			if bad[c.Ref] == n {
				run("docker", "tag", c.Image, c.Ref)
				continue
			}
			was[c.Ref] = c.Image
		}
	}
	if len(was) == 0 {
		return nil
	}
	err = compose(a, log, "up", "-d")
	if err == nil {
		err = settled(a)
	}
	for ref, id := range was {
		i := UpdateItem{Name: a.ID + "（" + ref + "）", From: short(id), To: short(imageID(ref))}
		if err != nil {
			i.Err = err.Error()
			n := imageID(ref)
			update(func(s *State) error {
				if s.Updates.Bad == nil {
					s.Updates.Bad = map[string]string{}
				}
				s.Updates.Bad[ref] = n
				return nil
			})
			run("docker", "tag", id, ref)
		}
		record(i)
	}
	if err != nil {
		log("新版無法正常執行，改回舊版\n")
		return compose(a, log, "up", "-d")
	}
	for _, id := range was {
		run("docker", "image", "rm", id) // kept when something else uses it
	}
	return nil
}

// settled waits until every container has run for a while without restarting.
func settled(a App) error {
	good := 0
	var why string
	for i := 0; i < 60; i++ {
		time.Sleep(5 * time.Second)
		l, err := appContainers(a)
		if err != nil {
			return err
		}
		ok := len(l) > 0
		for _, c := range l {
			if c.State != "running" || c.Restarts > 0 || c.Health == "unhealthy" {
				ok, why = false, c.Ref+" 沒有正常執行"
				if c.State == "exited" || c.Restarts > 2 || c.Health == "unhealthy" {
					return errors.New(why)
				}
			} else if c.Health == "starting" {
				ok, why = false, c.Ref+" 啟動太久"
			}
		}
		if good++; !ok {
			good = 0
		}
		if good >= 5 {
			return nil
		}
	}
	return errors.New(why)
}
