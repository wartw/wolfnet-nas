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
var testedReleases = []string{"26.04"}

type ReleaseState struct {
	Found   string    `json:"found"` // 26.04
	Name    string    `json:"name"`  // 26.04.1 LTS
	Since   time.Time `json:"since"` // first seen
	Checked time.Time `json:"checked"`
	From    string    `json:"from"` // set while an upgrade runs
	Started time.Time `json:"started"`
	Error   string    `json:"error"`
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
func nextRelease(list, now string) (num, name string) {
	for _, block := range strings.Split(list, "\n\n") {
		f := map[string]string{}
		for _, l := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(l, ": "); ok {
				f[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
		m := reRelease.FindString(f["Version"])
		if m > now && f["Supported"] == "1" && (num == "" || m < num) {
			num, name = m, f["Version"]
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
	num, name := nextRelease(b, osRelease("VERSION_ID"))
	r := updateStatus().Release
	if num != "" && num != r.Found {
		r.Since, r.Error = time.Now(), ""
		if slices.Contains(testedReleases, num) {
			t := "可以在「設定」的「更新」頁手動升級"
			if !view().Updates.NoRelease {
				t = "會在 7 天後的重新開機時間自動升級，不想升級請到「設定」的「更新」頁關閉"
			}
			event("warn", "Ubuntu "+name+" 已經推出，"+t)
		}
	}
	setUpdates(func(s *UpdateStatus) {
		s.Release.Found, s.Release.Name, s.Release.Since, s.Release.Error, s.Release.Checked = num, name, r.Since, r.Error, time.Now()
	})
	return nil
}

// releaseBlocks lists what stands against an upgrade now.
func releaseBlocks() []string {
	l := []string{}
	r := updateStatus()
	if r.Release.Found == "" {
		return []string{"目前沒有新的 Ubuntu 大版本"}
	}
	if !slices.Contains(testedReleases, r.Release.Found) {
		l = append(l, "這個版本的 NAS 還沒在 Ubuntu "+r.Release.Found+" 測試過，請先更新 NAS 主程式")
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
			l = append(l, fmt.Sprintf("系統碟的 %s 至少要有 %s 可用空間", p, gb(need)))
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
	out, _ := run("systemctl", "show", "-P", "ActiveState", releaseUnit)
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
	if err := steps(func(string) {}, []string{"tar", "--exclude=/var/lib/nasd/before-*", "-czf", filepath.Join(stateDir, "before-"+updateStatus().Release.Found+".tar.gz"), "/etc", "/var/lib/nasd"}); err != nil {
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
do-release-upgrade -f DistUpgradeViewNonInteractive -m server
echo $? > ` + releaseExit()
	args := []string{"--unit=" + releaseUnit, "--collect", "--property=OOMScoreAdjust=-500"}
	for _, k := range []string{"HTTPS_PROXY", "HTTP_PROXY"} {
		if v := os.Getenv(k); v != "" {
			args = append(args, "--setenv="+k+"="+v, "--setenv="+strings.ToLower(k)+"="+v)
		}
	}
	if _, err := run("systemd-run", append(args, "/bin/sh", "-c", script)...); err != nil {
		return err
	}
	from := osRelease("VERSION_ID")
	setUpdates(func(s *UpdateStatus) { s.Release.From, s.Release.Started, s.Release.Error = from, time.Now(), "" })
	event("warn", "開始升級到 Ubuntu "+updateStatus().Release.Name+"。大約需要 1 小時，完成後會重新開機，期間請不要關機")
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
	switch {
	case now != r.From && err == nil && code == 0:
	case now != r.From:
		fail = "升級途中有錯誤，系統已經是新版，但可能有套件沒裝好。"
		run("dpkg", "--configure", "-a")
		runOpt(cmdOpt{Timeout: 20 * time.Minute, Env: []string{"DEBIAN_FRONTEND=noninteractive"}}, "apt-get", "-y", "-f", "install")
	default:
		fail = "沒有升級，系統維持原本的版本。"
	}
	if fail != "" {
		fail += "詳細記錄在 /var/log/dist-upgrade/main.log"
	}
	setUpdates(func(s *UpdateStatus) {
		s.Release.From, s.Release.Error = "", fail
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
	return !c.NoRelease && r.Found != "" && r.From == "" && r.Error == "" && slices.Contains(testedReleases, r.Found) && now.Sub(r.Since) > releaseWait && c.rebootNow(now, up)
}
