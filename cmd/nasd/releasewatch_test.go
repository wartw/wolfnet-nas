package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// testdata/release holds what a real upgrade from 24.04 to 26.04.1 wrote, and
// one that Ubuntu's tool refused.
func upgradeFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/release/" + name)
	if err == nil && strings.HasSuffix(name, ".gz") {
		var r *gzip.Reader
		if r, err = gzip.NewReader(bytes.NewReader(b)); err == nil {
			b, err = io.ReadAll(r)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// until is a log as it was at a moment.
func until(b []byte, at string) []byte {
	out := []byte{}
	for _, l := range bytes.SplitAfter(b, []byte("\n")) {
		if len(l) > 19 && l[4] == '-' && string(l[:19]) > at {
			break
		}
		out = append(out, l...)
	}
	return out
}

// upgradeDirs puts the logs of a moment where nasd looks for them.
func upgradeDirs(t *testing.T) (dir string) {
	dir = t.TempDir()
	a, b, c := upgradeLogs, dpkgLog, debCache
	upgradeLogs, dpkgLog, debCache = dir, dir+"/dpkg.log", dir+"/archives"
	t.Cleanup(func() { upgradeLogs, dpkgLog, debCache = a, b, c })
	os.MkdirAll(debCache+"/partial", 0o755)
	return
}

func TestReleaseProgress(t *testing.T) {
	dir := upgradeDirs(t)
	mainLog, dpkg := upgradeFile(t, "main.log"), upgradeFile(t, "dpkg.log.gz")
	start := time.Now().Add(-time.Minute)
	at := func(s string) ReleaseProgress {
		os.WriteFile(dir+"/main.log", until(mainLog, "2026-12-29 "+s), 0o644)
		os.WriteFile(dpkgLog, until(dpkg, "2026-12-29 "+s), 0o644)
		p := ReleaseProgress{Started: start}
		readRelease(&p)
		return p
	}
	if p := at("14:02:40"); p.Stage != "prepare" || p.Pct != -1 || p.Total != 0 {
		t.Errorf("prepare: %+v", p)
	}
	if p := at("14:02:50"); p.Stage != "download" || p.Total != 119002214 || p.Done != 0 || p.Pct != 0 {
		t.Errorf("download: %+v", p)
	}
	os.WriteFile(debCache+"/samba_1_amd64.deb", make([]byte, 50_000_000), 0o644)
	os.WriteFile(debCache+"/partial/perl_1_amd64.deb", make([]byte, 9_501_107), 0o644)
	os.WriteFile(debCache+"/partial/lock", make([]byte, 500), 0o644)
	if p := at("14:02:50"); p.Done != 59501107 || p.Pct != 50 || p.Doing == "" {
		t.Errorf("half of the download: %+v", p)
	}
	last, seen := -1, 0
	for s := time.Date(2026, 12, 29, 14, 3, 1, 0, time.UTC); s.Hour() == 14 && s.Minute() < 5; s = s.Add(3 * time.Second) {
		p := at(s.Format("15:04:05"))
		if p.Stage != "install" || p.Pct < last || p.Pct > 100 || p.Done > p.Unpacked || p.Unpacked > p.Total {
			t.Fatalf("%s after %d%%: %+v", s.Format("15:04:05"), last, p)
		}
		if p.Pct > last {
			seen++
		}
		last = p.Pct
	}
	if last != 100 || seen < 15 {
		t.Errorf("install ended at %d%% in %d steps", last, seen)
	}
	if p := at("23:00:00"); p.Stage != "cleanup" || p.Total == 0 || p.Done != p.Total || p.Pct != 100 {
		t.Errorf("cleanup: %+v", p)
	}
	// dpkg.log can begin anew at midnight.
	os.WriteFile(dpkgLog+".1", until(dpkg, "2026-12-29 14:04:00"), 0o644)
	os.WriteFile(dpkgLog, dpkg[len(until(dpkg, "2026-12-29 14:04:00")):], 0o644)
	os.WriteFile(dir+"/main.log", until(mainLog, "2026-12-29 14:05:00"), 0o644)
	p := ReleaseProgress{Started: start}
	if readRelease(&p); p.Pct != 100 {
		t.Errorf("two files: %+v", p)
	}
	// The files of an earlier attempt tell nothing about this one.
	p = ReleaseProgress{Started: time.Now().Add(time.Hour)}
	if readRelease(&p); p.Stage != "prepare" || p.Total != 0 || !p.Active.Equal(p.Started) {
		t.Errorf("old files: %+v", p)
	}
}

func TestReleaseRefused(t *testing.T) {
	u := parseUpgrade(upgradeFile(t, "abort.log"))
	if u.Stage != "prepare" || !strings.Contains(strings.Join(u.Errors, "\n"), "unified cgroupv2") || strings.Contains(strings.Join(u.Errors, "\n"), "AptClone") {
		t.Errorf("%+v", u)
	}
}

func TestTidyLog(t *testing.T) {
	s := tidyLog(string(upgradeFile(t, "output.gz")), 1e6)
	for _, bad := range []string{"\r", "\x1b", "95%"} {
		if strings.Contains(s, bad) {
			t.Errorf("%q is left", bad)
		}
	}
	for _, want := range []string{"Setting up samba", "files and directories currently installed.)"} {
		if !strings.Contains(s, want) {
			t.Errorf("%q is missing", want)
		}
	}
	for in, want := range map[string]string{
		"Err:1 http://joe:pa%40ss@proxy.example:3128 x":  "Err:1 http://…@proxy.example:3128 x",
		"DB_PASSWORD=abc other":                          "DB_PASSWORD=… other",
		`api-key: "a b c" end`:                           "api-key: … end",
		"Setting up passwd (1:4.17) ...":                 "Setting up passwd (1:4.17) ...",
		"Unpacking libsecret-1-0:amd64 (0.21) over (0) ": "Unpacking libsecret-1-0:amd64 (0.21) over (0)",
		"10%\r20%\rdone\r":                               "done",
		"\x1b[0;1mhi\x1b[0m":                             "hi",
	} {
		if got := tidyLog(in, 5); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	if got := tidyLog("1\n2\n\n3\n", 2); got != "2\n3" {
		t.Errorf("last lines: %q", got)
	}
}

func TestKeepReleaseLog(t *testing.T) {
	dir := upgradeDirs(t)
	old := stateDir
	stateDir = t.TempDir()
	defer func() { stateDir = old }()
	os.WriteFile(filepath.Join(dir, "main.log"), upgradeFile(t, "abort.log"), 0o644)
	if keepReleaseLog(time.Now().Add(-time.Minute)) {
		t.Error("a refused upgrade changed nothing")
	}
	b, _ := os.ReadFile(releaseLog())
	if !strings.Contains(string(b), "cgroupv2") {
		t.Errorf("the reason is not kept: %q", b)
	}
	os.WriteFile(filepath.Join(dir, "main.log"), until(upgradeFile(t, "main.log"), "2026-12-29 14:03:30"), 0o644)
	os.WriteFile(dpkgLog, until(upgradeFile(t, "dpkg.log.gz"), "2026-12-29 14:03:30"), 0o644)
	if !keepReleaseLog(time.Now().Add(-time.Minute)) {
		t.Error("an upgrade that stopped halfway changed packages")
	}
}

func TestBusyNow(t *testing.T) {
	old := upgradeCPU
	upgradeCPU = t.TempDir() + "/cpu.stat"
	defer func() { upgradeCPU = old }()
	now := time.Now()
	if busyNow(now) {
		t.Error("no such unit")
	}
	for i, x := range []struct {
		after, usec string
		busy        bool
	}{{"0s", "5000000", false}, {"3s", "8000000", true}, {"33s", "8000100", true}, {"70s", "8000200", false}, {"130s", "9000000", false}, {"300s", "19000000", true}} {
		os.WriteFile(upgradeCPU, []byte("usage_usec "+x.usec+"\nuser_usec 1\n"), 0o644)
		d, _ := time.ParseDuration(x.after)
		if got := busyNow(now.Add(d)); got != x.busy {
			t.Errorf("%d: %v", i, got)
		}
	}
}
