package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A stand-in for ubuntu.com: 45 flaws, and a list of answers that go wrong.
type fakeCVE struct {
	sync.Mutex
	total int
	fail  []string // one for each request, "" is a good answer
	asked []string
}

func (f *fakeCVE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f.Lock()
	f.asked = append(f.asked, q.Get("offset"))
	how := ""
	if len(f.fail) > 0 {
		how, f.fail = f.fail[0], f.fail[1:]
	}
	f.Unlock()
	switch how {
	case "504":
		w.WriteHeader(504)
		fmt.Fprint(w, "<html><h1>504 Gateway Time-out</h1></html>")
		return
	case "slow":
		time.Sleep(300 * time.Millisecond)
		return
	case "html":
		fmt.Fprint(w, "<html>")
		return
	case "error":
		fmt.Fprint(w, `{"errors":"x","message":"Invalid payload"}`)
		return
	case "empty":
		fmt.Fprintf(w, `{"total_results":%d,"cves":[]}`, f.total)
		return
	}
	if q.Get("version") != "noble" || q.Get("priority") != "critical" || !slices.Equal(q["status"], []string{"needed", "pending"}) {
		w.WriteHeader(422)
		return
	}
	off, _ := strconv.Atoi(q.Get("offset"))
	cves := []any{}
	for i := off; i < min(off+20, f.total); i++ {
		st := []string{"needed", "pending", "released"}[i%3]
		status := func(rel, s string) any { return map[string]string{"release_codename": rel, "status": s} }
		cves = append(cves, map[string]any{"id": fmt.Sprintf("CVE-2026-%04d", i), "packages": []any{
			map[string]any{"name": "linux", "statuses": []any{status("jammy", "needed"), status("noble", st)}},
			map[string]any{"name": "not-here", "statuses": []any{status("noble", "needed")}},
		}})
	}
	json.NewEncoder(w).Encode(map[string]any{"total_results": f.total, "cves": cves})
}

func cveServer(t *testing.T, total int, fail ...string) *fakeCVE {
	f := &fakeCVE{total: total, fail: fail}
	srv := httptest.NewServer(f)
	u, ws, p, h := cveURL, cveWaits, cvePause, cveHTTP
	cveURL, cveWaits, cvePause = srv.URL, []time.Duration{1, 1, 1}, 0
	cveHTTP = http.Client{Timeout: 100 * time.Millisecond}
	t.Cleanup(func() { srv.Close(); cveURL, cveWaits, cvePause, cveHTTP = u, ws, p, h })
	return f
}

func newRound() *cveRound {
	return &cveRound{code: "noble", start: time.Now(), seen: map[string][]string{}}
}

var haveLinux = map[string]bool{"linux": true}

func count(l []OpenCVE) (n int) {
	for _, o := range l {
		n += len(o.IDs)
	}
	return
}

func TestCVELookup(t *testing.T) {
	never := func(err error) { t.Error("failed:", err) }
	f, r := cveServer(t, 45), newRound()
	if err := r.finish(never); err != nil {
		t.Fatal(err)
	}
	// 45 flaws, a third of them released, and only linux is installed.
	if l := r.list(haveLinux); len(l) != 1 || l[0].Pkg != "linux" || len(l[0].IDs) != 30 || l[0].IDs[1] != "CVE-2026-0001" {
		t.Error(l)
	}
	if !slices.Equal(f.asked, []string{"0", "20", "40"}) {
		t.Error(f.asked)
	}
	// Nothing open is an answer too.
	cveServer(t, 0)
	if r = newRound(); r.finish(never) != nil || len(r.list(haveLinux)) != 0 {
		t.Error("an empty list")
	}
}

func TestCVEFailures(t *testing.T) {
	for how, want := range map[string]string{"504": "504", "slow": "沒有在時限內", "html": "不完整", "error": "不完整", "empty": "不完整"} {
		// One failure in the middle: the same page again, none twice.
		f, r, said := cveServer(t, 45, "", how), newRound(), []string{}
		if err := r.finish(func(err error) { said = append(said, err.Error()) }); err != nil {
			t.Error(how, err)
		}
		if len(said) != 1 || !strings.Contains(said[0], want) || !slices.Equal(f.asked, []string{"0", "20", "20", "40"}) || count(r.list(haveLinux)) != 30 {
			t.Error(how, said, f.asked)
		}
	}
	// It stays down: a few tries, not more, and the first page is kept.
	f, r := cveServer(t, 45, "", "504", "504", "504", "504"), newRound()
	n := 0
	if err := r.finish(func(error) { n++ }); err == nil || n != 4 || len(f.asked) != 5 || r.off != 20 || count(r.list(haveLinux)) != 14 {
		t.Error(err, n, f.asked, r.off)
	}
	// The next check goes on there.
	f.asked = nil
	if err := r.finish(func(error) {}); err != nil || !slices.Equal(f.asked, []string{"20", "40"}) || count(r.list(haveLinux)) != 30 {
		t.Error(err, f.asked)
	}
	// Not reachable at all.
	cveURL = "http://127.0.0.1:1"
	if _, err := newRound().page(); err == nil || err.Error() != "連不到 ubuntu.com" {
		t.Error(err)
	}
}

func TestCVEListChanged(t *testing.T) {
	f, r := cveServer(t, 45), newRound()
	r.page()
	f.total = 44
	if done, err := r.page(); done || err == nil || r.off != 0 || len(r.seen) != 0 {
		t.Error("goes on with pages that do not fit together")
	}
	if err := r.finish(func(error) {}); err != nil || r.total != 44 || len(r.seen) != 44 {
		t.Error(err, r.total)
	}
}

func TestCVEStatus(t *testing.T) {
	st := func() *UpdateStatus {
		return &UpdateStatus{Open: []OpenCVE{{"linux", []string{"CVE-2026-0001"}}}, OpenAt: time.Now().Add(-time.Hour)}
	}
	s := st()
	if s.dropOldOpen("noble"); len(s.Open) != 1 || s.OpenFor != "noble" {
		t.Error("lost a list that still counts")
	}
	if s.dropOldOpen("noble"); len(s.Open) != 1 {
		t.Error("lost it the second time")
	}
	if s.dropOldOpen("resolute"); len(s.Open) != 0 || !s.OpenAt.IsZero() {
		t.Error("kept the list of the old release")
	}
	s = st()
	s.History = []UpdateItem{{Name: "Ubuntu", From: "24.04", To: "26.04", Time: time.Now()}}
	if s.dropOldOpen("resolute"); len(s.Open) != 0 {
		t.Error("kept a list from before the upgrade")
	}
	m := mergeOpen(st().Open, []OpenCVE{{"linux", []string{"CVE-2026-0002", "CVE-2026-0001"}}, {"curl", []string{"CVE-2026-0003"}}})
	if fmt.Sprint(m) != "[{curl [CVE-2026-0003]} {linux [CVE-2026-0001 CVE-2026-0002]}]" {
		t.Error(m)
	}
}

// The whole way: what the page is told while ubuntu.com is down and afterwards.
func TestCVELookupStatus(t *testing.T) {
	dir, old := stateDir, updates.st
	stateDir = t.TempDir()
	updates.st = UpdateStatus{Open: []OpenCVE{{"curl", []string{"CVE-2025-0009"}}}, OpenAt: time.Now().Add(-time.Hour), OpenFor: "noble"}
	t.Cleanup(func() { stateDir, updates.st, cveNow = dir, old, nil; wasAlerted("cve") })
	alert("cve", "linux", "", "") // as if it was told before: this is not about messages
	have := map[string]bool{"linux": true, "curl": true}
	was := updates.st.OpenAt

	f := cveServer(t, 45, "504", "504", "504", "504")
	lookCVEs("noble", have)
	if s := updateStatus(); count(s.Open) != 1 || !s.OpenAt.Equal(was) || s.OpenPart || !strings.Contains(s.OpenErr, "504") || s.OpenTry.IsZero() || s.Error != "" {
		t.Errorf("nothing found: %+v", s)
	}
	f.Lock()
	f.fail = []string{"", "504", "504", "504", "504"}
	f.Unlock()
	lookCVEs("noble", have)
	if s := updateStatus(); count(s.Open) != 15 || !s.OpenAt.Equal(was) || !s.OpenPart || s.OpenErr == "" {
		t.Errorf("one page found: %+v", s)
	}
	if n := len(recentEvents(10)); n != 0 {
		t.Error("a failed lookup is no message:", n)
	}
	lookCVEs("noble", have)
	if s := updateStatus(); count(s.Open) != 30 || len(s.Open) != 1 || !s.OpenAt.After(was) || s.OpenPart || s.OpenErr != "" || !s.OpenTry.IsZero() {
		t.Errorf("complete: %+v", s)
	}
	if cveNow != nil {
		t.Error("the finished lookup is still there")
	}
}
