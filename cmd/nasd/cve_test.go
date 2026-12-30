package main

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The same form as Ubuntu's file; the priorities come last here, as the order
// is not promised.
const cveSample = `{
"published_at": "2026-12-30T00:02:03.456789+00:00",
"packages": {
 "linux": {"source_versions": {"7.0.0-56.56": {"binary_packages": {"linux-image-7.0.0-56-generic": "7.0.0-56.56"}, "pocket": "security"}},
  "cves": {
   "CVE-2026-0003": {"source_fixed_version": null, "status": "vulnerable"},
   "CVE-2026-0001": {"source_fixed_version": null, "status": "vulnerable"},
   "CVE-2026-0002": {"source_fixed_version": "7.0.0-56.56", "status": "fixed"},
   "CVE-2026-0004": {"source_fixed_version": null, "status": "not-vulnerable"},
   "CVE-2026-0005": {"source_fixed_version": null, "status": "vulnerable"}}},
 "curl": {"source_versions": {}, "cves": {"CVE-2026-0003": {"source_fixed_version": null, "status": "vulnerable"}}},
 "bash": {"source_versions": {}, "cves": {}},
 "not-here": {"source_versions": {}, "cves": {"CVE-2026-0001": {"source_fixed_version": null, "status": "vulnerable"}}}},
"security_issues": {
 "usns": {"USN-1-1": {"title": "x"}},
 "cves": {
  "CVE-2026-0001": {"description": "a \"quoted\" {text}", "ubuntu_priority": "critical", "notes": []},
  "CVE-2026-0002": {"ubuntu_priority": "critical"},
  "CVE-2026-0003": {"ubuntu_priority": "critical"},
  "CVE-2026-0004": {"ubuntu_priority": "critical"},
  "CVE-2026-0005": {"ubuntu_priority": "high"}}}}`

const cveSampleOpen = "[{curl [CVE-2026-0003]} {linux [CVE-2026-0001 CVE-2026-0003]}]"

var haveSome = map[string]bool{"linux": true, "curl": true, "bash": true}

// A stand-in for Canonical's server. how says what goes wrong.
type fakeCVE struct {
	sync.Mutex
	body, tag, how string
	asked          []string // the ETag of each request
}

func (f *fakeCVE) set(how string) { f.Lock(); f.how = how; f.Unlock() }

func (f *fakeCVE) seen() []string {
	f.Lock()
	defer f.Unlock()
	a := f.asked
	f.asked = nil
	return a
}

func (f *fakeCVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.Lock()
	defer f.Unlock()
	f.asked = append(f.asked, r.Header.Get("If-None-Match"))
	b := []byte(f.body)
	switch f.how {
	case "504", "404":
		n, _ := strconv.Atoi(f.how)
		w.WriteHeader(n)
		return
	case "slow":
		w.Write(b[:20])
		w.(http.Flusher).Flush()
		time.Sleep(400 * time.Millisecond)
		return
	case "cut": // the connection breaks
		w.Header().Set("Content-Length", strconv.Itoa(len(b)))
		w.Write(b[:len(b)/2])
		return
	case "half": // the server has only a part
		b = b[:len(b)/2]
	case "bits":
		b = slices.Clone(b)
		b[len(b)/2] ^= 255
	case "sum": // everything is there, but a check sum at the end is wrong
		b = slices.Clone(b)
		b[len(b)-20] ^= 255
	case "html":
		b = []byte("<html>")
	case "empty":
		b = nil
	case "other":
		b = []byte(`{"published_at":"2026-12-30T00:00:00Z","packages":{},"security_issues":{"cves":{}}}`)
	}
	if f.tag != "" && r.Header.Get("If-None-Match") == f.tag {
		w.WriteHeader(304)
		return
	}
	w.Header().Set("ETag", f.tag)
	w.Write(b)
}

func cveTools(t *testing.T) {
	if _, err := exec.LookPath("bsdcat"); err != nil {
		cveUnpack = []string{"xz", "-dc"}
		t.Cleanup(func() { cveUnpack = []string{"bsdcat"} })
	}
}

func cveServer(t *testing.T, sample string) *fakeCVE {
	cveTools(t)
	c := exec.Command("xz", "-c")
	c.Stdin = strings.NewReader(sample)
	b, err := c.Output()
	if err != nil {
		t.Skip("xz:", err)
	}
	f := &fakeCVE{body: string(b), tag: `"1"`}
	srv := httptest.NewServer(f)
	u, h := cveURL, cveHTTP
	cveURL, cveHTTP = srv.URL+"/com.ubuntu.%s.pkg.json.xz", http.Client{Timeout: 200 * time.Millisecond}
	t.Cleanup(func() { srv.Close(); cveURL, cveHTTP = u, h })
	return f
}

func TestCVEFile(t *testing.T) {
	f := cveServer(t, cveSample+strings.Repeat(" \n", 1<<20)) // more than one piece
	have := func(p string) bool { return haveSome[p] }
	l, err := fetchCVEs("noble", "", have)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(l.Open) != cveSampleOpen || l.Tag != `"1"` || l.Published.Unix() != 1798588923 {
		t.Error(l)
	}
	if _, err := fetchCVEs("noble", `"1"`, have); err != errCVESame {
		t.Error("not told that it is the same:", err)
	}
	for how, want := range map[string]string{
		"504": "回應 504", "404": "沒有提供這個版本", "slow": "沒有在時限內", "cut": "下載漏洞資料時中斷",
		"half": "不完整", "bits": "不完整", "sum": "不完整", "html": "不完整", "empty": "不完整", "other": "不完整",
	} {
		f.set(how)
		if l, err := fetchCVEs("noble", "", have); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v %v", how, l, err)
		}
	}
	cveURL = "http://127.0.0.1:1/%s"
	if _, err := fetchCVEs("noble", "", have); err == nil || err.Error() != "連不到 Ubuntu 的漏洞資料伺服器" {
		t.Error(err)
	}
}

func TestCVERead(t *testing.T) {
	all := func(string) bool { return true }
	for _, bad := range []string{"", "[]", "null", `{"published_at":`, cveSample + "x", cveSample[:len(cveSample)-1],
		strings.Replace(cveSample, `"published_at"`, `"published"`, 1),
		strings.Replace(cveSample, `"packages"`, `"pkgs"`, 1),
		strings.Replace(cveSample, `"security_issues"`, `"issues"`, 1),
		strings.Replace(cveSample, `"cves": {}`, `"cves": []`, 1)} {
		if l, err := readCVEs(strings.NewReader(bad), all); err == nil {
			t.Errorf("took %.60q: %v", bad, l)
		}
	}
	if l, err := readCVEs(strings.NewReader(cveSample+"\n"), all); err != nil || len(l.Open) != 3 {
		t.Error(l, err)
	}
	for _, s := range []string{"2026-12-30T00:02:03Z", "2026-12-30 08:02:03+08:00", "2026-12-30T00:02:03.5", "2026-12-30T00:02:03"} {
		if cveTime(s).Unix() != 1798588923 {
			t.Error(s, cveTime(s))
		}
	}
}

func TestCVEPackages(t *testing.T) {
	const dpkg = `ii |bash|bash
ii |linux-generic-hwe-24.04|linux-meta-hwe-7.0
ii |linux-libc-dev|linux
ii |linux-image-7.0.0-20-generic|linux-signed-hwe-7.0
ii |linux-modules-7.0.0-20-generic|linux-hwe-7.0
ii |linux-image-7.0.0-9-generic|linux-signed-hwe-7.0
ii |linux-image-6.17.0-40-generic|linux-signed-hwe-6.17
ii |linux-modules-6.17.0-40-generic|linux-hwe-6.17
ii |linux-hwe-6.17-headers-6.17.0-40|linux-hwe-6.17
rc |linux-modules-6.14.0-37-generic|linux-hwe-6.14
rc |samba|samba
hi |grub-efi-amd64-signed|grub2-signed
`
	list := func(dpkg, kernel string) string { return fmt.Sprint(slices.Sorted(maps.Keys(usedPkgs(dpkg, kernel)))) }
	const rest = "[bash grub2 grub2-signed linux linux-hwe-7.0 linux-meta-hwe-7.0 linux-signed-hwe-7.0]"
	if l := list(dpkg, "7.0.0-20-generic\n"); l != rest {
		t.Error("a spare kernel counts:", l)
	}
	if l := list(dpkg, "6.17.0-40-generic\n"); !strings.Contains(l, " linux-hwe-6.17 ") || !strings.Contains(l, " linux-hwe-7.0 ") {
		t.Error("before the restart:", l)
	}
	if l := list(dpkg, "6.12-custom"); l != rest {
		t.Error("another kernel:", l)
	}
	if l := list("ii |linux-tools-7.0.0-9|linux\n", ""); l != "[linux]" {
		t.Error("in a container:", l)
	}
}

func TestCVEStatus(t *testing.T) {
	st := func() *UpdateStatus {
		return &UpdateStatus{Open: []OpenCVE{{"linux", []string{"CVE-2026-0001"}}}, OpenAt: time.Now().Add(-time.Hour), OpenPkgs: "a", OpenTag: "b"}
	}
	s := st()
	if s.dropOldOpen("noble"); len(s.Open) != 1 || s.OpenFor != "noble" {
		t.Error("lost a list that still counts")
	}
	if s.dropOldOpen("noble"); len(s.Open) != 1 || s.OpenTag == "" {
		t.Error("lost it the second time")
	}
	if s.dropOldOpen("resolute"); len(s.Open) != 0 || !s.OpenAt.IsZero() || s.OpenTag != "" || s.OpenPkgs != "" {
		t.Error("kept the list of the old release")
	}
	s = st()
	s.History = []UpdateItem{{Name: "Ubuntu", From: "24.04", To: "26.04", Time: time.Now()}}
	if s.dropOldOpen("resolute"); len(s.Open) != 0 {
		t.Error("kept a list from before the upgrade")
	}
}

// The whole way: what the page is told while the server is down and afterwards.
func TestCVELookupStatus(t *testing.T) {
	dir, old := stateDir, updates.st
	stateDir = t.TempDir()
	// As version 0.7.11 left it, with a lookup that did not finish.
	was := time.Now().Add(-time.Hour)
	updates.st = UpdateStatus{Open: []OpenCVE{{"curl", []string{"CVE-2025-0009"}}}, OpenAt: was, OpenFor: "noble", OpenErr: "ubuntu.com 回應 504 Gateway Timeout"}
	t.Cleanup(func() { stateDir, updates.st = dir, old; wasAlerted("cve") })
	alert("cve", "curl,linux", "", "") // as if it was told before: this is not about messages

	f := cveServer(t, cveSample)
	f.set("504")
	lookCVEs("noble", haveSome, false)
	if s := updateStatus(); fmt.Sprint(s.Open) != "[{curl [CVE-2025-0009]}]" || !s.OpenAt.Equal(was) || !strings.Contains(s.OpenErr, "504") || strings.Contains(s.OpenErr, "ubuntu.com") || s.OpenTry.IsZero() || s.Error != "" {
		t.Errorf("down: %+v", s)
	}
	if n := len(recentEvents(10)); n != 0 {
		t.Error("a failed lookup is no message:", n)
	}
	f.set("")
	lookCVEs("noble", haveSome, false) // an hour later
	s := updateStatus()
	if fmt.Sprint(s.Open) != cveSampleOpen || !s.OpenAt.After(was) || s.OpenPub.Unix() != 1798588923 || s.OpenErr != "" || !s.OpenTry.IsZero() {
		t.Errorf("up again: %+v", s)
	}
	f.seen()

	// The next hours need no request; a person who asks gets one.
	lookCVEs("noble", haveSome, false)
	if a := f.seen(); len(a) != 0 {
		t.Error("asked again:", a)
	}
	lookCVEs("noble", haveSome, true)
	if a := f.seen(); !slices.Equal(a, []string{`"1"`}) {
		t.Error("did not say what it has:", a)
	}
	if n := updateStatus(); fmt.Sprint(n.Open) != cveSampleOpen || !n.OpenAt.After(s.OpenAt) || !n.OpenPub.Equal(s.OpenPub) {
		t.Errorf("nothing new: %+v", n)
	}
	// It survives a restart.
	updates.st = UpdateStatus{}
	loadUpdates()
	lookCVEs("noble", haveSome, false)
	if a := f.seen(); len(a) != 0 || fmt.Sprint(updateStatus().Open) != cveSampleOpen {
		t.Error("after a restart:", a)
	}
	// Six hours later.
	setUpdates(func(s *UpdateStatus) { s.OpenAt = time.Now().Add(-cveEvery) })
	lookCVEs("noble", haveSome, false)
	if a := f.seen(); !slices.Equal(a, []string{`"1"`}) {
		t.Error("later:", a)
	}
	// With other packages the list has to be made again.
	lookCVEs("noble", map[string]bool{"linux": true}, false)
	if a := f.seen(); !slices.Equal(a, []string{""}) || fmt.Sprint(updateStatus().Open) != "[{linux [CVE-2026-0001 CVE-2026-0003]}]" {
		t.Error("other packages:", a, updateStatus().Open)
	}
	// And after an upgrade of Ubuntu.
	lookCVEs("resolute", map[string]bool{"linux": true}, false)
	if a := f.seen(); !slices.Equal(a, []string{""}) || updateStatus().OpenFor != "resolute" {
		t.Error("other release:", a)
	}
}

// The real file has more than 100 MB, and some NAS have little memory.
func TestCVEMemory(t *testing.T) {
	r, w := io.Pipe()
	go func() {
		pad := strings.Repeat("x", 2000)
		io.WriteString(w, `{"published_at":"2026-12-30T00:00:00Z","security_issues":{"cves":{"CVE-2026-0":{"ubuntu_priority":"critical"}`)
		for i := range 30000 {
			fmt.Fprintf(w, `,"CVE-2025-%d":{"description":"%s","ubuntu_priority":"low"}`, i, pad)
		}
		io.WriteString(w, `}},"packages":{"bash":{"cves":{}}`)
		for i := range 300 {
			fmt.Fprintf(w, `,"linux-%d":{"cves":{"CVE-2026-0":{"source_fixed_version":null,"status":"vulnerable"}`, i)
			for j := range 2000 {
				fmt.Fprintf(w, `,"CVE-2025-%d":{"source_fixed_version":null,"status":"vulnerable"}`, j)
			}
			io.WriteString(w, `}}`)
		}
		io.WriteString(w, `}}`)
		w.Close()
	}()
	top := peak(func() {
		l, err := readCVEs(r, func(p string) bool { return p == "linux-7" })
		if err != nil || len(l.Open) != 1 || len(l.Open[0].IDs) != 1 {
			t.Error(l, err)
		}
	})
	if t.Logf("%d MB", top); top > 100 { // read at once, it would be over 500
		t.Error("needs too much memory")
	}
}

// peak tells how many MB of memory fn adds at most, garbage included.
func peak(fn func()) uint64 {
	stop, end := make(chan bool), make(chan uint64)
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	base := m.HeapInuse
	go func() {
		top := base
		for {
			select {
			case <-stop:
				end <- (top - base) >> 20
				return
			case <-time.After(20 * time.Millisecond):
				runtime.ReadMemStats(&m)
				top = max(top, m.HeapInuse)
			}
		}
	}()
	fn()
	stop <- true
	return <-end
}

// Only in CI: needs the network. The real files have to stay readable, for
// both releases. That a server does not answer today is no fault of the code.
func TestCVESource(t *testing.T) {
	if os.Getenv("NAS_CHECK_ARCHIVE") == "" {
		t.Skip("NAS_CHECK_ARCHIVE is not set")
	}
	cveTools(t)
	for _, code := range []string{"noble", "resolute"} {
		var l *cveList
		var err error
		start := time.Now()
		top := peak(func() { l, err = fetchCVEs(code, "", func(string) bool { return true }) })
		if err != nil {
			if strings.Contains(err.Error(), "不完整") {
				t.Errorf("%s: %v", code, err)
			} else {
				t.Logf("\n::warning::沒有檢查 %s 的漏洞資料：%v", code, err)
			}
			continue
		}
		ids := map[string][]string{}
		for _, o := range l.Open {
			for _, id := range o.IDs {
				ids[id] = append(ids[id], o.Pkg)
			}
		}
		t.Logf("%s: %d critical without a fix in %d packages, published %s, %v, %d MB, ETag %s", code, len(ids), len(l.Open), l.Published, time.Since(start).Round(time.Second/10), top, l.Tag)
		for _, o := range l.Open {
			t.Logf("  %s %s", o.Pkg, strings.Join(o.IDs, " "))
		}
		if _, err := fetchCVEs(code, l.Tag, nil); err != errCVESame {
			t.Logf("\n::warning::%s 的漏洞資料沒有回應「沒有變動」：%v", code, err)
		}
	}
}
