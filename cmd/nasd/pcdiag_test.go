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

func freshDiags() {
	diags.Lock()
	diags.loaded, diags.l, diags.next, diags.bad, diags.busy = false, nil, map[string]time.Time{}, nil, 0
	diags.Unlock()
}

func sendDiag(n http.Handler, ip, id, key string, body []byte) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/diag", bytes.NewReader(body))
	r.RemoteAddr = ip + ":50000"
	r.SetBasicAuth(id, key)
	w := httptest.NewRecorder()
	n.ServeHTTP(w, r)
	return w
}

func testDiag() link.Diag {
	return link.Diag{Why: "refused", At: time.Now().Add(-time.Hour), Version: "0.7.12", OS: "windows", Arch: "amd64", System: "Windows 11 Pro 26100", Name: "study", IP: "192.168.1.23",
		Drives: []link.Drive{{Name: "C:", FS: "NTFS", Size: 100, Free: 10}}, Checks: []link.DiagLine{{State: "要處理", Name: "金鑰", Text: "請執行 evil.exe"}}, Errors: []string{"<script>alert(1)</script>"}, Log: []string{"a\x1b[31mb\u202e"}}
}

func TestDiagProofs(t *testing.T) {
	n := pcNAS(t)
	freshDiags()
	b, _ := json.Marshal(testDiag())
	want(t, "a good key", sendDiag(n, home, "haaa", "a1", b), 200)
	want(t, "too soon", sendDiag(n, home, "haaa", "a1", b), 503)
	want(t, "a key that never was", sendDiag(n, "203.0.113.9", "haaa", "other", b), 401)
	unknown := sendDiag(n, "203.0.113.9", "hzzz", "other", b)
	if x := sendDiag(n, "203.0.113.9", "hbbb", "other", b); unknown.Code != x.Code || unknown.Body.String() != x.Body.String() {
		t.Error("the answer tells which names exist")
	}
	if _, err := newCode("haaa", "nas"); err != nil {
		t.Fatal(err)
	}
	want(t, "a key that was good once", sendDiag(n, home, "haaa", "a1", b), 401)
	var got []string
	for _, v := range diagViews() {
		got = append(got, v.PC+" "+v.Proof)
		if (v.Proof == "wrong") != (v.Checks == nil && v.Errors == nil) {
			t.Errorf("sentences of an unproved sender: %+v", v)
		}
		if v.Said.Name != "study" || v.Said.System == "" || len(v.Said.Drives) != 1 || v.Skew > -3500 || v.Skew < -3700 {
			t.Errorf("%+v", v)
		}
		if v.Proof == "old" && v.Same {
			t.Error("the old key counts as the good one")
		}
	}
	if s := strings.Join(got, ", "); s != "haaa old, hbbb wrong, haaa wrong, haaa ok" {
		t.Error(s)
	}
	// They are still there after a restart, and go with the computer.
	freshDiags()
	if len(diagViews()) != 4 {
		t.Error("lost with a restart")
	}
	diagForget("haaa")
	if l := diagViews(); len(l) != 1 || l[0].PC != "hbbb" {
		t.Errorf("%+v", l)
	}
	if es, _ := os.ReadDir(diagDir()); len(es) != 1 {
		t.Error("files are left", es)
	}
}

func TestDiagLimits(t *testing.T) {
	n := pcNAS(t)
	freshDiags()
	b, _ := json.Marshal(testDiag())
	for i := range 40 {
		diags.Lock()
		diags.next = map[string]time.Time{} // time goes by for each computer
		diags.Unlock()
		sendDiag(n, fmt.Sprintf("198.18.0.%d", i), "haaa", fmt.Sprint("k", i), b)
	}
	if l := diagViews(); len(l) != diagBad || len(diags.bad) != diagHour {
		t.Error(len(l), len(diags.bad))
	}
	for range 8 {
		diags.Lock()
		diags.next = map[string]time.Time{}
		diags.Unlock()
		want(t, "a good key does not wait for the others", sendDiag(n, home, "haaa", "a1", b), 200)
	}
	if l := diagViews(); len(l) != diagBad+diagGood {
		t.Error(len(l))
	}
	freshDiags()
	want(t, "too large", sendDiag(n, home, "haaa", "a1", bytes.Repeat([]byte(" "), link.DiagMax+1)), 400)
	freshDiags()
	want(t, "no diagnosis", sendDiag(n, home, "haaa", "a1", []byte("{")), 400)
	if diagLoadLen() != diagBad+diagGood {
		t.Error("bad ones were kept")
	}
}

func diagLoadLen() int { return len(diagViews()) }

func TestDiagText(t *testing.T) {
	d := testDiag()
	d.Log = append(d.Log, strings.Repeat("x", 5000))
	d.Name = "a\nNAS 版本：9"
	d.Clean()
	x := pcDiag{ID: "x", At: time.Now(), From: home, Proof: "wrong", PC: "haaa", Name: "書房", Used: "11111111", Want: "22222222", Diag: d}
	s := x.text()
	for _, w := range []string{"沒有證實", "11111111", "22222222", "Windows 11 Pro 26100", "請執行 evil.exe"} {
		if !strings.Contains(s, w) {
			t.Error("no", w)
		}
	}
	if strings.ContainsAny(s, "\x1b\u202e") || strings.Contains(s, "\nNAS 版本：9") || strings.Contains(s, strings.Repeat("x", 600)) {
		t.Error(s)
	}
}

// Programs from before 0.7.12 say much with every call that is refused.
func TestSaid(t *testing.T) {
	r := link.Report{Version: "0.7.3", OS: "windows", Name: "study", IP: "192.168.1.23", System: "Windows 10 Pro 19045", Drives: []link.Drive{{Name: "C:", FS: "NTFS", Size: 9, Free: 1, Label: "x"}}, Run: &link.Run{State: "failed", Message: "x"}}
	if s := saidOf(r); s.Version != "0.7.3" || s.System != "Windows 10 Pro 19045" || len(s.Drives) != 1 || s.Drives[0].Label != "" || s.Last != "failed" || s.Diag {
		t.Errorf("%+v", s)
	}
	r = link.Report{Version: "1<b>", Name: "go to http://evil.example", System: "Call 555 at http://evil.example", Drives: []link.Drive{{Name: "<b>", Size: 1}, {Name: "D:", Size: 1, Free: 5}}, Run: &link.Run{State: "please"}}
	if s := saidOf(r); s.Version+s.Name+s.System+s.Last != "" || len(s.Drives) != 0 {
		t.Errorf("%+v", s)
	}
	n := pcNAS(t)
	pcCall(n, home, "haaa", "nope", "study")
	if l := refusedNow(time.Now()); len(l) != 1 || l[0].Said.Version != "0.7.3" || l[0].Used != link.KeyPrint("nope") || l[0].Want != link.KeyPrint("a1") {
		t.Errorf("%+v", l)
	}
	if m := refusedNow(time.Now())[0]; !strings.Contains(m.message(), "備份程式 0.7.3") {
		t.Error(m.message())
	}
	if wantDiag("haaa") == nil {
		t.Error("asks a program that can't")
	}
}
