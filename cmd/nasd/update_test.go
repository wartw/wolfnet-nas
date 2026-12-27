package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// A small release server stands in for GitHub.
func TestToolInstall(t *testing.T) {
	if _, err := exec.LookPath("dpkg-deb"); err != nil {
		t.Skip("needs dpkg-deb")
	}
	dir := t.TempDir()
	script := func(v string) string { return "#!/bin/sh\necho tool v" + v + "\n" }
	deb := func(says string) []byte {
		root := t.TempDir()
		os.MkdirAll(root+"/DEBIAN", 0o755)
		os.MkdirAll(root+"/usr/bin", 0o755)
		os.WriteFile(root+"/DEBIAN/control", []byte("Package: tool\nVersion: 1\nArchitecture: amd64\nMaintainer: x <x@example.com>\nDescription: x\n"), 0o644)
		os.WriteFile(root+"/usr/bin/tool", []byte(script(says)), 0o755)
		if out, err := exec.Command("dpkg-deb", "-b", root, dir+"/x.deb").CombinedOutput(); err != nil {
			t.Fatal(string(out))
		}
		b, _ := os.ReadFile(dir + "/x.deb")
		return b
	}
	files := map[string][]byte{}
	add := func(v string, b []byte, sumOf []byte) {
		files["/o/tool/releases/download/v"+v+"/tool.deb"] = b
		files["/o/tool/releases/download/v"+v+"/sums"] = []byte(fmt.Sprintf("%x  tool.deb\n", sha256.Sum256(sumOf)))
	}
	good := deb("1.1.0")
	add("1.1.0", good, good)
	add("1.2.0", good, []byte("something else"))
	add("1.3.0", good, good) // still says 1.1.0
	next := deb("1.4.0")
	add("1.4.0", next, next)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/o/tool/releases/latest" {
			http.Redirect(w, r, "/o/tool/releases/tag/v1.4.0", http.StatusFound)
		} else if b, ok := files[r.URL.Path]; ok {
			w.Write(b)
		} else {
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	b0, p0 := releaseBase, releaseProto
	defer func() { releaseBase, releaseProto = b0, p0 }()
	releaseBase, releaseProto = srv.URL+"/", "=http"

	os.Mkdir(dir+"/bin", 0o755)
	bin := dir + "/bin/tool"
	os.WriteFile(bin, []byte(script("1.0.0")), 0o755)
	var after error
	starts := 0
	tl := tool{"tool", "o/tool", "sums", func(string) string { return "tool.deb" }, toolVersion, func() error { starts++; return after }}
	if v, err := tl.latest(); v != "1.4.0" || err != nil {
		t.Fatal(v, err)
	}
	is := func(want string) {
		t.Helper()
		if v := toolVersion(bin); v != want {
			t.Errorf("version %s, want %s", v, want)
		}
	}
	if err := tl.install(bin, "1.1.0"); err != nil {
		t.Fatal(err)
	}
	is("1.1.0")
	for _, v := range []string{"1.2.0", "1.3.0"} {
		if err := tl.install(bin, v); err == nil || errors.Is(err, errFetch) {
			t.Error(v, err)
		}
		is("1.1.0")
	}
	if err := tl.install(bin, "9.9.9"); !errors.Is(err, errFetch) {
		t.Error("a failed download must be tried again later:", err)
	}
	after, starts = errors.New("does not start"), 0
	if err := tl.install(bin, "1.4.0"); err == nil || starts != 2 {
		t.Error(err, starts)
	}
	is("1.1.0")
	if l, _ := filepath.Glob(dir + "/update-*"); len(l) > 0 {
		t.Error("left behind", l)
	}
}

func TestRebootTime(t *testing.T) {
	at := func(s string) time.Time { x, _ := time.Parse("2006-01-02 15:04", s); return x } // 2026-12-27 is a Sunday
	for _, c := range []struct {
		conf UpdateConf
		at   string
		up   time.Duration
		want bool
	}{
		{UpdateConf{}, "2026-12-27 04:30", 2 * time.Hour, true},
		{UpdateConf{}, "2026-12-27 05:00", 2 * time.Hour, false},
		{UpdateConf{}, "2026-12-27 04:30", 10 * time.Minute, false}, // no restart loop
		{UpdateConf{NoReboot: true}, "2026-12-27 04:30", 2 * time.Hour, false},
		{UpdateConf{Hour: 2, Day: 7}, "2026-12-27 02:00", 2 * time.Hour, true},
		{UpdateConf{Hour: 2, Day: 1}, "2026-12-27 02:00", 2 * time.Hour, false},
		{UpdateConf{Hour: 2, Day: 1}, "2026-12-28 02:00", 2 * time.Hour, true},
	} {
		if got := c.conf.rebootNow(at(c.at), c.up); got != c.want {
			t.Errorf("%+v at %s: %v", c.conf, c.at, got)
		}
	}
}
