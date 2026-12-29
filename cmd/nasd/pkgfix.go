package main

import (
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// An older ISO or a hand on the system can leave a package out that the NAS
// needs. It gets installed again without being asked.

var (
	pkgMu    sync.Mutex
	pkgFix   atomic.Bool // set by the running service, never in tests
	pkgFails = map[string]time.Time{}
)

// absentPkgs returns the packages of need that are not installed. The output
// has a line "name status" for each one that dpkg knows.
func absentPkgs(need []string, dpkg string) []string {
	have := map[string]bool{}
	for _, l := range strings.Split(dpkg, "\n") {
		if n, ok := strings.CutSuffix(l, " installed"); ok {
			have[n] = true
		}
	}
	// Docker's own packages do the same work, and Ubuntu's would remove them.
	if have["docker-ce"] {
		have["docker.io"], have["docker-compose-v2"] = true, true
	}
	return slices.DeleteFunc(slices.Clone(need), func(p string) bool { return have[p] })
}

func lostPkgs() ([]string, error) {
	out, err := run("dpkg-query", "-W", "-f", "${Package} ${db:Status-Status}\n")
	if err != nil {
		return nil, err
	}
	return absentPkgs(nasPkgs, out), nil
}

func addPkgs(log func(string), pkgs []string) error {
	// These start by themselves. The NAS decides when they run. A repair can
	// bring more than pkgs, so what was missing before counts.
	before, _ := lostPkgs()
	defer func() {
		after, _ := lostPkgs()
		for p, u := range map[string]string{"vsftpd": "vsftpd", "samba": "nmbd", "targetcli-fb": "rtslib-fb-targetctl"} {
			if slices.Contains(before, p) && !slices.Contains(after, p) {
				run("systemctl", "disable", "--now", u)
			}
		}
	}()
	o := cmdOpt{Timeout: 30 * time.Minute, Log: log, Env: []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=l"}}
	inst := append(append([]string{"install"}, aptOpts...), "--no-install-recommends", "--no-upgrade", "--no-remove")
	inst = append(inst, pkgs...)
	// The lists that are there often do, and then no mirror has to answer.
	if _, err := runOpt(o, "apt-get", inst...); err == nil {
		return nil
	}
	// An earlier run may have been cut off, for example by a restart of nasd.
	runOpt(o, "dpkg", "--force-confdef", "--force-confold", "--configure", "-a")
	if _, err := runOpt(o, "apt-get", "update", "-q", "-o", "DPkg::Lock::Timeout=600"); err != nil {
		return err
	}
	_, err := runOpt(o, "apt-get", inst...)
	if err != nil { // a package beside these can be half removed
		if _, e := runOpt(o, "apt-get", append([]string{"install", "-f", "--no-install-recommends", "--no-remove"}, aptOpts...)...); e == nil {
			_, err = runOpt(o, "apt-get", inst...)
		}
	}
	return err
}

func addLost(log func(string)) ([]string, error) {
	pkgMu.Lock()
	defer pkgMu.Unlock()
	lost, err := lostPkgs()
	if err != nil || len(lost) == 0 {
		return nil, err
	}
	names := strings.Join(lost, "、")
	log("缺少的套件：" + names + "\n")
	if err := addPkgs(log, lost); err != nil {
		alert("pkgs", names, "error", "系統少了 NAS 需要的套件，自動補裝沒有成功，稍後會再試："+names)
		return nil, err
	}
	if lost, err := lostPkgs(); err != nil {
		return nil, err
	} else if len(lost) > 0 {
		return nil, errors.New("補裝後仍然少了 " + strings.Join(lost, "、"))
	}
	wasAlerted("pkgs")
	event("info", "已自動補裝缺少的套件："+names)
	return lost, nil
}

// fixPkgs installs what is missing and puts it to use. The lock is free again
// by then, because applyFirewall may wait for it in fetchCmd.
func fixPkgs(log func(string)) error {
	lost, err := addLost(log)
	if err != nil || len(lost) == 0 {
		return err
	}
	if slices.Contains(lost, "nftables") {
		if err := applyFirewall(); err != nil {
			eventIn(catSecurity, "error", err.Error())
		}
	}
	// Everything else is set up when the service starts.
	if slices.ContainsFunc(lost, func(p string) bool { return p != "nftables" && p != "libarchive-tools" }) {
		go func() {
			for time.Sleep(5 * time.Second); jobsRunning() || len(updates.busy) > 0; {
				time.Sleep(5 * time.Second)
			}
			run("systemctl", "restart", "nasd")
		}()
	}
	return nil
}

// pkgLoop looks once after the start. The hourly update check looks again.
func pkgLoop() {
	pkgFix.Store(true)
	for wait := 20 * time.Second; ; wait = 5 * time.Minute {
		time.Sleep(wait)
		if updateStatus().Release.From != "" || releaseRunning() {
			continue
		}
		if l, err := lostPkgs(); err != nil || len(l) == 0 {
			return
		}
		if jobsRunning() || len(updates.busy) > 0 {
			continue
		}
		startOnce("補裝缺少的套件", fixPkgs)
	}
}

// cmdPkgs are programs that a click may need before pkgLoop got to them.
var cmdPkgs = map[string]string{"fusermount3": "fuse3", "nft": "nftables", "restic": "restic", "rsync": "rsync", "parted": "parted", "sgdisk": "gdisk", "hdparm": "hdparm",
	"mkfs.xfs": "xfsprogs", "mkfs.btrfs": "btrfs-progs", "btrfs": "btrfs-progs"}

// fetchCmd installs the package of a program that is not there.
func fetchCmd(name string, log func(string)) bool {
	p := cmdPkgs[name]
	if p == "" || !pkgFix.Load() {
		return false
	}
	pkgMu.Lock()
	defer pkgMu.Unlock()
	if _, err := exec.LookPath(name); err == nil {
		return true // installed while this call waited
	}
	if time.Since(pkgFails[p]) < 10*time.Minute {
		return false
	}
	if log == nil {
		log = func(string) {}
	}
	if err := addPkgs(log, []string{p}); err != nil {
		pkgFails[p] = time.Now()
		return false
	}
	event("info", "已自動補裝缺少的套件："+p)
	return true
}
