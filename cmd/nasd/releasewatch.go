package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// How far an upgrade of Ubuntu is. Everything is read from what Ubuntu's own
// tool, apt and dpkg write while they work, so nothing is lost when nasd
// starts again meanwhile, and a number is only shown when it was counted.

type ReleaseProgress struct {
	Running  bool          `json:"running"`
	Name     string        `json:"name"`
	Stage    string        `json:"stage"`    // prepare, download, install, cleanup, reboot
	Done     int64         `json:"done"`     // bytes in download, packages otherwise
	Total    int64         `json:"total"`    // 0: not known
	Unpacked int64         `json:"unpacked"` // install only
	Pct      int           `json:"pct"`      // of this stage; -1: not known
	Doing    string        `json:"doing"`    // the package at work
	Started  time.Time     `json:"started"`
	Active   time.Time     `json:"active"` // last thing written
	Busy     bool          `json:"busy"`   // silent or not, it used the processor in the last minute
	Now      time.Time     `json:"now"`
	Log      string        `json:"log"`
	Last     *ReleaseEnded `json:"last"`
}

// ReleaseEnded is how the last upgrade went.
type ReleaseEnded struct {
	From    string    `json:"from"`
	To      string    `json:"to"`
	Started time.Time `json:"started"`
	Time    time.Time `json:"time"`
	Err     string    `json:"error"`
}

var (
	upgradeLogs = "/var/log/dist-upgrade"
	dpkgLog     = "/var/log/dpkg.log"
	debCache    = "/var/cache/apt/archives"
	upgradeCPU  = "/sys/fs/cgroup/system.slice/" + releaseUnit + ".service/cpu.stat"
)

func releaseLog() string { return filepath.Join(stateDir, "release.log") }

// upgradeRun is what main.log of Ubuntu's tool tells. Times are its own, in
// the form that dpkg.log uses too, so that they compare as text.
type upgradeRun struct {
	Stage     string
	Need      int64 // bytes to download
	Install   int   // packages to install or upgrade
	Remove    int   // old packages to remove at the end
	InstallAt string
	CleanAt   string
	Errors    []string
}

var reNeed = regexp.MustCompile(`^dir '[^']*/archives' needs '(\d+)`)

func parseUpgrade(b []byte) upgradeRun {
	u := upgradeRun{Stage: "prepare"}
	seen := false
	for _, l := range strings.Split(string(b), "\n") {
		// 2026-04-23 10:00:00,123 DEBUG message
		if len(l) < 25 || l[4] != '-' || l[19] != ',' {
			continue
		}
		at := l[:19]
		level, msg, _ := strings.Cut(l[24:], " ")
		if level == "ERROR" && msg != "failed to import AptClone" { // an optional helper
			u.Errors = append(u.Errors, msg)
		}
		if m := reNeed.FindStringSubmatch(msg); m != nil && !seen {
			seen = true
			u.Need, _ = strconv.ParseInt(m[1], 10, 64)
		}
		switch k, v, _ := strings.Cut(msg, ":"); {
		case msg == "About to apply the following changes" && u.CleanAt == "":
			u.Install = 0
		case (k == "Install" || k == "Upgrade") && u.CleanAt == "":
			u.Install += len(strings.Fields(v))
		case k == "toupgrade" && u.Stage == "prepare":
			u.Stage = "download"
		case msg == "running Quirks.StartUpgrade" && u.InstallAt == "":
			u.Stage, u.InstallAt = "install", at
		case k == "forced_obsoletes" && u.InstallAt != "":
			u.Stage, u.CleanAt = "cleanup", at
		case k == "The following packages are marked for removal":
			u.Remove = len(strings.Fields(v))
		}
	}
	return u
}

// dpkgCount follows the packages of one upgrade through dpkg.log.
type dpkgCount struct {
	unpack, ready, gone map[string]bool
	doing               string
}

func countDpkg(b []byte, u upgradeRun) dpkgCount {
	c := dpkgCount{map[string]bool{}, map[string]bool{}, map[string]bool{}, ""}
	if u.InstallAt == "" {
		return c
	}
	for s := bufio.NewScanner(bytes.NewReader(b)); s.Scan(); {
		l := s.Text()
		if len(l) < 21 || l[:19] < u.InstallAt {
			continue
		}
		f := strings.Fields(l[20:])
		if len(f) < 2 {
			continue
		}
		pkg := f[1]
		if f[0] == "status" && len(f) > 2 {
			pkg = f[2]
		}
		// A package can change from amd64 to all with its new version.
		pkg = strings.TrimSuffix(strings.TrimSuffix(pkg, ":all"), ":amd64")
		clean := u.CleanAt != "" && l[:19] >= u.CleanAt
		switch f[0] {
		case "install", "upgrade", "configure", "trigproc", "remove", "purge":
			c.doing = pkg
			if f[0] == "remove" && clean {
				c.gone[pkg] = true
			} else if f[0] == "install" || f[0] == "upgrade" {
				c.unpack[pkg] = true
				delete(c.ready, pkg)
			}
		case "status":
			// The old version was "installed" too, so only after the unpacking.
			if f[1] == "installed" && c.unpack[pkg] {
				c.ready[pkg] = true
			}
		}
	}
	return c
}

// downloaded adds up the package files that arrived since the start.
func downloaded(dir string, since time.Time) (sum int64, last time.Time, name string) {
	for _, d := range []string{dir, filepath.Join(dir, "partial")} {
		l, _ := os.ReadDir(d)
		for _, e := range l {
			if filepath.Ext(e.Name()) != ".deb" && !strings.Contains(e.Name(), ".deb.") {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			// The files carry the time of the server; when they arrived is
			// the time of the last change to the inode.
			at := fi.ModTime()
			if st, ok := fi.Sys().(*syscall.Stat_t); ok {
				at = time.Unix(st.Ctim.Unix())
			}
			if at.Before(since) {
				continue
			}
			sum += fi.Size()
			if at.After(last) {
				last = at
				name, _, _ = strings.Cut(e.Name(), "_")
			}
		}
	}
	return
}

func percent(done, total int64) int {
	if total <= 0 {
		return -1
	}
	return int(min(100, max(0, done*100/total)))
}

// readRelease fills in the stage and the numbers from the files.
func readRelease(p *ReleaseProgress) upgradeRun {
	p.Stage, p.Pct, p.Active = "prepare", -1, p.Started
	alive := func(t time.Time) {
		if t.After(p.Active) {
			p.Active = t
		}
	}
	for _, f := range []string{"apt.log", "apt-term.log"} {
		if fi, err := os.Stat(filepath.Join(upgradeLogs, f)); err == nil {
			alive(fi.ModTime())
		}
	}
	// Until Ubuntu's tool runs, the files are those of an earlier attempt.
	main := filepath.Join(upgradeLogs, "main.log")
	fi, err := os.Stat(main)
	if err != nil || fi.ModTime().Before(p.Started) {
		return upgradeRun{Stage: "prepare"}
	}
	alive(fi.ModTime())
	b, _ := os.ReadFile(main)
	u := parseUpgrade(b)
	p.Stage = u.Stage
	switch u.Stage {
	case "download":
		sum, at, name := downloaded(debCache, p.Started)
		alive(at)
		p.Done, p.Total, p.Doing = min(sum, u.Need), u.Need, name
		p.Pct = percent(p.Done, p.Total)
	case "install", "cleanup":
		var d []byte
		for _, f := range []string{dpkgLog + ".1", dpkgLog} { // a new file can begin meanwhile
			if fi, err := os.Stat(f); err == nil && !fi.ModTime().Before(p.Started) {
				alive(fi.ModTime())
				b, _ := os.ReadFile(f)
				d = append(d, b...)
			}
		}
		c := countDpkg(d, u)
		p.Doing = c.doing
		if u.Stage == "install" {
			p.Total = int64(u.Install)
			p.Done, p.Unpacked = min(p.Total, int64(len(c.ready))), min(p.Total, int64(len(c.unpack)))
			p.Pct = percent(p.Done+p.Unpacked, 2*p.Total)
		} else {
			p.Total = int64(u.Remove)
			p.Done = min(p.Total, int64(len(c.gone)))
			p.Pct = percent(p.Done, p.Total)
		}
	}
	return u
}

var (
	reReading = regexp.MustCompile(`\(Reading database \.\.\. (?:\d+%)?`)
	reEsc     = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|[@-Z\\-_])`)
	reLogin   = regexp.MustCompile(`(://)[^/\s@]*@`)
	reSecret  = regexp.MustCompile(`(?i)\b((?:[a-z0-9]+[_-])*(?:password|passwd|passphrase|secret|token|api[_-]?key))(\s*[=:]\s*)(?:"[^"]*"|'[^']*'|\S+)`)
)

// tidyLog makes the output of apt and dpkg fit to read, without the sign-in of
// a proxy or a package source.
func tidyLog(s string, lines int) string {
	out := []string{}
	for _, l := range strings.Split(reEsc.ReplaceAllString(s, ""), "\n") {
		l = strings.TrimRight(l, "\r \t")
		if i := strings.LastIndexByte(l, '\r'); i >= 0 { // written over on a terminal
			l = l[i+1:]
		}
		if n := strings.Count(l, "(Reading database ... "); n > 0 {
			l = reReading.ReplaceAllString(l, "")
			if l = strings.TrimSpace(l); l != "" {
				l = "(Reading database ... " + l
			}
		}
		l = strings.Map(func(r rune) rune {
			if r < ' ' && r != '\t' || r == 0x7f {
				return -1
			}
			return r
		}, l)
		l = reSecret.ReplaceAllString(reLogin.ReplaceAllString(l, "$1…@"), "$1$2…")
		if strings.TrimSpace(l) == "" {
			continue
		}
		if r := []rune(l); len(r) > 500 {
			l = string(r[:500]) + "…"
		}
		out = append(out, l)
	}
	return strings.Join(out[max(0, len(out)-lines):], "\n")
}

func upgradeOutput(since time.Time) string {
	out, _ := run("journalctl", "_SYSTEMD_UNIT="+releaseUnit+".service", "--since", fmt.Sprintf("@%d", since.Unix()), "-n", "300", "--no-pager", "-q", "-a", "-o", "cat")
	return tidyLog(out, 200)
}

var relSeen struct {
	sync.Mutex
	at time.Time
	p  ReleaseProgress

	cpu           int64 // microseconds
	cpuAt, busyAt time.Time
}

// busyNow tells a slow step from one that hangs: does the upgrade use the
// processor? The caller holds relSeen.
func busyNow(now time.Time) bool {
	b, _ := os.ReadFile(upgradeCPU)
	l, _, _ := strings.Cut(string(b), "\n")
	used, err := strconv.ParseInt(strings.TrimPrefix(l, "usage_usec "), 10, 64)
	if err != nil {
		return false
	}
	if d := now.Sub(relSeen.cpuAt).Microseconds(); !relSeen.cpuAt.IsZero() && used >= relSeen.cpu && (used-relSeen.cpu)*50 > d {
		relSeen.busyAt = now
	}
	relSeen.cpu, relSeen.cpuAt = used, now
	return now.Sub(relSeen.busyAt) < time.Minute
}

// releaseProgress answers every open page from one look at the files.
func releaseProgress() ReleaseProgress {
	relSeen.Lock()
	defer relSeen.Unlock()
	r := updateStatus().Release
	if time.Since(relSeen.at) < 2*time.Second && relSeen.p.Running == (r.From != "") {
		p := relSeen.p
		p.Now = time.Now()
		return p
	}
	p := ReleaseProgress{Name: r.Name, Pct: -1, Last: r.Last}
	if r.From == "" {
		if r.Last != nil && r.Last.Err == "" && time.Since(r.Last.Time) > 7*24*time.Hour {
			p.Last = nil // it went well, and by now that is known
		}
		if p.Last != nil {
			b, _ := os.ReadFile(releaseLog())
			p.Log = string(b)
		}
	} else {
		p.Running, p.Started = true, r.Started
		readRelease(&p)
		p.Log, p.Busy = upgradeOutput(r.Started), busyNow(time.Now())
		if !releaseRunning() { // followRelease looks at the result within a minute
			p.Stage, p.Pct, p.Done, p.Total, p.Unpacked, p.Doing = "reboot", -1, 0, 0, 0, ""
		}
	}
	p.Now = time.Now()
	relSeen.at, relSeen.p = p.Now, p
	return p
}

// keepReleaseLog saves the end of the output, for people who cannot sign in to
// Ubuntu itself, and tells whether packages were already being changed.
func keepReleaseLog(started time.Time) (changed bool) {
	p := ReleaseProgress{Started: started}
	u := readRelease(&p)
	s := upgradeOutput(started)
	if len(u.Errors) > 0 {
		s += "\n\n" + tidyLog(strings.Join(u.Errors, "\n"), 30)
	}
	writeFile(releaseLog(), strings.TrimSpace(s), 0o600)
	return p.Unpacked > 0 || u.Stage == "cleanup"
}
