package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Upgrades to the next long-term release of Ubuntu. Ubuntu's own tool does the
// work. nasd decides when: only to releases that this version was tested with,
// only when everything is healthy, and in the restart window of the settings.

// testedReleases may only name releases on which the tests in test/ have passed.
var testedReleases = []string{}

// Other releases can be chosen by hand when no package is missing there.
func tested(num string) bool { return slices.Contains(testedReleases, num) }

type ReleaseState struct {
	Found   string    `json:"found"` // 26.04
	Name    string    `json:"name"`  // 26.04.1 LTS
	Dist    string    `json:"dist"`  // resolute
	Missing []string  `json:"missing"`
	Pkgs    string    `json:"pkgs"`  // the release and NAS version that Missing is about
	Since   time.Time `json:"since"` // first seen
	Checked time.Time `json:"checked"`
	From    string    `json:"from"` // set while an upgrade runs
	Started time.Time `json:"started"`
	Error   string    `json:"error"`

	Last *ReleaseEnded `json:"last"` // how the last one ended
}

const (
	releaseWait = 7 * 24 * time.Hour // time for the person to object
	releaseUnit = "nas-release-upgrade"
)

func releaseExit() string { return filepath.Join(stateDir, "release.exit") }

func osRelease(key string) string {
	b, _ := os.ReadFile("/etc/os-release")
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, key+"="); ok {
			return strings.Trim(v, `"`)
		}
	}
	return ""
}

var reRelease = regexp.MustCompile(`^(\d\d\.\d\d)`)

// nextRelease reads Ubuntu's list: the first supported one after the current.
func nextRelease(list, now string) (num, name, dist string) {
	for _, block := range strings.Split(list, "\n\n") {
		f := map[string]string{}
		for _, l := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(l, ": "); ok {
				f[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		m := reRelease.FindString(f["Version"])
		if m > now && f["Supported"] == "1" && (num == "" || m < num) {
			num, name, dist = m, f["Version"], f["Dist"]
		}
	}
	return
}

func checkRelease() error {
	c, b, err := webDo("GET", "https://changelogs.ubuntu.com/meta-release-lts", nil, nil)
	if err != nil {
		return err
	}
	if c != 200 {
		return fmt.Errorf("Ubuntu 的伺服器回答 %d", c)
	}
	num, name, dist := nextRelease(b, osRelease("VERSION_ID"))
	r := updateStatus().Release
	if num != "" && num != r.Found {
		r.Since, r.Error = time.Now(), ""
		{
			t := "可以在「設定」的「更新」頁手動升級"
			if tested(num) && !view().Updates.NoRelease {
				t = "會在 7 天後的重新開機時間自動升級，不想升級請到「設定」的「更新」頁關閉"
			}
			event("warn", "Ubuntu "+name+" 已經推出，"+t)
		}
	}
	setUpdates(func(s *UpdateStatus) {
		s.Release.Found, s.Release.Name, s.Release.Dist, s.Release.Since, s.Release.Error, s.Release.Checked = num, name, dist, r.Since, r.Error, time.Now()
	})
	return checkReleasePkgs()
}

// checkReleasePkgs reads the package lists once for each release and version.
func checkReleasePkgs() error {
	r := updateStatus().Release
	k := r.Found + " " + version
	if r.Found == "" || r.Pkgs == k {
		return nil
	}
	if r.Dist == "" { // found by an older version
		return errors.New("還沒檢查新版 Ubuntu 的套件，請先按「立即檢查」")
	}
	m, err := missingPkgs(r.Dist, neededPkgs())
	if err != nil {
		return err
	}
	setUpdates(func(s *UpdateStatus) { s.Release.Missing, s.Release.Pkgs = m, k })
	return nil
}

// releaseBlocks lists what stands against an upgrade now.
func releaseBlocks() []string {
	l := []string{}
	r := updateStatus()
	if r.Release.Found == "" {
		return []string{"目前沒有新的 Ubuntu 大版本"}
	}
	if err := checkReleasePkgs(); err != nil {
		l = append(l, err.Error())
	} else if m := updateStatus().Release.Missing; len(m) > 0 {
		l = append(l, "Ubuntu "+r.Release.Found+" 少了 NAS 需要的套件："+strings.Join(m, "、"))
	}
	if r.Reboot {
		l = append(l, "有核心更新還沒生效，要先重新開機")
	}
	if len(updates.busy) > 0 || jobsRunning() {
		l = append(l, "還有工作在執行")
	}
	for _, v := range view().Volumes {
		if i := volumeInfo(v); i.Health != "healthy" || v.Goal != nil {
			l = append(l, v.Name+" 不是正常狀態")
		} else if i.Progress >= 0 {
			l = append(l, v.Name+" 正在"+strings.TrimSuffix(i.Detail, "中"))
		}
	}
	for p, need := range map[string]int64{"/": 8e9, "/boot": 400e6} {
		if _, _, free := statfs(p); free < need {
			t := fmt.Sprintf("系統碟的 %s 至少要有 %s 可用空間", p, gb(need))
			if n := swapOnDisk(); p == "/" && n > 0 {
				t += "。在「設定」的「系統」關閉 SWAP 可以多出 " + gb(n)
			}
			l = append(l, t)
		}
	}
	if out, _ := run("apt-mark", "showhold"); strings.TrimSpace(out) != "" {
		l = append(l, "有套件被鎖定版本："+strings.Join(strings.Fields(out), "、"))
	}
	if out, err := run("dpkg", "--audit"); err != nil || strings.TrimSpace(out) != "" {
		l = append(l, "有套件沒有安裝完成")
	}
	slices.Sort(l)
	return l
}

func releaseRunning() bool {
	out, err := run("systemctl", "show", "-P", "ActiveState", releaseUnit)
	if err != nil {
		return true // systemd itself is being replaced: ask again later
	}
	return strings.TrimSpace(out) == "active" || strings.TrimSpace(out) == "activating"
}

func startRelease() error {
	if releaseRunning() {
		return errors.New("正在升級")
	}
	if l := releaseBlocks(); len(l) > 0 {
		return errors.New("現在不能升級：" + strings.Join(l, "；"))
	}
	// The settings from before, in case somebody has to look at them later.
	if err := steps(func(string) {}, []string{"tar", "--exclude=/var/lib/nasd/before-*", "--exclude=/var/lib/nasd/sessions.json", "-czf", filepath.Join(stateDir, "before-"+updateStatus().Release.Found+".tar.gz"), "/etc", "/var/lib/nasd"}); err != nil {
		return err
	}
	os.Remove(releaseExit())
	// Third-party tools ask nothing, own configuration files stay.
	// The upgrade would switch an unknown mirror off, and it may not carry the
	// new release yet.
	if view().Sys.Mirror != "" {
		if err := setMirror(""); err != nil {
			return err
		}
		if err := update(func(s *State) error { s.Sys.Mirror = ""; return nil }); err != nil {
			return err
		}
		event("info", "升級前已把套件來源改回 Ubuntu 官方，升級後可以再改")
	}
	script := `export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=l
# When its server does not answer, the tool only says that there is no release.
for i in 1 2 3 4 5 6; do do-release-upgrade -c && break; sleep 20; done
do-release-upgrade -f DistUpgradeViewNonInteractive -m server
echo $? > ` + releaseExit()
	args := []string{"--unit=" + releaseUnit, "--collect", "--property=OOMScoreAdjust=-500"}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
		if v := os.Getenv(k); v != "" {
			args = append(args, "--setenv="+k+"="+v, "--setenv="+strings.ToLower(k)+"="+v)
		}
	}
	start := time.Now()
	if _, err := run("systemd-run", append(args, "/bin/sh", "-c", script)...); err != nil {
		return err
	}
	from := osRelease("VERSION_ID")
	setUpdates(func(s *UpdateStatus) {
		s.Release.From, s.Release.Started, s.Release.Error, s.Release.Last = from, start, "", nil
	})
	event("warn", "開始升級到 Ubuntu "+updateStatus().Release.Name+"。大約需要 1 小時，進度在「設定」的「更新」頁。完成後會重新開機，期間請不要關機")
	return nil
}

// followRelease is called every minute while the status says that one runs.
func followRelease() {
	r := updateStatus().Release
	if r.From == "" || releaseRunning() {
		return
	}
	b, _ := os.ReadFile(releaseExit())
	code, err := strconv.Atoi(strings.TrimSpace(string(b)))
	now := osRelease("VERSION_ID")
	fail := ""
	changed := keepReleaseLog(r.Started)
	switch {
	case now != r.From && err == nil && code == 0:
	case now != r.From:
		fail = "升級途中有錯誤，系統已經是新版，但可能有套件沒裝好。"
		run("dpkg", "--configure", "-a")
		runOpt(cmdOpt{Timeout: 20 * time.Minute, Env: []string{"DEBIAN_FRONTEND=noninteractive"}}, "apt-get", "-y", "-f", "install")
	case changed:
		fail = "升級在安裝途中停止，有些套件可能已經是新版。"
	default:
		fail = "沒有升級，系統維持原本的版本。"
	}
	if fail != "" {
		fail += "詳細記錄在「設定」的「更新」頁，完整的在 /var/log/dist-upgrade/main.log"
	}
	setUpdates(func(s *UpdateStatus) {
		s.Release.From, s.Release.Error = "", fail
		s.Release.Last = &ReleaseEnded{From: r.From, To: now, Started: r.Started, Time: time.Now(), Err: fail}
		if now != r.From {
			s.Release.Found, s.Release.Name = "", ""
			s.History = append(s.History, UpdateItem{Name: "Ubuntu", From: r.From, To: now, Time: time.Now(), Err: fail})
		}
	})
	if fail != "" {
		event("error", "Ubuntu 大版本升級："+fail)
	}
	if now != r.From {
		event("warn", "Ubuntu 已升級到 "+now+"，現在重新開機")
		run("systemctl", "reboot")
	}
}

// releaseDue starts the upgrade by itself in the restart window.
func releaseDue(c UpdateConf, now time.Time, up time.Duration) bool {
	r := updateStatus().Release
	c.NoReboot = false
	return !c.NoRelease && r.Found != "" && r.From == "" && r.Error == "" && tested(r.Found) && now.Sub(r.Since) > releaseWait && c.rebootNow(now, up)
}
