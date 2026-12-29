package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The real install.sh runs with stand-ins for apt. A stand-in for "install"
// ends it before it would change anything.
func runInstallScript(t *testing.T, kernel, apt string) (out string, calls []string) {
	t.Helper()
	dir := t.TempDir()
	for _, f := range []string{"install.sh", "packages"} {
		b, err := os.ReadFile("../../install/" + f)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(dir+"/"+f, b, 0o755)
	}
	os.Mkdir(dir+"/bin", 0o755)
	for _, b := range []string{"nasd", "versitygw", "rclone", "nas-cloud", "lego", "workerd", "nas-tailscale"} {
		os.WriteFile(dir+"/bin/"+b, nil, 0o755)
	}
	os.Mkdir(dir+"/fake", 0o755)
	for n, s := range map[string]string{
		"id":        "echo 0",
		"uname":     `[ "$1" = -m ] && echo x86_64 || echo ` + kernel,
		"dpkg":      "exit 0",
		"sleep":     "exit 0",
		"install":   "echo PACKAGES DONE; exit 9",
		"systemctl": "exit 9",
		// Only the package of an old kernel is there, as in Ubuntu 24.04.
		"apt-cache": `[ "$2" = linux-modules-extra-6.8.0-1-generic ] && printf '%s:\n  Installed: (none)\n  Candidate: 6.8.0-1.1\n' "$2"; exit 0`,
		"apt-get":   `echo "$*" >> ` + dir + "/calls\n" + `[ "$1" = update ] && exit 0` + "\necho 'Reading package lists...'\n" + apt + "\nexit 0",
	} {
		os.WriteFile(dir+"/fake/"+n, []byte("#!/bin/bash\n"+s+"\n"), 0o755)
	}
	// Both ways: as this version runs it, and as versions up to 0.7.8 do.
	c := exec.Command("/bin/bash", dir+"/install.sh")
	c.Env = append(os.Environ(), "PATH="+dir+"/fake:/usr/bin:/bin", "NAS_FORCE=1", "TMPDIR="+dir)
	b, err := c.Output()
	if err == nil {
		t.Fatal("did not stop:", string(b))
	}
	l, _ := os.ReadFile(dir + "/calls")
	for _, x := range strings.Split(strings.TrimSpace(string(l)), "\n") {
		if strings.Contains(x, " install ") {
			calls = append(calls, x)
		}
	}
	return string(b), calls
}

func TestInstallKernelModules(t *testing.T) {
	const fail = `case "$*" in *linux-modules-extra*) echo "E: Unable to locate package" >&2; exit 100;; esac`
	for _, c := range []struct {
		name, kernel, apt string
		installs          int
		says              string
	}{
		{"26.04 has no such package", "7.0.0-56-generic", fail, 1, ""},
		{"24.04 has it", "6.8.0-1-generic", "", 2, ""},
		{"24.04, but it cannot be installed", "6.8.0-1-generic", fail, 2, "略過 linux-modules-extra-6.8.0-1-generic：E: Unable to locate package。"},
	} {
		out, calls := runInstallScript(t, c.kernel, c.apt)
		if !strings.Contains(out, "PACKAGES DONE") || !strings.Contains(out, c.says) || len(calls) != c.installs {
			t.Errorf("%s: %q\n%s", c.name, calls, out)
			continue
		}
		// What may be missing must never stand beside what is needed.
		var pkgs []string
		for _, w := range strings.Fields(calls[0])[2:] {
			if w != "install" && !strings.HasPrefix(w, "-") {
				pkgs = append(pkgs, w)
			}
		}
		want := slices.Clone(nasPkgs)
		slices.Sort(want)
		slices.Sort(pkgs)
		if !slices.Equal(pkgs, want) {
			t.Errorf("%s: the first call must hold install/packages and nothing else: %v", c.name, pkgs)
		}
	}
}

// Versions up to 0.7.8 only show the last line of the standard output.
func TestInstallSaysWhy(t *testing.T) {
	for want, apt := range map[string]string{
		"錯誤：無法安裝系統套件：E: Unable to locate package nut-snmp": `echo "E: Unable to locate package nut-snmp" >&2
echo "E: Couldn't find any package by glob 'nut-snmp'" >&2
echo "Reading state information..."
exit 100`,
		"錯誤：無法安裝系統套件：dpkg: error processing package samba (--configure):": `echo "dpkg: error processing package samba (--configure):" >&2
echo " installed samba package post-installation script subprocess returned error exit status 1" >&2
echo "Errors were encountered while processing:" >&2
echo " samba" >&2
echo "E: Sub-process /usr/bin/dpkg returned an error code (1)" >&2
exit 100`,
		"錯誤：無法安裝系統套件：apt-get 沒有說明原因": "exit 1",
	} {
		out, _ := runInstallScript(t, "7.0.0-56-generic", apt)
		if got := lastLineOf(out); got != want {
			t.Errorf("got  %s\nwant %s\n%s", got, want, out)
		}
		if got := failLine(out); got != want {
			t.Errorf("failLine: got %s\nwant %s", got, want)
		}
	}
}

func TestRunInstaller(t *testing.T) {
	f := filepath.Join(t.TempDir(), "install.sh")
	for _, c := range []struct{ script, want string }{
		// What the NAS showed instead of the reason: apt writes errors elsewhere.
		{"echo 'Reading state information...'; echo 'E: Unable to locate package x' >&2; echo \"E: Couldn't find any package by glob 'x'\" >&2; echo 'Building...'; exit 100", "E: Unable to locate package x"},
		// Without a network the lists fail first, and that alone does not matter.
		{"echo 'E: Failed to fetch lists' >&2; echo '先用現有的'; echo 'E: Unable to locate package y' >&2; exit 100", "E: Unable to locate package y"},
		{"echo 'E: Failed to fetch lists' >&2; echo '== 安裝程式'; echo 'cp: No space left on device' >&2; exit 1", "cp: No space left on device"},
		{"echo 'E: old' >&2; echo '錯誤：服務沒有啟動'; exit 1", "錯誤：服務沒有啟動"},
		{"echo 'Job for nasd.service failed.' >&2; echo 'See \"systemctl status nasd.service\" for details.' >&2; exit 1", "Job for nasd.service failed."},
		{"exit 1", ""},
	} {
		os.WriteFile(f, []byte(c.script+"\n"), 0o755)
		if why, err := runInstaller(f); err == nil || why != c.want {
			t.Errorf("%s\ngot  %q %v\nwant %q", c.script, why, err, c.want)
		}
	}
	os.WriteFile(f, []byte("echo 'E: only a warning'\n"), 0o755)
	if why, err := runInstaller(f); err != nil || why != "" {
		t.Error(why, err)
	}
}

func TestAnswersAfterFallback(t *testing.T) {
	stateDir = t.TempDir()
	if err := answers("99.0.0"); err == nil || strings.Contains(err.Error(), "無法啟動") {
		t.Error(err)
	}
	os.WriteFile(fallbackMark(), nil, 0o600)
	if err := answers("99.0.0"); err == nil || err.Error() != "新版 99.0.0 一直無法啟動" {
		t.Error(err)
	}
}

// The result of an update is written down right after the restart.
func TestResultJoinsHistory(t *testing.T) {
	stateDir = t.TempDir()
	loadState()
	defer func(s UpdateStatus) { updates.st = s }(updates.st)
	updates.st = UpdateStatus{}
	record(UpdateItem{Name: "samba", From: "1", To: "2"})
	putResult(UpdateItem{Name: "NAS 主程式", From: "0.7.4", To: "0.7.8", Err: "E: no such package"})
	updates.st = UpdateStatus{} // the restart
	loadUpdates()
	followUpdate()
	if h := updateStatus().History; len(h) != 2 || h[1].Err != "E: no such package" || view().Updates.Bad["nasd"] != "0.7.8" {
		t.Error(h, view().Updates.Bad)
	}
}

// Only in CI: needs the network. The lists of a released Ubuntu never lose a
// package, so a failure here is about our list.
func TestArchiveHasPackages(t *testing.T) {
	if os.Getenv("NAS_CHECK_ARCHIVE") == "" {
		t.Skip("NAS_CHECK_ARCHIVE is not set")
	}
	for _, dist := range []string{"noble", "resolute"} {
		var miss []string
		var err error
		for i := range 3 {
			time.Sleep(time.Duration(i) * 20 * time.Second)
			if miss, err = missingPkgs(dist, slices.Concat(nasPkgs, vmPkgs)); err == nil {
				break
			}
		}
		if err != nil {
			t.Logf("\n::warning::沒有檢查 %s 的套件：%v", dist, err)
		} else if len(miss) > 0 {
			t.Errorf("Ubuntu %s has no %s", dist, strings.Join(miss, ", "))
		} else {
			t.Log(dist, "has all packages")
		}
	}
}
