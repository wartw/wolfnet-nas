package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestPastedAddress(t *testing.T) {
	good := "http://127.0.0.1:53682/?state=abc&code=4%2F0AX&scope=x"
	for _, s := range []string{good, " " + good + "\n", "127.0.0.1:53682/?state=abc&code=4%2F0AX", "http://localhost:53682/?code=4%2F0AX&state=abc"} {
		if q, err := pasted(s, "abc"); err != nil || q.Get("code") != "4/0AX" {
			t.Errorf("%q: %v %v", s, q, err)
		}
	}
	for s, want := range map[string]string{
		"": "請貼上", "4/0AX": "這不是登入後的網址", "https://accounts.google.com/x?state=abc&code=1": "這不是登入後的網址",
		"http://127.0.0.1:53682/?state=old&code=1":              "上一次",
		"http://localhost:53682/?state=abc&error=access_denied": "不同意",
		"http://evil.example/?state=abc&code=1":                 "這不是登入後的網址",
	} {
		if _, err := pasted(s, "abc"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", s, err)
		}
	}
}

func TestLoginGone(t *testing.T) {
	defer func() { goneNow = map[string]bool{} }()
	for _, s := range []string{`couldn't fetch token: invalid_grant: maybe token expired?`, `{"error":"invalid_grant","error_description":"AADSTS700082: The refresh token has expired due to inactivity."}`, "expired_access_token/", `oauth2: "invalid_client" "The OAuth client was not found."`} {
		if loginGone("a", s); !needsLogin("a") {
			t.Errorf("missed: %s", s)
		}
		if !loginGone("a", "") || needsLogin("a") {
			t.Error("a login that works again is still called gone")
		}
	}
	for _, s := range []string{"dial tcp: lookup www.googleapis.com: no such host", "googleapi: Error 403: Rate Limit Exceeded", "i/o timeout"} {
		if loginGone("a", s); needsLogin("a") {
			t.Errorf("not about the login: %s", s)
		}
	}
	loginGone("a", "invalid_grant")
	if loginGone("a", "i/o timeout"); !needsLogin("a") {
		t.Error("a lost network does not bring a login back")
	}
}

func TestAccountOf(t *testing.T) {
	if a := accountOf(`{"displayName":"A","emailAddress":"a@example.com"}`); a != "a@example.com" {
		t.Error(a)
	}
	if a := accountOf(`nonsense`); a != "" {
		t.Error(a)
	}
}

// The whole way with the real rclone, and a made-up Google. It runs where
// rclone is installed.
func TestCloudLogin(t *testing.T) {
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("no rclone")
	}
	if os.Getuid() != 0 {
		t.Skip("needs /run/nasd")
	}
	os.MkdirAll(runDir, 0o700)
	stateDir = t.TempDir()
	rcloneConf = stateDir + "/rclone.conf"
	loadState()
	asked := ""
	mail := "amy@example.com"
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/token":
			r.ParseForm()
			u, p, _ := r.BasicAuth()
			asked = r.Form.Get("code") + " " + firstOf(r.Form.Get("client_id"), u) + " " + firstOf(r.Form.Get("client_secret"), p)
			if r.Form.Get("code") == "bad" {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"invalid_grant"}`))
				return
			}
			w.Write([]byte(`{"access_token":"AT","refresh_token":"RT","token_type":"Bearer","expires_in":3600}`))
		default:
			w.WriteHeader(404)
			w.Write([]byte(`{}`))
		}
	}))
	defer fake.Close()
	loginEnv = []string{"RCLONE_DRIVE_TOKEN_URL=" + fake.URL + "/token"}
	oldTry := tryLogin
	tryLogin = func(kind string, p map[string]string) (string, error) {
		if !strings.Contains(p["token"], `"RT"`) || p["client_id"] == "" {
			t.Errorf("kept %v", p)
		}
		return mail, nil
	}
	defer func() { loginEnv, tryLogin = nil, oldTry }()
	ask := loginAsk{Type: "drive", Client: "123456789-abc.apps.googleusercontent.com", Secret: "S3CRET"}
	begin := func(q loginAsk) (id, state string) {
		a, err := startLogin(q)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(a["url"], "https://accounts.google.com/") || strings.Contains(a["url"], "S3CRET") {
			t.Fatal("address: ", a["url"])
		}
		return a["id"], loginNow.state
	}
	begin(ask) // left behind
	id, state := begin(ask)
	if _, err := finishLogin(loginAnswer{ID: id, Answer: "nonsense"}); err == nil {
		t.Fatal("accepted nonsense")
	}
	r, err := finishLogin(loginAnswer{ID: id, Answer: "http://127.0.0.1:53682/?state=" + state + "&code=4%2FGOOD", Name: "我的雲端"})
	if err != nil {
		t.Fatal(err)
	}
	if asked != "4/GOOD 123456789-abc.apps.googleusercontent.com S3CRET" {
		t.Error("asked with ", asked)
	}
	s := view()
	if x := s.remote(r); x == nil || x.Name != "我的雲端" || x.Account != mail {
		t.Fatalf("%+v", s.Remotes)
	}
	// Signing in again keeps the connection, but only for the same account.
	id, state = begin(loginAsk{Remote: r})
	if _, err := finishLogin(loginAnswer{ID: id, Answer: "http://127.0.0.1:53682/?state=" + state + "&code=2"}); err != nil || len(view().Remotes) != 1 {
		t.Fatal(err, view().Remotes)
	}
	mail = "eve@example.com"
	id, state = begin(loginAsk{Remote: r})
	if _, err := finishLogin(loginAnswer{ID: id, Answer: "http://127.0.0.1:53682/?state=" + state + "&code=3"}); err == nil || !strings.Contains(err.Error(), "amy@example.com") {
		t.Fatal("another account took over: ", err)
	}
	id, state = begin(ask)
	if _, err := finishLogin(loginAnswer{ID: id, Answer: "http://127.0.0.1:53682/?state=" + state + "&code=bad"}); err == nil || !strings.Contains(err.Error(), "用過或過期") {
		t.Fatal(err)
	}
	for _, k := range []string{"onedrive", "dropbox"} {
		if a, err := startLogin(loginAsk{Type: k}); err != nil || !strings.HasPrefix(a["url"], "https://"+cloudKinds[k].Host+"/") {
			t.Error(k, a, err)
		}
	}
	loginNow.stop()
	<-loginNow.done
	loginNow = nil
}

func TestLetFuse(t *testing.T) {
	was, path := fuseProfile, os.Getenv("PATH")
	defer func() { fuseProfile = was }()
	d := t.TempDir()
	fuseProfile = d + "/fusermount3"
	if err := letFuse(); err != nil {
		t.Fatal("without the limit there is nothing to do:", err)
	}
	if _, err := os.Stat(d + "/local"); err == nil {
		t.Fatal("wrote rules nobody needs")
	}
	os.WriteFile(fuseProfile, nil, 0o644)
	os.Mkdir(d+"/local", 0o755)
	os.WriteFile(d+"/local/fusermount3", []byte("# mine\n"), 0o644)
	t.Setenv("PATH", d+":"+path)
	parser := func(s string) { os.WriteFile(d+"/apparmor_parser", []byte("#!/bin/sh\n"+s+"\n"), 0o755) }
	has := func() string { b, _ := os.ReadFile(d + "/local/fusermount3"); return string(b) }
	parser("exit 1")
	if letFuse() == nil || has() != "# mine\n" {
		t.Fatal("rules that do not load must go again:", has())
	}
	parser("echo >> " + d + "/loads")
	for range 2 {
		if err := letFuse(); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(d + "/loads"); has() != "# mine\n"+fuseRules || len(b) != 1 {
		t.Fatal("once is enough:", has(), len(b))
	}
}
