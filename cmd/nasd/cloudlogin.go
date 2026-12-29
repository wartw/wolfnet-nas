package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

/*
Signing in to a cloud drive

Google, Microsoft and Dropbox send the browser back to an address after the
login. The NAS has none that they accept, and Google gives access to the whole
drive only that way (its codes for devices without a browser cover just the
files that the program itself made). So rclone waits on the NAS at the address
of a program on one's own computer. The browser of the person cannot open that
address and shows an error; they copy it from there to the page, and the NAS
passes it on to rclone, which gets the token.

The token is only in the settings and in rclone.conf, both of which only root
can read. It never goes into the log.
*/

type cloudKind struct {
	Name string
	Host string // of the page to sign in
}

var cloudKinds = map[string]cloudKind{
	"drive":    {"Google 雲端硬碟", "accounts.google.com"},
	"onedrive": {"OneDrive", "login.microsoftonline.com"},
	"dropbox":  {"Dropbox", "www.dropbox.com"},
}

var (
	reGoogleID  = regexp.MustCompile(`^[0-9]{6,}-[a-z0-9]+\.apps\.googleusercontent\.com$`)
	reWaitsAt   = regexp.MustCompile(`http://127\.0\.0\.1:53682/auth\?state=\S+`)
	loginTime   = 20 * time.Minute
	loginServer = "http://127.0.0.1:53682"
	loginEnv    []string // for tests
	graphDrive  = "https://graph.microsoft.com/v1.0/me/drive"
	direct      = &http.Client{Timeout: 45 * time.Second, Transport: &http.Transport{}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
)

// cloudLogin is a login that waits for the address from the browser.
type cloudLogin struct {
	id, kind, remote string
	client, secret   string
	state            string
	stop             context.CancelFunc
	out, msg         syncBuffer
	done             chan struct{}
}

type syncBuffer struct {
	sync.Mutex
	b bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) { s.Lock(); defer s.Unlock(); return s.b.Write(p) }
func (s *syncBuffer) String() string              { s.Lock(); defer s.Unlock(); return s.b.String() }

var (
	loginMu  sync.Mutex
	loginNow *cloudLogin // there is one address, so one login at a time
)

type loginAsk struct {
	Type   string `json:"type"`
	Remote string `json:"remote"` // sign in again to this connection
	Client string `json:"client"` // Google only
	Secret string `json:"secret"`
}

func startLogin(q loginAsk) (map[string]string, error) {
	s := view()
	if q.Remote != "" {
		r := s.remote(q.Remote)
		if r == nil {
			return nil, errors.New("找不到連線")
		}
		q.Type = r.Type
		if q.Client == "" {
			q.Client, q.Secret = r.Params["client_id"], r.Params["client_secret"]
		}
	}
	k, ok := cloudKinds[q.Type]
	if !ok {
		return nil, errors.New("不支援的類型")
	}
	q.Client, q.Secret = strings.TrimSpace(q.Client), strings.TrimSpace(q.Secret)
	if q.Type != "drive" {
		q.Client, q.Secret = "", ""
	} else if !reGoogleID.MatchString(q.Client) {
		return nil, errors.New("用戶端 ID 不正確，結尾應該是 .apps.googleusercontent.com")
	} else if q.Secret == "" || oneLine("用戶端密鑰", q.Secret) != nil {
		return nil, errors.New("請貼上用戶端密鑰")
	}
	loginMu.Lock()
	defer loginMu.Unlock()
	if loginNow != nil { // left behind; its address is needed
		loginNow.stop()
		<-loginNow.done
		loginNow = nil
	}
	ctx, stop := context.WithTimeout(context.Background(), loginTime)
	l := &cloudLogin{id: randID(12), kind: q.Type, remote: q.Remote, client: q.Client, secret: q.Secret, stop: stop, done: make(chan struct{})}
	c := exec.CommandContext(ctx, "rclone", "--config", filepath.Join(runDir, "login-"+l.id), "authorize", q.Type, "--auth-no-open-browser")
	c.Env = append(os.Environ(), loginEnv...)
	if q.Client != "" { // not as arguments, which every process can see
		c.Env = append(c.Env, "RCLONE_DRIVE_CLIENT_ID="+q.Client, "RCLONE_DRIVE_CLIENT_SECRET="+q.Secret)
	}
	c.Stdout, c.Stderr = &l.out, &l.msg
	if err := c.Start(); err != nil {
		stop()
		return nil, err
	}
	go func() { c.Wait(); stop(); os.Remove(filepath.Join(runDir, "login-"+l.id)); close(l.done) }()
	at := ""
	for end := time.Now().Add(20 * time.Second); at == "" && time.Now().Before(end); {
		at = reWaitsAt.FindString(l.msg.String())
		select {
		case <-l.done:
			return nil, errors.New("無法開始登入：" + lastLine(l.msg.String()))
		case <-time.After(100 * time.Millisecond):
		}
	}
	u, err := signInPage(at, k.Host)
	if err != nil {
		stop()
		return nil, err
	}
	l.state = u.Query().Get("state")
	loginNow = l
	return map[string]string{"id": l.id, "url": u.String()}, nil
}

// signInPage asks rclone where the browser should go.
func signInPage(at, host string) (*url.URL, error) {
	r, err := direct.Get(at)
	if err != nil {
		return nil, errors.New("無法開始登入，請再試一次")
	}
	r.Body.Close()
	u, err := url.Parse(r.Header.Get("Location"))
	if err != nil || u.Scheme != "https" || u.Host != host || u.Query().Get("state") == "" {
		return nil, errors.New("無法開始登入，請再試一次")
	}
	return u, nil
}

// pasted reads the address that the browser could not open.
func pasted(text, state string) (url.Values, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, errors.New("請貼上登入後網址列的整段網址")
	}
	if !strings.Contains(text, "://") { // browsers may leave out the start
		text = "http://" + text
	}
	u, err := url.Parse(text)
	if err != nil {
		return nil, errors.New("這不是網址，請複製網址列的整段內容")
	}
	q := u.Query()
	switch {
	case q.Get("error") == "access_denied":
		return nil, errors.New("你在登入頁選了不同意，所以沒有連上。請再按一次登入")
	case q.Get("error") != "":
		return nil, errors.New("對方拒絕登入：" + q.Get("error") + " " + q.Get("error_description"))
	case !slices.Contains([]string{"127.0.0.1:53682", "localhost:53682"}, u.Host) || q.Get("code") == "":
		return nil, errors.New("這不是登入後的網址。它的開頭是 http://127.0.0.1:53682 或 http://localhost:53682，裡面有 code=")
	case q.Get("state") != state:
		return nil, errors.New("這是上一次登入的網址，請用剛才打開的那一頁重新登入，再貼一次")
	}
	return q, nil
}

type loginAnswer struct {
	ID     string `json:"id"`
	Answer string `json:"answer"`
	Name   string `json:"name"`
}

// finishLogin takes the address from the browser and keeps the connection. It
// returns the ID of the connection.
func finishLogin(q loginAnswer) (string, error) {
	loginMu.Lock()
	defer loginMu.Unlock()
	l := loginNow
	if l == nil || l.id != q.ID {
		return "", errors.New("這次登入已經過期，請重新開始")
	}
	v, err := pasted(q.Answer, l.state)
	if err != nil {
		return "", err // they can paste again
	}
	loginNow = nil
	defer l.stop()
	r, err := direct.Get(loginServer + "/?" + v.Encode())
	if err != nil {
		return "", errors.New("登入沒有完成，請重新開始")
	}
	r.Body.Close()
	select {
	case <-l.done:
	case <-time.After(60 * time.Second):
		return "", errors.New("登入沒有完成，請確認 NAS 能上網，再重新開始")
	}
	token := foundToken(l.out.String())
	if token == "" {
		return "", errors.New("沒有拿到授權：" + loginTrouble(l.msg.String()))
	}
	return keepLogin(l, token, q.Name)
}

func foundToken(out string) string {
	for _, x := range strings.Split(out, "\n") {
		var t struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
		}
		if x = strings.TrimSpace(x); strings.HasPrefix(x, "{") && json.Unmarshal([]byte(x), &t) == nil && t.Access != "" {
			return x
		}
	}
	return ""
}

// loginTrouble says in plain words why there is no token.
func loginTrouble(msg string) string {
	switch {
	case strings.Contains(msg, "invalid_client"):
		return "用戶端 ID 或密鑰不正確"
	case strings.Contains(msg, "invalid_grant"):
		return "登入的網址已經用過或過期，請重新開始"
	case strings.Contains(msg, "redirect_uri_mismatch"):
		return "用戶端的類型不對，請在 Google 建立「電腦版應用程式」類型的用戶端 ID"
	}
	return "請重新開始"
}

func keepLogin(l *cloudLogin, token, name string) (string, error) {
	p := map[string]string{"token": token}
	if l.client != "" {
		p["client_id"], p["client_secret"] = l.client, l.secret
	}
	if l.kind == "onedrive" {
		id, kind, err := oneDrive(token)
		if err != nil {
			return "", err
		}
		p["drive_id"], p["drive_type"] = id, kind
	}
	who, err := tryLogin(l.kind, p)
	if err != nil {
		return "", err
	}
	id := l.remote
	if err := update(func(s *State) error {
		if o := s.remote(id); o != nil {
			if o.Account != "" && who != "" && !strings.EqualFold(o.Account, who) {
				return fmt.Errorf("這次登入的是 %s，原本是 %s。請登入原本的帳號，或另外新增一個連線", who, o.Account)
			}
			if d := o.Params["drive_id"]; d != "" && p["drive_id"] != "" && d != p["drive_id"] {
				return errors.New("這次登入的是另一個 OneDrive。請登入原本的帳號，或另外新增一個連線")
			}
			o.Params, o.Account = p, firstOf(who, o.Account)
			return nil
		}
		id = "r" + randID(6)
		s.Remotes = append(s.Remotes, Remote{ID: id, Name: freeRemoteName(*s, firstOf(strings.TrimSpace(name), cloudKinds[l.kind].Name)), Type: l.kind, Params: p, Account: who})
		return nil
	}); err != nil {
		return "", err
	}
	if err := writeRclone(); err != nil {
		return "", err
	}
	if loginGone(id, "") {
		wasAlerted("login-" + id)
		eventIn(catShare, "info", cloudKinds[l.kind].Name+" 已重新登入")
	}
	go func() { // those that run still hold the old token
		cloudMu.Lock()
		defer cloudMu.Unlock()
		for _, c := range view().Clouds {
			if c.Remote == id && c.waiting(view()) == 0 {
				stopCloud(c)
				startCloud(c)
			}
		}
	}()
	return id, nil
}

func freeRemoteName(s State, n string) string {
	for i, try := 2, n; ; i++ {
		if !slices.ContainsFunc(s.Remotes, func(r Remote) bool { return r.Name == try }) {
			return try
		}
		try = fmt.Sprintf("%s %d", n, i)
	}
}

// oneDrive asks which drive belongs to the account.
func oneDrive(token string) (id, kind string, err error) {
	var t struct {
		Access string `json:"access_token"`
	}
	json.Unmarshal([]byte(token), &t)
	r, _ := http.NewRequest("GET", graphDrive, nil)
	r.Header.Set("Authorization", "Bearer "+t.Access)
	a, err := (&http.Client{Timeout: 30 * time.Second}).Do(r)
	if err != nil {
		return "", "", errors.New("登入成功，但讀不到你的 OneDrive，請再試一次")
	}
	defer a.Body.Close()
	var d struct {
		ID   string `json:"id"`
		Type string `json:"driveType"`
	}
	if json.NewDecoder(a.Body).Decode(&d); a.StatusCode != 200 || d.ID == "" {
		return "", "", errors.New("登入成功，但這個帳號沒有可以使用的 OneDrive")
	}
	return d.ID, firstOf(d.Type, "personal"), nil
}

// tryLogin lists the top folder, and finds out whose account it is.
var tryLogin = func(kind string, p map[string]string) (string, error) {
	f := filepath.Join(runDir, "try-"+randID(8))
	defer os.Remove(f)
	if err := writeFile(f, rcloneText([]Remote{{ID: "x", Type: kind, Params: p}}, nil), 0o600); err != nil {
		return "", err
	}
	if _, err := listRemote(cmdOpt{Env: loginEnv}, f, "x:"); err != nil {
		if strings.Contains(err.Error(), "accessNotConfigured") || strings.Contains(err.Error(), "has not been used in project") {
			return "", errors.New("登入成功，但專案還沒有啟用 Google Drive API。請到 Google Cloud Console 啟用，等幾分鐘再試一次")
		}
		if strings.Contains(err.Error(), "insufficient") {
			return "", errors.New("登入時沒有勾選「查看、編輯、建立及刪除 Google 雲端硬碟檔案」，請重新登入並勾選")
		}
		return "", errors.New("登入成功，但讀不到檔案，請再試一次")
	}
	out, err := runOpt(cmdOpt{Timeout: 30 * time.Second, Env: loginEnv}, "rclone", "--config", f, "config", "userinfo", "x:", "--json")
	if err != nil {
		return "", nil // only nice to know
	}
	return accountOf(out), nil
}

func accountOf(out string) string {
	var m map[string]any
	json.Unmarshal([]byte(out), &m)
	for k, v := range m {
		if t, ok := v.(string); ok && strings.Contains(strings.ToLower(k), "mail") && strings.Contains(t, "@") && len(t) < 200 && oneLine("", t) == nil {
			return t
		}
	}
	return ""
}

// ---- logins that ended ----

var (
	goneMu  sync.Mutex
	goneNow = map[string]bool{} // connections that need a new login

	reGone = regexp.MustCompile(`invalid_grant|invalid_client|deleted_client|unauthorized_client|expired_access_token|invalid_access_token|refresh_token.*(expired|revoked)|token (has been )?(expired|revoked)|empty token found|AADSTS(50173|50078|65001|70000|70008|700082|700084|7000215)`)
)

// loginGone notes what a connection answered, and tells whether a login that
// had ended works again.
func loginGone(id, answer string) (again bool) {
	goneMu.Lock()
	defer goneMu.Unlock()
	was := goneNow[id]
	if reGone.MatchString(answer) {
		goneNow[id] = true
		return false
	}
	if answer == "" {
		delete(goneNow, id)
		return was
	}
	return false // no network says nothing about the login
}

func needsLogin(id string) bool { goneMu.Lock(); defer goneMu.Unlock(); return goneNow[id] }

// cloudLoginLoop looks after the logins, also so that they are used now and then:
// Microsoft ends one that was idle for 90 days.
func cloudLoginLoop() {
	for time.Sleep(2 * time.Minute); ; time.Sleep(30 * time.Minute) {
		for _, r := range view().Remotes {
			if _, ok := cloudKinds[r.Type]; ok {
				checkLogin(r)
			}
		}
	}
}

func checkLogin(r Remote) {
	why := ""
	if _, err := listRemote(cmdOpt{}, rcloneConf, r.ID+":"); err != nil {
		why = err.Error()
	}
	if loginGone(r.ID, why) {
		wasAlerted("login-" + r.ID)
		event("info", "雲端連線「"+r.Name+"」恢復正常")
	}
	if needsLogin(r.ID) {
		alert("login-"+r.ID, "gone", "warn", "雲端連線「"+r.Name+"」的登入已經失效，檔案還在雲端。請到「儲存空間」按「重新登入」")
	}
}
