package main

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"nasos/internal/link"
)

// PC is another computer that is backed up to this NAS. An agent on it asks
// every now and then what to do, see internal/link.
type PC struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Volume   string    `json:"volume"`
	Token    string    `json:"token,omitempty"`    // hash
	Old      []string  `json:"old,omitempty"`      // hashes that Token had before
	Password string    `json:"password,omitempty"` // of the repository
	Hook     string    `json:"hook,omitempty"`     // hash of the key of the start address
	Back     string    `json:"back,omitempty"`     // hash of the code that restores the whole computer
	BackEnd  time.Time `json:"backEnd"`
	Enabled  bool      `json:"enabled"`
	Schedule Schedule  `json:"schedule"`
	Plan     link.Plan `json:"plan"`
	Keep     KeepRule  `json:"keep"`
	Site     *Site     `json:"site,omitempty"` // a host with virtual machines; no agent
	Created  time.Time `json:"created"`
}

// KeepRule says which versions stay: the newest ones, and the last of each day,
// week and month.
type KeepRule struct {
	Last   int `json:"last"`
	Days   int `json:"days"`
	Weeks  int `json:"weeks"`
	Months int `json:"months"`
}

// pcLive is what changes with every call, kept apart from the settings.
type pcLive struct {
	Seen   time.Time   `json:"seen"`
	From   string      `json:"from"`
	Report link.Report `json:"report"`
	Want   string      `json:"want"` // the backup it should make
	Since  time.Time   `json:"since"`
	Stop   string      `json:"stop"`
	Last   *link.Run   `json:"last"` // the last one that ended
	LastAt time.Time   `json:"lastAt"`
	GoodAt time.Time   `json:"goodAt"`
	Tidied time.Time   `json:"tidied"`
	Tested time.Time   `json:"tested"`
	Diag   bool        `json:"diag"` // somebody wants a diagnosis
	Size   int64       `json:"size"` // on the NAS
	busy   bool        // the NAS works on the repository
	cancel context.CancelFunc
}

const agentDir = "/opt/nas/agent"

//go:embed agent-install.sh
var agentScript string

var pcs = struct {
	sync.Mutex
	m map[string]*pcLive
}{m: map[string]*pcLive{}}

func (h PC) dir() string    { return path.Join("/", h.Volume, ".backup", h.ID) }
func (h PC) store() bstore  { return bstore{dir: h.dir() + "/repo", full: h.room} }
func (h PC) status() string { return h.dir() + "/status.json" }

func (s *State) pc(id string) *PC {
	for i := range s.PCs {
		if s.PCs[i].ID == id {
			return &s.PCs[i]
		}
	}
	return nil
}

// room refuses new data before the volume is so full that nothing works.
func (h PC) room(n int64) error {
	if !isMounted("/" + h.Volume) {
		return errors.New("NAS 的儲存空間沒有掛載")
	}
	if freeSpace("/"+h.Volume)-n < 5<<30 {
		return errors.New("NAS 的儲存空間不足，至少要保留 5 GB 可用空間")
	}
	return nil
}

// live calls fn with the state of a computer; saved says to write it down.
func (h PC) live(fn func(l *pcLive) (save bool)) {
	pcs.Lock()
	defer pcs.Unlock()
	l := pcs.m[h.ID]
	if l == nil {
		l = &pcLive{}
		if b, err := os.ReadFile(h.status()); err == nil {
			json.Unmarshal(b, l)
		}
		pcs.m[h.ID] = l
	}
	if fn(l) && isMounted("/"+h.Volume) {
		b, _ := json.Marshal(l)
		writeFile(h.status(), string(b), 0o600)
	}
}

// ---- settings ----

func checkPC(s State, h *PC) error {
	h.Name = strings.TrimSpace(h.Name)
	if h.Name == "" || len([]rune(h.Name)) > 40 {
		return errors.New("請輸入名稱，最多 40 字")
	}
	for _, o := range s.PCs {
		if o.ID != h.ID && strings.EqualFold(o.Name, h.Name) {
			return errors.New("已經有同名的電腦")
		}
	}
	if !slices.Contains([]string{"manual", "hourly", "daily", "weekly", "monthly"}, h.Schedule.Every) || h.Schedule.Hour < 0 || h.Schedule.Hour > 23 || h.Schedule.Min < 0 || h.Schedule.Min > 59 ||
		h.Schedule.Dow < 0 || h.Schedule.Dow > 6 || h.Schedule.Every == "monthly" && (h.Schedule.Dom < 1 || h.Schedule.Dom > 28) {
		return errors.New("備份時間不正確")
	}
	k := h.Keep
	if k.Last < 1 || k.Last > 1000 || min(k.Days, k.Weeks, k.Months) < 0 || max(k.Days, k.Weeks, k.Months) > 1000 {
		return errors.New("保留份數請用 1 到 1000")
	}
	if h.Site != nil {
		return h.Site.check()
	}
	p := &h.Plan
	switch p.What {
	case "all":
		p.Paths = nil
	case "paths":
		if len(p.Paths) == 0 {
			return errors.New("請輸入要備份的資料夾")
		}
	default:
		return errors.New("請選擇要備份的內容")
	}
	for _, d := range p.Drives {
		if len(p.Drives) > 26 || len(d) != 2 || d[0] < 'A' || d[0] > 'Z' || d[1] != ':' {
			return errors.New("磁碟機代號不正確")
		}
	}
	if p.Limit < 0 || len(p.Paths)+len(p.Exclude) > 200 {
		return errors.New("設定不正確")
	}
	for _, x := range slices.Concat(p.Paths, p.Exclude) {
		if x == "" || len(x) > 1000 || strings.ContainsAny(x, "\n\r\x00") || x[0] == '-' {
			return fmt.Errorf("路徑「%s」不正確", x)
		}
	}
	return nil
}

// savePC makes a computer or changes one. A new one gets a code.
func savePC(h PC, addr string) (id, code string, err error) {
	fresh := h.ID == ""
	tok := randID(25)
	if fresh {
		if err := view().volumeOK(h.Volume); err != nil {
			return "", "", err
		}
		h.ID, h.Token, h.Old, h.Password, h.Created = "h"+randID(6), tokenHash(tok), nil, randID(25), time.Now()
		if err := checkPC(view(), &h); err != nil {
			return "", "", err
		}
		if h.Site != nil {
			h.Token, h.Site.HostKey = "", ""
			if h.Site.Key, h.Site.Pub, err = siteKey(); err != nil {
				return "", "", err
			}
		}
		if err := h.store().make(); err != nil {
			return "", "", err
		}
	}
	err = update(func(s *State) error {
		if err := checkPC(*s, &h); err != nil {
			return err
		}
		if fresh {
			s.PCs = append(s.PCs, h)
			return nil
		}
		o := s.pc(h.ID)
		if o == nil {
			return errors.New("找不到這台電腦")
		}
		h.Volume, h.Token, h.Old, h.Password, h.Hook, h.Back, h.BackEnd, h.Created = o.Volume, o.Token, o.Old, o.Password, o.Hook, o.Back, o.BackEnd, o.Created
		if (h.Site == nil) != (o.Site == nil) {
			return errors.New("不能更改備份方式")
		}
		if h.Site != nil {
			// Another host has to be accepted anew.
			if h.Site.Kind != o.Site.Kind {
				return errors.New("不能更改平台")
			}
			h.Site.Key, h.Site.Pub = o.Site.Key, o.Site.Pub
			if h.Site.Addr == o.Site.Addr {
				h.Site.HostKey = o.Site.HostKey
			} else {
				h.Site.HostKey = ""
			}
		}
		*o = h
		return nil
	})
	if err != nil || !fresh || h.Site != nil {
		return h.ID, "", err
	}
	code, err = linkCode(h.ID, tok, addr)
	return h.ID, code, err
}

func tokenHash(t string) string { h := sha256.Sum256([]byte(t)); return hex.EncodeToString(h[:]) }

// newCode replaces the code; the old one stops working.
func newCode(id, addr string) (string, error) {
	tok := randID(25)
	if err := update(func(s *State) error {
		h := s.pc(id)
		if h == nil {
			return errors.New("找不到這台電腦")
		}
		if h.Site != nil {
			return errors.New("虛擬化平台不用代碼")
		}
		h.Old, h.Token = lastOf(append(h.Old, h.Token), 10), tokenHash(tok)
		return nil
	}); err != nil {
		return "", err
	}
	return linkCode(id, tok, addr)
}

// backCode is for the installation stick: it reads the backups of one computer
// for a day, and changes nothing.
func backCode(id, addr string) (string, error) {
	tok := randID(25)
	if err := update(func(s *State) error {
		h := s.pc(id)
		if h == nil || h.Site != nil {
			return errors.New("找不到這台電腦")
		}
		h.Back, h.BackEnd = tokenHash(tok), time.Now().Add(24*time.Hour)
		return nil
	}); err != nil {
		return "", err
	}
	return linkCode(id, tok, addr)
}

// offer lists the versions that hold a whole computer.
func (h PC) offer() (link.Offer, error) {
	o := link.Offer{Name: h.Name, Password: h.Password, Versions: []link.Version{}}
	vs, err := h.versions()
	for _, v := range vs {
		x := link.Version{ID: v.ID, Time: v.Time, Size: v.Size}
		for _, p := range v.Parts {
			x.Parts = append(x.Parts, link.Part(p))
		}
		for _, t := range v.Tags {
			if b, ok := strings.CutPrefix(t, "boot-"); ok {
				x.Boot = b
			}
		}
		if len(x.Parts) > 0 || slices.Contains(v.Tags, "whole") {
			o.Versions = append(o.Versions, x)
		}
	}
	return o, err
}

// newHook gives the address that starts a backup, and its key for curl. The
// old address stops working.
func newHook(id, addr string, off bool) (map[string]string, error) {
	c, err := pcCert()
	if err != nil {
		return nil, err
	}
	key := randID(25)
	if err := update(func(s *State) error {
		h := s.pc(id)
		if h == nil {
			return errors.New("找不到這台電腦")
		}
		if h.Hook = tokenHash(key); off {
			h.Hook = ""
		}
		return nil
	}); err != nil || off {
		return nil, err
	}
	if h, _, err := net.SplitHostPort(addr); err == nil {
		addr = h
	}
	return map[string]string{"url": "https://" + net.JoinHostPort(strings.Trim(addr, "[]"), link.Port) + "/start/" + id + "/" + key, "pin": link.Pin(c.Leaf)}, nil
}

// pcAnswer gives the page the commands that put the agent on a computer.
func pcAnswer(id, code string) map[string]string {
	r := map[string]string{"id": id}
	if c, err := link.Parse(code); err == nil {
		a, pin := c.Addrs[0], c.Pin
		r["command"] = fmt.Sprintf("curl -fsSk --pinnedpubkey 'sha256//%s' https://%s/install.sh | sudo sh -s '%s' '%s' '%s'", pin, a, code, a, pin)
		r["code"] = code // the page seals it into the program for Windows
		r["windows"] = fmt.Sprintf(`curl.exe -fk --pinnedpubkey "sha256//%s" -o "$env:TEMP\nas-agent.exe" "https://%s/bin/nas-agent-windows-amd64.exe"; if ($?) { & "$env:TEMP\nas-agent.exe" install %s }`, pin, a, code)
	}
	return r
}

// linkCode names the address the person uses first, then the others of the NAS.
func linkCode(id, tok, addr string) (string, error) {
	c, err := pcCert()
	if err != nil {
		return "", err
	}
	var a []string
	if h, _, err := net.SplitHostPort(addr); err == nil {
		addr = h
	}
	if addr = strings.Trim(addr, "[]"); addr != "" {
		a = append(a, net.JoinHostPort(addr, link.Port))
	}
	for _, i := range lanIPs() {
		if x := net.JoinHostPort(i, link.Port); !slices.Contains(a, x) {
			a = append(a, x)
		}
	}
	return link.Code{Addrs: a, Pin: link.Pin(c.Leaf), ID: id, Token: tok}.String(), nil
}

// lanIPs leaves out networks that only exist inside the NAS.
func lanIPs() (r []string) {
	is, _ := net.Interfaces()
	for _, i := range is {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || strings.HasPrefix(i.Name, "docker") || strings.HasPrefix(i.Name, "veth") || strings.HasPrefix(i.Name, "virbr") || strings.HasPrefix(i.Name, "vnet") ||
			strings.HasPrefix(i.Name, "br-") && len(i.Name) == 15 {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLinkLocalUnicast() {
				r = append(r, n.IP.String())
			}
		}
	}
	return r
}

func deletePC(id string) (*Job, error) {
	s := view()
	h := s.pc(id)
	if h == nil {
		return nil, errors.New("找不到這台電腦")
	}
	return startJob("刪除「"+h.Name+"」的備份", func(log func(string)) error {
		if err := h.claim(); err != nil {
			return err
		}
		if err := update(func(s *State) error {
			s.forgetPC(id)
			return nil
		}); err != nil {
			h.release()
			return err
		}
		pcs.Lock()
		delete(pcs.m, id)
		pcs.Unlock()
		diagForget(id)
		return os.RemoveAll(h.dir())
	}), nil
}

// claim keeps two jobs of the NAS from working on one repository.
func (h PC) claim() (err error) {
	h.live(func(l *pcLive) bool {
		if l.busy {
			err = errors.New("這台電腦的備份正在整理或還原，請稍後再試")
		}
		l.busy = true
		return false
	})
	return err
}

func (h PC) release() { h.live(func(l *pcLive) bool { l.busy = false; return false }) }

// ---- the port for the agents ----

var pcCertMu sync.Mutex

// pcCert is a key of its own. The one of the page can change at any time,
// and the agents would no longer know the NAS.
func pcCert() (tls.Certificate, error) {
	pcCertMu.Lock()
	defer pcCertMu.Unlock()
	f := filepath.Join(stateDir, "backup-tls.pem")
	if _, err := os.Stat(f); err != nil {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return tls.Certificate{}, err
		}
		n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
		t := x509.Certificate{SerialNumber: n, Subject: pkix.Name{CommonName: "nas-backup"}, NotBefore: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), NotAfter: time.Date(2120, 1, 1, 0, 0, 0, 0, time.UTC),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{"nas-backup"}}
		der, err := x509.CreateCertificate(rand.Reader, &t, &t, &k.PublicKey, k)
		if err != nil {
			return tls.Certificate{}, err
		}
		kb, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			return tls.Certificate{}, err
		}
		if err := writeFile(f, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}))+string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), 0o600); err != nil {
			return tls.Certificate{}, err
		}
	}
	return tls.LoadX509KeyPair(f, f)
}

// pcLoop opens the port while there is a computer to back up.
func pcLoop() {
	var srv *http.Server
	for {
		want := len(view().PCs) > 0
		if want && srv == nil {
			if c, err := pcCert(); err != nil {
				alert("hostport", "cert", "error", "備份其他電腦的連接埠無法開啟："+err.Error())
			} else if l, err := net.Listen("tcp", ":"+link.Port); err != nil {
				alert("hostport", "port", "error", "備份其他電腦的連接埠 "+link.Port+" 無法開啟："+err.Error())
			} else {
				alert("hostport", "", "info", "")
				srv = &http.Server{Handler: pcRoutes(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 3 * time.Minute,
					TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{c}}}
				go srv.ServeTLS(l, "", "")
			}
		} else if !want && srv != nil {
			srv.Close()
			srv = nil
		}
		time.Sleep(3 * time.Second)
	}
}

func pcRoutes() http.Handler {
	m := http.NewServeMux()
	// The programs are public. The code is needed for everything else.
	m.HandleFunc("GET /install.sh", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, agentScript) })
	m.HandleFunc("GET /bin/{name}", func(w http.ResponseWriter, r *http.Request) {
		if f := agentFile(r.PathValue("name")); f != "" {
			http.ServeFile(w, r, f)
			return
		}
		http.NotFound(w, r)
	})
	// Other programs start a backup with this address. It can do nothing else.
	m.HandleFunc("POST /start/{id}/{key}", func(w http.ResponseWriter, r *http.Request) {
		id, key := r.PathValue("id"), r.PathValue("key")
		h, _ := knownPC(id)
		if h == nil || h.Hook == "" || subtle.ConstantTimeCompare([]byte(tokenHash(key)), []byte(h.Hook)) != 1 {
			if _, wait := refuseKey(clientIP(r), id, key, link.Report{}, true, time.Now()); wait > 0 {
				pcWait(w, wait)
				return
			}
			http.NotFound(w, r)
			return
		}
		if err := runPC(h.ID); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		io.WriteString(w, "ok\n")
	})
	m.HandleFunc("GET /hello", pcAuth(func(w http.ResponseWriter, r *http.Request, h PC) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(h.hello(r.FormValue("os"), r.FormValue("arch")))
	}))
	m.HandleFunc("POST /call", pcAuth(func(w http.ResponseWriter, r *http.Request, h PC) {
		var rep link.Report
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&rep) != nil {
			http.Error(w, "bad request", 400)
			return
		}
		accepted(h.ID, rep.Name, clientIP(r))
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(h.call(rep, clientIP(r)))
	}))
	m.HandleFunc("POST /diag", pcAuth(func(w http.ResponseWriter, r *http.Request, h PC) { // pcAuth takes the others
		_, tok, _ := r.BasicAuth()
		if err := takeDiag(w, r, h.ID, tok, "ok", time.Now()); err == errDiagLater {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		} else if err != nil {
			http.Error(w, err.Error(), 400)
		} else {
			h.live(func(l *pcLive) bool { l.Diag = false; return true })
		}
	}))
	m.HandleFunc("GET /offer", pcAuth(func(w http.ResponseWriter, r *http.Request, h PC) {
		o, err := h.offer()
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(o)
	}))
	m.HandleFunc("/repo/", pcAuth(func(w http.ResponseWriter, r *http.Request, h PC) {
		http.StripPrefix("/repo", h.store()).ServeHTTP(w, r)
	}))
	return m
}

// pcAuth lets in who has the right key, see pcrefuse.go for the others.
func pcAuth(fn func(http.ResponseWriter, *http.Request, PC)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, tok, _ := r.BasicAuth()
		h, _ := knownPC(id)
		hash := []byte(tokenHash(tok))
		if h != nil && h.Site == nil && subtle.ConstantTimeCompare(hash, []byte(h.Token)) == 1 {
			fn(w, r, *h)
			return
		}
		back := h != nil && h.Back != "" && subtle.ConstantTimeCompare(hash, []byte(h.Back)) == 1
		if back && time.Now().Before(h.BackEnd) && (r.Method == "GET" || r.Method == "HEAD") && (r.URL.Path == "/offer" || strings.HasPrefix(r.URL.Path, "/repo/")) {
			fn(w, r, *h)
			return
		}
		// The agent and the installation stick look for the first words.
		msg := "the code is no longer valid"
		if id != "" && tok != "" && !back && r.URL.Path != "/offer" { // with a code for a restore, a person sees the answer
			var says link.Report
			if r.URL.Path == "/call" {
				// Nobody may keep a connection open with this.
				http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
				if json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&says) != nil {
					says = link.Report{}
				}
			}
			why, wait := refuseKey(clientIP(r), id, tok, says, false, time.Now())
			if wait > 0 {
				pcWait(w, wait)
				return
			}
			if r.Method == "POST" && r.URL.Path == "/diag" {
				// The answer is the same whether it was kept: it must not tell which names exist.
				takeDiag(w, r, id, tok, why, time.Now())
			}
			switch why {
			case "old":
				msg += ", " + link.Replaced
			case "gone":
				msg += ", " + link.Deleted
			}
		}
		http.Error(w, msg, http.StatusUnauthorized)
	}
}

func agentFile(name string) string {
	if !slices.Contains([]string{"nas-agent-linux-amd64", "nas-agent-linux-arm64", "nas-agent-windows-amd64.exe", "restic-linux-amd64", "restic-linux-arm64", "restic-windows-amd64.exe"}, name) {
		return ""
	}
	return filepath.Join(agentDir, name)
}

var sums = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

// fileSum remembers the hash of a program that comes with the NAS.
func fileSum(f string) string {
	fi, err := os.Stat(f)
	if f == "" || err != nil {
		return ""
	}
	key := fmt.Sprint(f, fi.Size(), fi.ModTime().UnixNano())
	sums.Lock()
	defer sums.Unlock()
	if s := sums.m[key]; s != "" {
		return s
	}
	o, err := os.Open(f)
	if err != nil {
		return ""
	}
	defer o.Close()
	h := sha256.New()
	if _, err := io.Copy(h, o); err != nil {
		return ""
	}
	sums.m[key] = hex.EncodeToString(h.Sum(nil))
	return sums.m[key]
}

// programs gives the hashes of what a computer should run.
func programs(system, arch string) (agent, restic string) {
	ext := ""
	if system == "windows" {
		ext = ".exe"
	}
	return fileSum(agentFile("nas-agent-" + system + "-" + arch + ext)), fileSum(agentFile("restic-" + system + "-" + arch + ext))
}

// hello tells an agent that tests itself what a backup would meet. It is no
// call: it does not count as a sign of the service, and starts nothing.
func (h PC) hello(system, arch string) link.Hello {
	o := link.Hello{Name: h.Name, Plan: h.Plan, Enabled: h.Enabled, Seen: -1, Diag: true}
	o.Agent, o.Restic = programs(system, arch)
	if err := h.room(0); err != nil {
		o.Full = err.Error()
	}
	if isMounted("/" + h.Volume) {
		o.Free = freeSpace("/" + h.Volume)
	}
	h.live(func(l *pcLive) bool {
		o.Busy, o.Good = l.busy, !l.GoodAt.IsZero()
		if !l.Seen.IsZero() {
			o.Seen = int(time.Since(l.Seen).Seconds())
		}
		return false
	})
	return o
}

func (h PC) call(r link.Report, from string) link.Orders {
	agent, restic := programs(r.OS, r.Arch)
	o := link.Orders{Agent: agent, Restic: restic, Password: h.Password, Plan: h.Plan, Wait: 30}
	var ended *link.Run
	var back bool
	h.live(func(l *pcLive) (save bool) {
		save = time.Since(l.Seen) > 10*time.Minute || l.Report.Version != r.Version
		back = !l.Seen.IsZero() && l.Report.Name != "" && l.Report.Name != r.Name
		if x := r.Run; x != nil && x.State != "running" && (l.Last == nil || l.Last.ID != x.ID) {
			ended, l.Last, l.LastAt, save = x, x, time.Now(), true
			if x.State == "done" || x.State == "warning" {
				l.GoodAt = l.LastAt
			}
			if l.Want == x.ID {
				l.Want = ""
			}
		}
		l.Seen, l.From, l.Report = time.Now(), from, r
		if h.Enabled || l.Want != "" {
			o.Run = l.Want
		}
		if l.busy {
			o.Run = "" // later, the repository is in use
		}
		o.Stop, o.Diag = l.Stop, l.Diag
		if r.Run != nil && r.Run.State == "running" || l.Want != "" {
			o.Wait = 5
		}
		return save
	})
	if r.Ask {
		runPC(h.ID)
	}
	if back {
		event("warn", fmt.Sprintf("備份電腦「%s」的代碼現在由另一台電腦（%s，%s）使用", h.Name, r.Name, from))
	}
	if ended != nil {
		h.ended(*ended)
	}
	return o
}

func (h PC) ended(x link.Run) {
	if strings.Contains(x.Message, "(507)") {
		if err := h.room(64 << 20); err != nil {
			x.Message = err.Error()
			h.live(func(l *pcLive) bool {
				if l.Last != nil && l.Last.ID == x.ID {
					l.Last.Message = x.Message
				}
				return true
			})
		}
	}
	key := "host-" + h.ID
	switch x.State {
	case "done":
		alert(key, "", "info", "")
		event("info", "電腦「"+h.Name+"」備份完成")
		go h.tidy()
	case "warning":
		event("warn", "電腦「"+h.Name+"」備份完成，但有檔案沒有備份到："+x.Message)
		go h.tidy()
	case "stopped":
		event("info", "電腦「"+h.Name+"」的備份已停止")
	default:
		alert(key, x.ID, "error", "電腦「"+h.Name+"」備份失敗："+x.Message)
	}
}

// runPC asks for a backup. A computer that is off makes it when it is back.
func runPC(id string) error {
	s := view()
	h := s.pc(id)
	if h == nil {
		return errors.New("找不到這台電腦")
	}
	if err := h.room(0); err != nil {
		return err
	}
	if h.Site != nil {
		return h.startSite()
	}
	h.live(func(l *pcLive) bool {
		if l.Want != "" {
			return false
		}
		l.Want, l.Since, l.Stop = randID(8), time.Now(), ""
		return true
	})
	return nil
}

// wantDiag asks a computer to tell about itself with its next call.
func wantDiag(id string) error {
	h, _ := knownPC(id)
	if h == nil || h.Site != nil {
		return errors.New("找不到這台電腦")
	}
	can := false
	h.live(func(l *pcLive) bool {
		can = l.Report.Diag
		l.Diag = can
		return can
	})
	if !can {
		return errors.New("這台電腦的備份程式還不會傳診斷資料。連得上 NAS 的話，它會自己更新，請過幾分鐘再試")
	}
	return nil
}

func stopPC(id string) error {
	s := view()
	h := s.pc(id)
	if h == nil {
		return errors.New("找不到這台電腦")
	}
	h.live(func(l *pcLive) bool {
		if r := l.Report.Run; r != nil && r.State == "running" {
			l.Stop = r.ID
			if l.cancel != nil {
				l.cancel()
			}
		}
		l.Want = ""
		return true
	})
	return nil
}

// pcCare warns about computers without a new backup for a long time.
func pcCare(now time.Time) {
	for _, h := range view().PCs {
		if !h.Enabled || h.Schedule.Every == "manual" {
			continue
		}
		limit := map[string]time.Duration{"hourly": 24 * time.Hour, "daily": 4 * 24 * time.Hour, "weekly": 16 * 24 * time.Hour, "monthly": 45 * 24 * time.Hour}[h.Schedule.Every]
		h.live(func(l *pcLive) bool {
			good := l.GoodAt
			if good.IsZero() {
				good = h.Created
			}
			if now.Sub(good) > limit {
				alert("hostold-"+h.ID, "old", "error", fmt.Sprintf("電腦「%s」已經 %d 天沒有備份成功", h.Name, int(now.Sub(good).Hours()/24)))
			} else {
				alert("hostold-"+h.ID, "", "info", "")
			}
			return false
		})
	}
}

// ---- work on the repository ----

func (h PC) restic(ctx context.Context, args ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, filepath.Join(agentDir, "restic-linux-amd64"), args...)
	c.Env = append(os.Environ(), "RESTIC_REPOSITORY="+h.store().dir, "RESTIC_PASSWORD="+h.Password, "RESTIC_CACHE_DIR=/var/cache/nasd-restic", "RESTIC_PROGRESS_FPS=0.1")
	return c
}

func (h PC) resticOut(args ...string) ([]byte, error) {
	ctx, stop := context.WithTimeout(context.Background(), 24*time.Hour)
	defer stop()
	c := h.restic(ctx, args...)
	var e strings.Builder
	c.Stderr = &e
	out, err := c.Output()
	if err != nil {
		return out, errors.New(cmp.Or(lastLine(e.String()), err.Error()))
	}
	return out, nil
}

// PCVersion is one backup. That of a computer with several disks, or of a
// virtual machine, has parts.
type PCVersion struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"` // of the computer
	Came  time.Time `json:"came"` // when it arrived here
	Paths []string  `json:"paths"`
	Tags  []string  `json:"tags"`
	Size  int64     `json:"size"`
	VM    string    `json:"vm"`
	Name  string    `json:"name"` // of the virtual machine
	Parts []PCPart  `json:"parts"`
}

type PCPart struct {
	ID   string `json:"id"`
	File string `json:"file"`
	Size int64  `json:"size"`
}

type rawVersion struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Paths   []string  `json:"paths"`
	Tags    []string  `json:"tags"`
	Summary struct {
		Bytes int64 `json:"total_bytes_processed"`
	} `json:"summary"`
	came time.Time
}

func (r rawVersion) tag(k string) string {
	for _, t := range r.Tags {
		if v, ok := strings.CutPrefix(t, k+":"); ok {
			return v
		}
	}
	return ""
}

// allVersions also gives the parts of versions that never became whole.
func (h PC) allVersions() (vs []PCVersion, loose []rawVersion, err error) {
	if _, err := os.Stat(h.store().dir + "/config"); err != nil {
		return []PCVersion{}, nil, nil // no backup yet
	}
	out, err := h.resticOut("snapshots", "--json", "--no-lock")
	if err != nil {
		return nil, nil, err
	}
	var raw []rawVersion
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, nil, err
	}
	for i := range raw {
		raw[i].came = raw[i].Time
		if fi, err := os.Stat(h.store().where("snapshots", raw[i].ID)); err == nil {
			raw[i].came = fi.ModTime()
		}
	}
	vs, loose = group(raw)
	return vs, loose, nil
}

func group(raw []rawVersion) (vs []PCVersion, loose []rawVersion) {
	parts := map[string][]rawVersion{}
	for _, x := range raw {
		if p := x.tag("part"); p != "" {
			parts[p] = append(parts[p], x)
		}
	}
	vs = []PCVersion{}
	for _, x := range raw {
		if x.tag("part") != "" {
			continue
		}
		v := PCVersion{ID: x.ID, Time: x.Time, Came: x.came, Paths: x.Paths, Tags: x.Tags, Size: x.Summary.Bytes, VM: x.tag("vm"), Name: x.tag("name"), Parts: []PCPart{}}
		if set := x.tag("set"); set != "" {
			v.Size = 0
			for _, p := range parts[set] {
				f := ""
				if len(p.Paths) > 0 {
					f = path.Base(p.Paths[0])
				}
				v.Parts = append(v.Parts, PCPart{p.ID, f, p.Summary.Bytes})
				v.Size += p.Summary.Bytes
				v.Time = p.Time
			}
			delete(parts, set)
		}
		vs = append(vs, v)
	}
	for _, l := range parts {
		loose = append(loose, l...)
	}
	slices.SortFunc(vs, func(a, b PCVersion) int { return b.Came.Compare(a.Came) })
	return vs, loose
}

func (h PC) versions() ([]PCVersion, error) {
	vs, _, err := h.allVersions()
	return vs, err
}

// expired picks what the rule lets go; vs is sorted, newest first. Every
// virtual machine counts for itself. It goes by the time of arrival: a
// computer that was broken into could give its backups any date to push the
// good ones out.
func (k KeepRule) expired(vs []PCVersion) (ids []string) {
	of := map[string][]PCVersion{}
	for _, v := range vs {
		of[v.VM] = append(of[v.VM], v)
	}
	for _, l := range of {
		for _, v := range k.old(l) {
			ids = append(ids, v.ID)
			for _, p := range v.Parts {
				ids = append(ids, p.ID)
			}
		}
	}
	return ids
}

func (k KeepRule) old(vs []PCVersion) (r []PCVersion) {
	keep := make([]bool, len(vs))
	for i := range vs {
		keep[i] = i < max(k.Last, 1)
	}
	for _, p := range []struct {
		n   int
		key func(time.Time) string
	}{
		{k.Days, func(t time.Time) string { return t.Format("2006-01-02") }},
		{k.Weeks, func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprint(y, "-", w) }},
		{k.Months, func(t time.Time) string { return t.Format("2006-01") }},
	} {
		seen := ""
		for i, v := range vs {
			if x := p.key(v.Came.Local()); p.n > 0 && x != seen {
				seen, keep[i] = x, true
				p.n--
			}
		}
	}
	for i, v := range vs {
		if !keep[i] {
			r = append(r, v)
		}
	}
	return r
}

// tidy removes old versions after a backup, and tests the store once a month.
func (h PC) tidy() {
	if h.claim() != nil {
		return
	}
	defer h.release()
	err := func() error {
		vs, loose, err := h.allVersions()
		if err != nil {
			return err
		}
		old := h.Keep.expired(vs)
		for _, x := range loose {
			if time.Since(x.came) > 8*24*time.Hour { // longer than any run takes
				old = append(old, x.ID)
			}
		}
		if len(old) > 0 {
			// A lock that the agent left behind would stop the work.
			h.resticOut("unlock")
			if _, err := h.resticOut(append([]string{"forget"}, old...)...); err != nil {
				return err
			}
		}
		now := time.Now()
		var prune, test bool
		h.live(func(l *pcLive) bool {
			prune, test = now.Sub(l.Tidied) > 6*24*time.Hour, now.Sub(l.Tested) > 30*24*time.Hour
			return false
		})
		if prune {
			if _, err := h.resticOut("prune"); err != nil {
				return err
			}
			h.live(func(l *pcLive) bool { l.Tidied = now; return true })
		}
		if test {
			if _, err := h.resticOut("check", "--read-data-subset", "10%"); err != nil {
				return fmt.Errorf("備份檔檢查沒有通過：%w", err)
			}
			h.live(func(l *pcLive) bool { l.Tested = now; return true })
		}
		return nil
	}()
	if err != nil {
		alert("hosttidy-"+h.ID, "err", "error", "整理電腦「"+h.Name+"」的備份失敗："+err.Error())
	} else {
		alert("hosttidy-"+h.ID, "", "info", "")
	}
	var n int64
	filepath.WalkDir(h.store().dir, func(_ string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	h.live(func(l *pcLive) bool { l.Size = n; return true })
}

// ---- looking into a version ----

type PCFile struct {
	Name  string    `json:"name"`
	Path  string    `json:"path"`
	Dir   bool      `json:"dir"`
	Size  int64     `json:"size"`
	MTime time.Time `json:"mtime"`
}

func pcVersion(id, ver string) (PC, error) {
	s := view()
	h := s.pc(id)
	if h == nil || !reBlob.MatchString(ver) {
		return PC{}, errors.New("找不到這個版本")
	}
	return *h, nil
}

func cleanPath(p string) (string, error) {
	if !strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) {
		return "", errors.New("路徑不正確")
	}
	return path.Clean(p), nil
}

func (h PC) list(ver, dir string) ([]PCFile, error) {
	dir, err := cleanPath(dir)
	if err != nil {
		return nil, err
	}
	out, err := h.resticOut("ls", "--json", "--no-lock", ver, dir)
	if err != nil {
		return nil, err
	}
	r := []PCFile{}
	for _, l := range strings.Split(string(out), "\n") {
		var x struct {
			PCFile
			Type string `json:"type"`
			Kind string `json:"struct_type"`
		}
		if json.Unmarshal([]byte(l), &x) != nil || x.Kind != "node" || path.Dir(x.Path) != dir || x.Path == dir {
			continue
		}
		x.Dir = x.Type == "dir"
		r = append(r, x.PCFile)
	}
	slices.SortFunc(r, func(a, b PCFile) int {
		if a.Dir != b.Dir {
			if a.Dir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return r, nil
}

// download sends one file as it is, a folder as zip.
func (h PC) download(w http.ResponseWriter, r *http.Request, ver, p string, dir bool) {
	p, err := cleanPath(p)
	if err != nil {
		fail(w, 400, err)
		return
	}
	name := path.Base(p)
	a := []string{"dump", "--no-lock", ver, p}
	if dir {
		a = []string{"dump", "--no-lock", "--archive", "zip", ver, p}
		if name == "/" {
			name = h.Name
		}
		name += ".zip"
	}
	c := h.restic(r.Context(), a...)
	out, err := c.StdoutPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		fail(w, 500, err)
		return
	}
	b := make([]byte, 64<<10)
	n, err := io.ReadFull(out, b)
	if err == io.EOF {
		if err := c.Wait(); err != nil {
			fail(w, 400, errors.New("讀不到這個檔案"))
			return
		}
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", disposition("attachment", name))
	w.Write(b[:n])
	io.Copy(w, out)
	if err := c.Wait(); err != nil && c.ProcessState != nil && !c.ProcessState.Success() {
		panic(http.ErrAbortHandler) // the other side must not take half a file for a whole one
	}
}

// restoreTo puts a file or folder into a new folder of a share.
func (h PC) restoreTo(ver, p, share string) (*Job, error) {
	p, err := cleanPath(p)
	if err != nil {
		return nil, err
	}
	s := view()
	sh := s.share(share)
	if sh == nil || shareLocked(*sh) {
		return nil, errors.New("請選擇目的資料夾")
	}
	dst := filepath.Join(sh.path(), "還原-"+safeName(h.Name)+"-"+time.Now().Format("20060102-150405"))
	return startJob("還原電腦「"+h.Name+"」的檔案", func(log func(string)) error {
		a := []string{"restore", ver + ":" + path.Dir(p), "--no-lock", "--target", dst, "--include", "/" + path.Base(p)}
		if p == "/" {
			a = []string{"restore", ver, "--no-lock", "--target", dst}
		}
		// Owners, links to devices and rights of the other computer mean
		// nothing here; the files get those of the folder.
		if _, err := h.resticOut(append(a, "--exclude-xattr", "*")...); err != nil {
			return err
		}
		if _, err := runOpt(cmdOpt{Timeout: 6 * time.Hour}, "find", dst, "-xdev", "(", "-type", "b", "-o", "-type", "c", "-o", "-type", "p", "-o", "-type", "s", ")", "-delete"); err != nil {
			return err
		}
		if _, err := runOpt(cmdOpt{Timeout: 6 * time.Hour}, "chmod", "-R", "u=rwX,go=,a-st", dst); err != nil {
			return err
		}
		if _, err := runOpt(cmdOpt{Timeout: 6 * time.Hour}, "chown", "-R", "-h", "root:root", dst); err != nil {
			return err
		}
		_, err := runOpt(cmdOpt{Timeout: 6 * time.Hour}, "setfacl", "-R", "-P", "--set", aclSpec(*sh), dst)
		return err
	}), nil
}

func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, s)
	if strings.Trim(s, ". ") == "" {
		return "_"
	}
	return s
}
