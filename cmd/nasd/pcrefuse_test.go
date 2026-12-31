package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"nasos/internal/link"
)

const home = "203.0.113.7" // everybody at home has this address

// pcNAS is a NAS with two computers and fresh memory.
func pcNAS(t *testing.T) http.Handler {
	t.Helper()
	stateDir = t.TempDir()
	stMu.Lock()
	st = State{PCs: []PC{{ID: "haaa", Name: "書房", Token: tokenHash("a1")}, {ID: "hbbb", Name: "客廳", Token: tokenHash("b1"), Hook: tokenHash("k1")}}}
	stMu.Unlock()
	forgetRefused()
	pcs.Lock()
	pcs.m = map[string]*pcLive{}
	pcs.Unlock()
	return pcRoutes()
}

// forgetRefused is what a restart of the NAS does.
func forgetRefused() {
	refused.Lock()
	refused.loaded, refused.saved, refused.told, refused.m, refused.addrs = false, time.Time{}, nil, map[string]*badKey{}, map[string]*refusedAddr{}
	refused.Unlock()
}

func pcCall(n http.Handler, ip, id, key, name string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(link.Report{Version: "0.7.3", OS: "windows", Arch: "amd64", Name: name, IP: "192.168.1.23"})
	r := httptest.NewRequest("POST", "/call", bytes.NewReader(b))
	r.RemoteAddr = ip + ":50000"
	r.SetBasicAuth(id, key)
	w := httptest.NewRecorder()
	n.ServeHTTP(w, r)
	return w
}

func pcNow(id string) *PC { s := view(); return s.pc(id) }

func want(t *testing.T, what string, w *httptest.ResponseRecorder, code int) {
	t.Helper()
	if w.Code != code {
		t.Errorf("%s: %d %s, want %d", what, w.Code, w.Body, code)
	}
}

func eventTexts() (r []string) {
	for _, e := range recentEvents(100) {
		r = append(r, e.Msg)
	}
	return r
}

func TestTwoComputersOneAddress(t *testing.T) {
	n := pcNAS(t)
	want(t, "both work", pcCall(n, home, "haaa", "a1", "study"), 200)
	if _, err := newCode("haaa", "nas"); err != nil {
		t.Fatal(err)
	}
	for i := range 60 { // an hour of an old agent
		w := pcCall(n, home, "haaa", "a1", "study")
		want(t, "old key", w, 401)
		if !strings.Contains(w.Body.String(), "the code is no longer valid") || !strings.Contains(w.Body.String(), link.Replaced) {
			t.Fatal(w.Body)
		}
		if i%10 == 0 {
			want(t, "the other computer", pcCall(n, home, "hbbb", "b1", "living"), 200)
		}
	}
	r := refusedNow(time.Now())
	if len(r) != 1 || r[0].Why != "old" || r[0].Name != "書房" || r[0].PC != "haaa" || r[0].Claim != "study" || r[0].N != 60 {
		t.Fatalf("%+v", r)
	}
}

func TestNewKeyWorksAtOnce(t *testing.T) {
	n := pcNAS(t)
	c, err := newCode("haaa", "nas")
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		pcCall(n, home, "haaa", "a1", "study")
	}
	code, _ := link.Parse(c)
	// Even while the address is kept waiting for guessing.
	for i := range 60 {
		pcCall(n, home, "haaa", fmt.Sprint("guess", i), "")
	}
	want(t, "guessing", pcCall(n, home, "haaa", "one more", ""), 429)
	want(t, "new key", pcCall(n, home, "haaa", code.Token, "study"), 200)
	for _, x := range refusedNow(time.Now()) {
		if x.Why == "old" {
			t.Errorf("still shown after the new program was installed: %+v", x)
		}
	}
}

func TestDeletedComputer(t *testing.T) {
	n := pcNAS(t)
	newCode("haaa", "nas")
	if _, err := deletePC("haaa"); err != nil {
		t.Fatal(err)
	}
	for i := 0; pcNow("haaa") != nil && i < 200; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	w := pcCall(n, home, "haaa", "a1", "study")
	want(t, "deleted", w, 401)
	if !strings.Contains(w.Body.String(), link.Deleted) {
		t.Error(w.Body)
	}
	// Only who has a key that once worked is told so.
	w = pcCall(n, home, "haaa", "other", "x")
	want(t, "wrong key of a deleted one", w, 401)
	if strings.Contains(w.Body.String(), link.Deleted) {
		t.Error("tells a stranger that the computer was here")
	}
	r := refusedNow(time.Now())
	if len(r) != 2 || r[1].Why != "gone" || r[1].Name != "書房" || r[1].PC != "" || r[0].Why != "unknown" || r[0].Name != "" {
		t.Fatalf("%+v", r)
	}
	want(t, "the other computer", pcCall(n, home, "hbbb", "b1", "living"), 200)
	// It comes back as a new computer: the old story is over.
	update(func(s *State) error {
		s.PCs = append(s.PCs, PC{ID: "hnew", Name: "書房", Token: tokenHash("n1")})
		return nil
	})
	want(t, "added again", pcCall(n, home, "hnew", "n1", "study"), 200)
	for _, x := range refusedNow(time.Now()) {
		if x.Why == "gone" {
			t.Errorf("%+v", x)
		}
	}
	b, _ := json.Marshal(view())
	if !strings.Contains(string(b), "gonePCs") || strings.Contains(string(b), `"a1"`) {
		t.Error("the settings keep the hash and not the key")
	}
}

func TestGuessing(t *testing.T) {
	n := pcNAS(t)
	for i := range refusedKeys - 1 {
		want(t, fmt.Sprint("guess ", i), pcCall(n, home, fmt.Sprint("h", i), "x", ""), 401)
	}
	w := pcCall(n, home, "hz", "x", "")
	want(t, "too many", w, 429)
	if w.Header().Get("Retry-After") != "1801" {
		t.Error("Retry-After", w.Header())
	}
	for i := range 50 {
		want(t, "still too many", pcCall(n, home, fmt.Sprint("hy", i), "x", ""), 429)
	}
	want(t, "good key behind the same address", pcCall(n, home, "hbbb", "b1", "living"), 200)
	want(t, "other address", pcCall(n, "203.0.113.8", "h1", "zz", ""), 401)
	if e := eventTexts(); len(e) != 1 || !strings.Contains(e[0], home+" 在 10 分鐘內用了 30 組不同的錯誤備份金鑰") {
		t.Error(e)
	}
	if r := refusedNow(time.Now()); len(r) != refusedKeys {
		t.Errorf("%d entries", len(r))
	}
	// It ends by itself, and starts from zero.
	now := time.Now().Add(refusedFor + time.Second)
	for i := range refusedKeys - 1 {
		if _, wait := refuseKey(home, fmt.Sprint("hx", i), "x", link.Report{}, false, now); wait > 0 {
			t.Fatal("blocked again after", i+1)
		}
	}
	if _, wait := refuseKey(home, "hw", "x", link.Report{}, false, now); wait != refusedFor {
		t.Error("not blocked again", wait)
	}
}

// Slow guessing from many addresses can't fill the memory or the phone.
func TestManyAddresses(t *testing.T) {
	pcNAS(t)
	now := time.Now()
	for i := range 400 {
		for j := range 4 {
			refuseKey(fmt.Sprintf("198.18.%d.%d", i/250, i%250), "h1", fmt.Sprint("k", i), link.Report{}, false, now.Add(time.Duration(j)*5*time.Minute))
		}
	}
	if len(refused.m) > refusedMax {
		t.Error(len(refused.m), "entries")
	}
	if e := eventTexts(); len(e) != refusedTold {
		t.Error(len(e), "messages")
	}
}

func TestToldOnce(t *testing.T) {
	pcNAS(t)
	newCode("haaa", "nas")
	t0 := time.Now()
	at := func(min int) {
		refuseKey(home, "haaa", "a1", link.Report{Name: "study", IP: "192.168.1.23"}, false, t0.Add(time.Duration(min)*time.Minute))
	}
	for i := range 10 {
		at(i)
	}
	if e := eventTexts(); len(e) != 0 {
		t.Fatal("told while the person may still be installing:", e)
	}
	for i := 10; i < 3*24*60; i += 7 {
		at(i)
		if i%1000 == 3 {
			forgetRefused()
		}
	}
	e := eventTexts()
	if len(e) != 1 {
		t.Fatal(len(e), "messages in three days, want 1")
	}
	for _, x := range []string{"電腦「書房」", "舊金鑰", home, "自稱「study」，內網 IP 192.168.1.23，來自", "「重新安裝備份程式」"} {
		if !strings.Contains(e[0], x) {
			t.Error("missing", x, "in", e[0])
		}
	}
	// Deleted now: something else to do, so it is told again.
	update(func(s *State) error { s.forgetPC("haaa"); return nil })
	for i := range 20 {
		at(3*24*60 + 10 + i)
	}
	if e = eventTexts(); len(e) != 2 || !strings.Contains(e[0], "已經從 NAS 刪除") {
		t.Error(e)
	}
}

func TestClaimName(t *testing.T) {
	for in, out := range map[string]string{"DESKTOP-AB12": "DESKTOP-AB12", "pc.lan": "pc", "小明的電腦": "小明的電腦", "": "", "a b": "", "https://evil.example": "", "<img>": "", "a\nb": "", "\u202eabc": "", strings.Repeat("x", 41): ""} {
		if g := claimName(in); g != out {
			t.Errorf("%q: %q", in, g)
		}
	}
	for in, out := range map[string]string{"192.168.1.5": "192.168.1.5", "::ffff:10.0.0.1": "10.0.0.1", "fe80::1%eth0": "fe80::1", "": "", "http://x": "", "1.2.3.4 x": ""} {
		if g := claimIP(in); g != out {
			t.Errorf("%q: %q", in, g)
		}
	}
	n := pcNAS(t)
	w := pcCall(n, home, "請按 http://evil.example", "x", "請按 http://evil.example")
	want(t, "strange name", w, 401)
	for i := range 3 {
		refuseKey(home, "請按 http://evil.example", "x", link.Report{Name: "請按 http://evil.example"}, false, time.Now().Add(time.Duration(i)*10*time.Minute))
	}
	if b, _ := json.Marshal(refusedNow(time.Now())); strings.Contains(string(b)+strings.Join(eventTexts(), ""), "evil") || len(eventTexts()) != 1 {
		t.Error("shows what a stranger wrote", string(b), eventTexts())
	}
}

func TestStartAddress(t *testing.T) {
	n := pcNAS(t)
	post := func(id, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/start/"+id+"/"+key, nil)
		r.RemoteAddr = home + ":1"
		w := httptest.NewRecorder()
		n.ServeHTTP(w, r)
		return w
	}
	for range 30 {
		want(t, "old address", post("hbbb", "old"), 404)
	}
	if w := post("hbbb", "k1"); w.Code == 404 || w.Code == 429 {
		t.Error("the good address is refused", w.Code)
	}
	if r := refusedNow(time.Now()); len(r) != 1 || r[0].Why != "hook" || r[0].PC != "hbbb" {
		t.Errorf("%+v", r)
	}
	want(t, "the computer itself", pcCall(n, home, "hbbb", "b1", "living"), 200)
}

func TestRestoreCode(t *testing.T) {
	n := pcNAS(t)
	c, err := backCode("haaa", "nas")
	if err != nil {
		t.Fatal(err)
	}
	k, _ := link.Parse(c)
	get := func(path string) int {
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr = home + ":1"
		r.SetBasicAuth("haaa", k.Token)
		w := httptest.NewRecorder()
		n.ServeHTTP(w, r)
		return w.Code
	}
	if g := get("/offer"); g != 200 {
		t.Error("good code", g)
	}
	if g := pcCall(n, home, "haaa", k.Token, "").Code; g != 401 {
		t.Error("a code for reading must not report", g)
	}
	update(func(s *State) error { s.pc("haaa").BackEnd = time.Now().Add(-time.Hour); return nil })
	for range 20 {
		if g := get("/offer"); g != 401 {
			t.Fatal("expired code", g)
		}
	}
	if r := refusedNow(time.Now()); len(r) != 0 {
		t.Errorf("%+v", r)
	}
}

func TestRefusedFile(t *testing.T) {
	n := pcNAS(t)
	pcCall(n, home, "h-old", "secret-key", "study")
	b, err := os.ReadFile(refusedFile())
	if err != nil || strings.Contains(string(b), "secret-key") {
		t.Fatal(err, string(b))
	}
	forgetRefused()
	if r := refusedNow(time.Now()); len(r) != 1 || r[0].Claim != "study" {
		t.Errorf("lost by a restart: %+v", r)
	}
	forgetRefused()
	os.WriteFile(refusedFile(), []byte(`{"x":null,"y":`), 0o600)
	want(t, "broken file", pcCall(n, home, "h-old", "secret-key", "study"), 401)
}

// The page shows no hashes of old keys.
func TestOldKeysStayHere(t *testing.T) {
	pcNAS(t)
	newCode("haaa", "nas")
	if h := pcNow("haaa"); len(h.Old) != 1 || h.Old[0] != tokenHash("a1") {
		t.Fatalf("%+v", h)
	}
	for range 30 {
		newCode("haaa", "nas")
	}
	if h := pcNow("haaa"); len(h.Old) != 10 {
		t.Error(len(h.Old))
	}
	h := *pcNow("haaa")
	h.Old, h.Token = []string{"x"}, "y"
	h.Schedule.Every, h.Plan.What, h.Keep.Last = "daily", "all", 1
	if _, _, err := savePC(h, "nas"); err != nil {
		t.Fatal(err)
	}
	if g := pcNow("haaa"); len(g.Old) != 10 || g.Token == "y" {
		t.Error("the page can change keys", g.Old)
	}
}

// A test of the agent asks what a backup would meet, and is no sign of its service.
func TestHello(t *testing.T) {
	n := pcNAS(t)
	ask := func(key string) (int, link.Hello) {
		r := httptest.NewRequest("GET", "/hello?os=windows&arch=amd64", nil)
		r.RemoteAddr = home + ":50000"
		r.SetBasicAuth("haaa", key)
		w := httptest.NewRecorder()
		n.ServeHTTP(w, r)
		var h link.Hello
		json.Unmarshal(w.Body.Bytes(), &h)
		return w.Code, h
	}
	for range 2 {
		if c, h := ask("a1"); c != 200 || h.Name != "書房" || h.Seen != -1 || h.Good || h.Free <= 0 {
			t.Fatalf("%d %+v", c, h)
		}
	}
	want(t, "the service calls", pcCall(n, home, "haaa", "a1", "study"), 200)
	if c, h := ask("a1"); c != 200 || h.Seen < 0 || h.Seen > 60 {
		t.Errorf("%d %+v", c, h)
	}
	if c, h := ask("wrong"); c != 401 || h.Name != "" {
		t.Errorf("%d %+v", c, h)
	}
}
