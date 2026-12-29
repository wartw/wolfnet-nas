package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/user"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	esbuild "github.com/evanw/esbuild/pkg/api"
	"golang.org/x/sys/unix"
)

/*
Functions

A function is a small program in JavaScript or TypeScript that runs in workerd,
Cloudflare's open-source runtime for Workers, when somebody opens its address,
at set times, or when a file arrives. KV, D1 and R2 work as they do there.

workerd says itself that it is no hardened sandbox, so every function gets a
process of its own with its own account, and systemd shuts that in: it sees no
file of the NAS but its own data, starts no program, and has a limit on memory
and processor. A table in nftables keeps it from the NAS and the network at
home; only the internet is open. Two sockets lead in: one for the proxy, which
checks the key, and one for nasd.

  <share>/.functions/<id>/code   the program, only for root
  <share>/.functions/<id>/data   KV, D1 and schedules, of the function's account
  /run/nas-fn/<id>               the settings of workerd and the sockets

.functions lies in a shared folder so that snapshots and backups hold it. It is
immutable, since people who may write in the folder could otherwise put
something else in its place.
*/

type FnVar struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Secret bool   `json:"secret"`
}

type FnBucket struct {
	Bind   string `json:"bind"`
	Bucket string `json:"bucket"`
	RW     bool   `json:"rw"`
}

type FnDir struct {
	Bind  string `json:"bind"`
	Share string `json:"share"`
	Path  string `json:"path"`
	RW    bool   `json:"rw"`
	Watch bool   `json:"watch"` // run when a file arrives
}

type Fn struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	On      bool       `json:"on"`
	Owner   string     `json:"owner"` // who saved it; its buckets and folders are used as this account
	Share   string     `json:"share"`
	TS      bool       `json:"ts"`
	Port    int        `json:"port"`
	Open    bool       `json:"open"` // the address needs no key
	Key     string     `json:"key"`
	Vars    []FnVar    `json:"vars"`
	KV      []string   `json:"kv"`
	D1      []string   `json:"d1"`
	Buckets []FnBucket `json:"buckets"`
	Dirs    []FnDir    `json:"dirs"`
	Crons   []string   `json:"crons"`
	Mem     int        `json:"mem"`   // MB
	CPU     int        `json:"cpu"`   // percent of one core
	Secs    int        `json:"secs"`  // it is started again when it hangs for so long
	Disk    int        `json:"disk"`  // GB
	NoNet   bool       `json:"noNet"` // not even the internet
	Date    string     `json:"date"`  // compatibility date
	Access  string     `json:"access,omitempty"`
	Secret  string     `json:"secret,omitempty"`
}

const (
	fnDir     = ".functions"
	fnRun     = "/run/nas-fn"
	fnBin     = "/opt/nas/bin/workerd"
	fnDate    = "2026-12-25" // the newest that the bundled runtime knows
	fnMaxCode = 10 << 20
	fnPorts   = 5600 // the first port that is offered
)

//go:embed fn
var fnFS embed.FS

var (
	reFnBind = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	reFnDate = regexp.MustCompile(`^20\d\d-\d\d-\d\d$`)
)

func (f Fn) unit() string    { return "nas-fn-" + f.ID }
func (f Fn) store() string   { return "nas-fnstore-" + f.ID }
func (f Fn) account() string { return "nasfn-" + f.ID }
func (f Fn) run() string     { return fnRun + "/" + f.ID }
func (f Fn) needStore() bool { return len(f.Buckets)+len(f.Dirs) > 0 }

func (f Fn) dir(s State) string {
	h := s.share(f.Share)
	if h == nil {
		return ""
	}
	return h.path() + "/" + fnDir + "/" + f.ID
}

func (s *State) fn(id string) *Fn {
	for i := range s.Fns {
		if s.Fns[i].ID == id {
			return &s.Fns[i]
		}
	}
	return nil
}

func (s State) fnsIn(share string) (l []Fn) {
	for _, f := range s.Fns {
		if f.Share == share {
			l = append(l, f)
		}
	}
	return l
}

// fnUsing names a function that keeps its data in a folder, or opens it.
func (s State) fnUsing(share string) string {
	for _, f := range s.Fns {
		if f.Share == share || slices.ContainsFunc(f.Dirs, func(d FnDir) bool { return d.Share == share }) {
			return f.Name
		}
	}
	return ""
}

// ---- what a person may set ----

func (f *Fn) check(s State, old *Fn) error {
	f.Name = strings.TrimSpace(f.Name)
	if f.Name == "" || len([]rune(f.Name)) > 40 {
		return errors.New("請填名稱，最多 40 字")
	}
	if err := oneLine("名稱", f.Name); err != nil {
		return err
	}
	for _, x := range s.Fns {
		if x.ID != f.ID && x.Name == f.Name {
			return errors.New("已經有同名的函式")
		}
	}
	h := s.share(f.Share)
	switch {
	case h == nil || shareLocked(*h):
		return errors.New("請選擇一個可用的共享資料夾來存放資料")
	case h.Lock.On:
		return errors.New("啟用檔案上鎖的資料夾不能存放函式的資料")
	case s.S3.Enabled && s.S3.Share == h.Name:
		return errors.New("這個資料夾正由 S3 伺服器使用，請選別的")
	}
	if f.Port < 1024 || f.Port > 65535 {
		return errors.New("連接埠請用 1024 到 65535")
	}
	for _, x := range s.Fns {
		if x.ID != f.ID && x.Port == f.Port {
			return fmt.Errorf("連接埠 %d 已經給函式「%s」使用", f.Port, x.Name)
		}
	}
	if old == nil || !old.On || old.Port != f.Port {
		if err := freePort(fmt.Sprintf("tcp:%d", f.Port)); err != nil {
			return err
		}
	}
	if f.Mem < 64 || f.Mem > 3584 {
		return errors.New("記憶體請用 64 到 3584 MB")
	}
	if f.CPU < 5 || f.CPU > 800 {
		return errors.New("處理器請用 5% 到 800%")
	}
	if f.Secs < 5 || f.Secs > 3600 {
		return errors.New("時間上限請用 5 到 3600 秒")
	}
	if f.Disk < 1 || f.Disk > 10000 {
		return errors.New("資料上限請用 1 到 10000 GB")
	}
	if _, err := time.Parse("2006-01-02", f.Date); err != nil || !reFnDate.MatchString(f.Date) || f.Date > fnDate {
		return errors.New("相容日期要像 2026-12-01，最新到 " + fnDate)
	}
	names := map[string]bool{}
	bind := func(n string) error {
		if !reFnBind.MatchString(n) {
			return fmt.Errorf("變數名稱「%s」不正確，只能用英文、數字和 _，不能以數字開頭", n)
		}
		if names[n] {
			return fmt.Errorf("變數名稱「%s」重複了", n)
		}
		names[n] = true
		return nil
	}
	for i, v := range f.Vars {
		if err := bind(v.Name); err != nil {
			return err
		}
		if v.Secret && v.Value == "" && old != nil {
			if j := slices.IndexFunc(old.Vars, func(x FnVar) bool { return x.Name == v.Name }); j >= 0 {
				f.Vars[i].Value = old.Vars[j].Value
			}
		}
		if v.Secret && f.Vars[i].Value == "" {
			return fmt.Errorf("請輸入變數「%s」的內容", v.Name)
		}
		if len(v.Value) > 64<<10 || strings.ContainsRune(v.Value, 0) {
			return fmt.Errorf("變數「%s」的內容不正確", v.Name)
		}
	}
	for _, l := range [][]string{f.KV, f.D1} {
		for _, n := range l {
			if err := bind(n); err != nil {
				return err
			}
		}
	}
	for _, b := range f.Buckets {
		if err := bind(b.Bind); err != nil {
			return err
		}
		if !reBucket.MatchString(b.Bucket) {
			return errors.New("請選擇儲存桶")
		}
	}
	if len(f.Buckets) > 0 && !s.S3.Enabled {
		return errors.New("要使用儲存桶，請先到「S3 儲存」啟用 S3 伺服器")
	}
	for i := range f.Dirs {
		d := &f.Dirs[i]
		if err := bind(d.Bind); err != nil {
			return err
		}
		x := s.share(d.Share)
		if x == nil || shareLocked(*x) {
			return errors.New("請選擇函式可以使用的共享資料夾")
		}
		if x.Lock.On {
			return errors.New("函式不能使用啟用檔案上鎖的資料夾「" + x.Name + "」")
		}
		d.Path = strings.Trim(path.Clean("/"+strings.TrimSpace(d.Path)), "/")
		if d.Path != "" && dirKey(d.Path) != nil || oneLine("路徑", d.Path) != nil {
			return errors.New("資料夾路徑不正確")
		}
		if i := statIn(x.path(), d.Path); i == nil || !i.IsDir() {
			return errors.New("找不到資料夾「" + path.Join(x.Name, d.Path) + "」")
		}
	}
	crons := []string{}
	for _, c := range f.Crons {
		if c = strings.Join(strings.Fields(c), " "); c == "" || slices.Contains(crons, c) {
			continue
		}
		if len(strings.Fields(c)) != 5 || len(c) > 200 {
			return errors.New("定時「" + c + "」不正確，要有 5 個欄位，例如 0 19 * * *")
		}
		crons = append(crons, c)
	}
	if f.Crons = crons; len(crons) > 20 {
		return errors.New("最多 20 個定時")
	}
	return nil
}

// statIn looks at a path in a folder without leaving it over a link.
func statIn(dir, p string) fs.FileInfo {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer r.Close()
	i, _ := r.Stat(firstOf(p, "."))
	return i
}

// ---- the program ----

// compileFn checks the program and turns TypeScript into JavaScript.
func compileFn(code string, ts bool) (string, error) {
	if len(code) > fnMaxCode {
		return "", errors.New("程式太大，最多 10 MB")
	}
	o := esbuild.TransformOptions{Loader: esbuild.LoaderJS, Format: esbuild.FormatESModule, Target: esbuild.ESNext, Charset: esbuild.CharsetUTF8, LogLevel: esbuild.LogLevelSilent}
	if ts {
		o.Loader = esbuild.LoaderTS
	}
	r := esbuild.Transform(code, o)
	if len(r.Errors) > 0 {
		e := r.Errors[0]
		if e.Location != nil {
			return "", fmt.Errorf("程式第 %d 行有錯：%s", e.Location.Line, e.Text)
		}
		return "", errors.New("程式有錯：" + e.Text)
	}
	if ts {
		return string(r.Code), nil
	}
	return code, nil
}

// capText writes a string for the settings of workerd.
func capText(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range strings.ToValidUTF8(s, "\uFFFD") {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, "\\x%02x", r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func capJSON(v any) string {
	b, _ := json.Marshal(v)
	return capText(string(b))
}

// config writes the settings of workerd. Names of services never come from the
// person.
func (f Fn) config() string {
	kv := func(name, ns string) string {
		return fmt.Sprintf("(name = %s, kvNamespace = (name = \"kv\", props = (json = %s)))", capText(name), capJSON(map[string]string{"namespace": ns}))
	}
	d1 := func(name, db string) string {
		return fmt.Sprintf("(name = %s, wrapped = (moduleName = \"cloudflare-internal:d1-api\", innerBindings = [(name = \"fetcher\", service = (name = \"d1\", props = (json = %s)))]))", capText(name), capJSON(map[string]string{"database": db}))
	}
	mine, admin := []string{}, []string{`(name = "MAIN", service = "main")`}
	for _, v := range f.Vars {
		mine = append(mine, fmt.Sprintf("(name = %s, text = %s)", capText(v.Name), capText(v.Value)))
	}
	for _, n := range f.KV {
		mine, admin = append(mine, kv(n, n)), append(admin, kv("kv:"+n, n))
	}
	for _, n := range f.D1 {
		mine, admin = append(mine, d1(n, n)), append(admin, d1("d1:"+n, n))
	}
	r2 := []string{}
	for _, b := range f.Buckets {
		r2 = append(r2, b.Bind)
	}
	for _, d := range f.Dirs {
		r2 = append(r2, d.Bind)
	}
	for _, n := range r2 {
		mine = append(mine, fmt.Sprintf("(name = %s, r2Bucket = (name = \"r2\", props = (json = %s)))", capText(n), capJSON(map[string]string{"bucket": n})))
	}
	svc := []string{}
	disk := func(name, dir string) {
		svc = append(svc, fmt.Sprintf("(name = %q, disk = (path = \"/data/%s\", writable = true))", name, dir))
	}
	// bundled adds one of the services that come with workerd.
	bundled := func(name, flags, class, bindings string) {
		w := fmt.Sprintf("modules = [(name = \"%s.js\", bundled = \"/workerd/%s.js\")], compatibilityDate = \"2026-01-01\"", name, name)
		if flags != "" {
			w += ", compatibilityFlags = [" + flags + "]"
		}
		if class != "" {
			w += fmt.Sprintf(", durableObjectNamespaces = [(className = %q, uniqueKey = %q, enableSql = true)], durableObjectStorage = (localDisk = \"%s-disk\")", class, class, name)
			disk(name+"-disk", name)
		}
		svc = append(svc, fmt.Sprintf("(name = %q, worker = (%s, bindings = [%s]))", name, w, bindings))
	}
	const events = `"service_binding_extra_handlers"`
	if len(f.KV) > 0 {
		disk("kv-blobs", "kv/blobs")
		bundled("kv", "", "KVNamespace", `(name = "SHARD", durableObjectNamespace = "KVNamespace"), (name = "BLOBS", service = "kv-blobs")`)
	}
	if len(f.D1) > 0 {
		bundled("d1", "", "D1Database", `(name = "DATABASE", durableObjectNamespace = "D1Database")`)
	}
	if len(r2) > 0 {
		svc = append(svc, `(name = "blobs", external = (address = "unix:/store.sock", http = ()))`)
		bundled("r2", "", "", `(name = "BLOBS", service = "blobs")`)
	}
	if len(f.Crons) > 0 {
		admin = append(admin, `(name = "CRON", service = "cron")`)
		// TEST_CLOCK is how it tells when it runs next. Only nasd can ask.
		bundled("cron", events, "Schedule", `(name = "SCHEDULE", durableObjectNamespace = "Schedule"), (name = "CRONS", json = `+capJSON(map[string][]string{"main": f.Crons})+`), (name = "main", service = "main"), (name = "TEST_CLOCK", json = "true")`)
	}
	allow := `allow = ["public"]`
	if f.NoNet {
		allow = `allow = []`
	}
	list := func(l []string) string { return strings.Join(l, ",\n    ") }
	return `using Workerd = import "/workerd/workerd.capnp";
const config :Workerd.Config = (
  internetProxy = (),
  logging = (stdoutPrefix = "", stderrPrefix = ""),
  services = [
    (name = "main", worker = (
      modules = [(name = "index.js", esModule = embed "index.js")],
      compatibilityDate = ` + capText(f.Date) + `, compatibilityFlags = [` + f.flags() + `],
      limits = (memoryMb = ` + strconv.Itoa(f.Mem) + `), cacheApiOutbound = "cache", tails = ["log"],
      bindings = [` + list(mine) + `])),
    (name = "admin", worker = (
      modules = [(name = "admin.js", esModule = embed "admin.js")],
      compatibilityDate = "2026-12-01", compatibilityFlags = [` + events + `],
      bindings = [` + list(admin) + `])),
    (name = "log", worker = (modules = [(name = "log.js", esModule = embed "log.js")], compatibilityDate = "2026-12-01")),
    (name = "cache", cache = (path = "/data/cache")),
    (name = "internet", network = (` + allow + `, tlsOptions = (trustBrowserCas = true))),
    ` + list(svc) + `],
  sockets = [
    (name = "http", http = (forwardedProtoHeader = "X-Forwarded-Proto", cfBlobHeader = "` + fnCfHeader + `"), service = "main"),
    (name = "admin", http = (), service = "admin")]);
`
}

// flags: since 2026-08-04 workerd has the Node.js modules without being asked.
func (f Fn) flags() string {
	if f.Date < "2026-08-04" {
		return `"nodejs_compat"`
	}
	return ""
}

// ---- systemd ----

const fnUnit = `# Written by nasd %[1]s
[Unit]
Description=NAS function %[2]s
Requires=%[3]s.socket
After=network-online.target %[3]s.socket
StartLimitIntervalSec=120
StartLimitBurst=6

[Service]
ExecStart=/opt/nas/bin/workerd serve --experimental --socket-fd http=3 --socket-fd admin=4 /fn/config.capnp config
Sockets=%[3]s.socket
User=%[4]s
Group=%[4]s
UMask=0077
WorkingDirectory=/data
Environment=HOME=/tmp
Restart=on-failure
RestartSec=3
TimeoutStopSec=15
MemoryMax=%[5]dM
MemorySwapMax=0
CPUQuota=%[6]d%%
CPUWeight=50
IOWeight=50
TasksMax=128
LimitNOFILE=16384
OOMPolicy=stop
LogRateLimitIntervalSec=30
LogRateLimitBurst=3000
# An empty world. No other setting may name "/": systemd keeps only one of them.
TemporaryFileSystem=/:ro /tmp:rw,noexec,nosuid,nodev,size=64M,mode=1777
BindReadOnlyPaths=/usr/lib/x86_64-linux-gnu /lib/x86_64-linux-gnu /lib64 /opt/nas/bin/workerd %[7]s:/fn
BindReadOnlyPaths=-/etc/ssl/certs -/usr/share/ca-certificates -/usr/local/share/ca-certificates -/etc/resolv.conf -/etc/nsswitch.conf -/etc/hosts -/etc/localtime
BindPaths=%[8]s
NoExecPaths=/data
PrivateDevices=yes
PrivateIPC=yes
NoNewPrivileges=yes
CapabilityBoundingSet=
ProtectProc=invisible
ProtectClock=yes
ProtectHostname=yes
ProtectKernelLogs=yes
ProtectKernelModules=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
LockPersonality=yes
RemoveIPC=yes
SystemCallArchitectures=native
SystemCallFilter=@system-service
SystemCallFilter=~@privileged @resources @keyring
SystemCallErrorNumber=EPERM
`

const fnSocket = `# Written by nasd
[Unit]
Description=NAS function %[1]s

[Socket]
ListenStream=%[2]s/http.sock
ListenStream=%[2]s/admin.sock
SocketMode=0600
DirectoryMode=0711
`

const storeUnit = `# Written by nasd %[1]s
[Unit]
Description=Files of the NAS function %[2]s
Requires=%[3]s.socket
After=%[3]s.socket

[Service]
ExecStart=/opt/nas/bin/nasd fn-store
User=%[4]s
LoadCredential=conf:%[5]s/store.json
Restart=on-failure
RestartSec=3
MemoryMax=512M
TasksMax=128
NoNewPrivileges=yes
CapabilityBoundingSet=
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictNamespaces=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
IPAddressDeny=any
IPAddressAllow=127.0.0.1
InaccessiblePaths=-/var/lib/nasd -/run/nasd -/run/docker.sock -/run/containerd -/run/dbus
SystemCallFilter=@system-service
%[6]s`

const storeSocket = `# Written by nasd
[Unit]
Description=Files of the NAS function %[1]s

[Socket]
ListenStream=%[2]s/store.sock
SocketMode=0600
SocketUser=%[3]s
DirectoryMode=0711
`

// fnFile is one file that a function needs in /run.
type fnFile struct {
	path, text string
	mode       os.FileMode
	gid        int
}

// files lists everything that systemd and workerd read about a function.
func (f Fn) files(s State, js string, gid int) ([]fnFile, error) {
	conf := f.run() + "/conf"
	l := []fnFile{{conf + "/config.capnp", f.config(), 0o640, gid}, {conf + "/index.js", js, 0o640, gid}}
	for _, n := range []string{"admin.js", "log.js"} {
		b, err := fnFS.ReadFile("fn/" + n)
		if err != nil {
			return nil, err
		}
		l = append(l, fnFile{conf + "/" + n, string(b), 0o640, gid})
	}
	// Over a link, since a path with a space in it cannot be written in the
	// same way for every version of systemd.
	binds := f.run() + "/data:/data"
	const units = "/run/systemd/system/"
	if f.needStore() {
		c := storeConf{ID: f.ID, Region: s.S3.Region, Access: f.Access, Secret: f.Secret, S3: fmt.Sprintf("http://127.0.0.1:%d", s.S3.Port)}
		if s.S3.TLS {
			c.S3 = "https" + c.S3[4:]
		}
		rw := ""
		for _, b := range f.Buckets {
			c.Binds = append(c.Binds, storeBind{Bind: b.Bind, Bucket: b.Bucket, RW: b.RW})
		}
		for _, d := range f.Dirs {
			h := s.share(d.Share)
			if h == nil {
				return nil, errors.New("找不到共享資料夾「" + d.Share + "」")
			}
			p := path.Join(h.path(), d.Path)
			c.Binds = append(c.Binds, storeBind{Bind: d.Bind, Dir: p, RW: d.RW})
			if d.RW {
				rw += "ReadWritePaths=" + unitWord(p) + "\n"
			}
		}
		b, _ := json.Marshal(c)
		l = append(l, fnFile{f.run() + "/store.json", string(b), 0o600, 0},
			fnFile{units + f.store() + ".socket", fmt.Sprintf(storeSocket, f.ID, f.run(), f.account()), 0o644, 0},
			fnFile{units + f.store() + ".service", fmt.Sprintf(storeUnit, version, f.ID, f.store(), f.Owner, f.run(), rw), 0o644, 0})
		binds += " " + f.run() + "/store.sock:/store.sock"
	}
	// Next to the program itself workerd needs some memory for KV, D1 and R2.
	return append(l, fnFile{units + f.unit() + ".socket", fmt.Sprintf(fnSocket, f.ID, f.run()), 0o644, 0},
		fnFile{units + f.unit() + ".service", fmt.Sprintf(fnUnit, version, f.ID, f.unit(), f.account(), f.Mem+384, f.CPU, f.run()+"/conf", binds), 0o644, 0}), nil
}

// ---- the folder ----

var fnRootMu sync.Mutex

// withFnRoot opens .functions of a shared folder for a change.
func withFnRoot(h Share, fn func(r *os.Root) error) error {
	fnRootMu.Lock()
	defer fnRootMu.Unlock()
	top, err := os.OpenRoot(h.path())
	if err != nil {
		return err
	}
	defer top.Close()
	made := false
	if err := top.Mkdir(fnDir, 0o700); err == nil {
		made = true
	} else if !errors.Is(err, fs.ErrExist) {
		return err
	}
	f, err := top.OpenFile(fnDir, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY, 0)
	if err != nil {
		return fmt.Errorf("「%s」裡的 %s 無法使用：%w", h.Name, fnDir, err)
	}
	defer f.Close()
	if made { // it got the permissions of the folder around it
		if err := bareDir(f, 0o711); err != nil {
			return err
		}
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return err
	}
	_, xe := unix.Fgetxattr(int(f.Fd()), "system.posix_acl_access", nil)
	if n, _ := flags(f); n&flImmut == 0 && !made && (st.Uid != 0 || st.Mode&0o022 != 0 || xe == nil) {
		return fmt.Errorf("「%s」裡已經有一個不是系統建立的 %s，請先改名或刪除", h.Name, fnDir)
	}
	r, err := os.OpenRoot(fmt.Sprintf("/proc/self/fd/%d", f.Fd())) // this very folder, whatever its name is now
	if err != nil {
		return err
	}
	defer r.Close()
	if err := setImmutable(f, false); err != nil {
		return err
	}
	defer setImmutable(f, true)
	return fn(r)
}

// bareDir gives a folder to root alone, without the rights that it inherited.
func bareDir(f *os.File, mode os.FileMode) error {
	for _, a := range []string{"system.posix_acl_default", "system.posix_acl_access"} {
		if err := unix.Fremovexattr(int(f.Fd()), a); err != nil && !errors.Is(err, unix.ENODATA) && !errors.Is(err, unix.ENOTSUP) {
			return err
		}
	}
	if err := f.Chown(0, 0); err != nil {
		return err
	}
	return f.Chmod(mode)
}

// saveCode writes the program. Data that is there stays.
func (f Fn) saveCode(h Share, code string) error {
	return withFnRoot(h, func(r *os.Root) error {
		for _, d := range []struct {
			name string
			mode os.FileMode
		}{{f.ID, 0o711}, {f.ID + "/code", 0o700}, {f.ID + "/data", 0o700}} {
			err := r.Mkdir(d.name, 0o700)
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			if err != nil {
				return err
			}
			x, err := r.Open(d.name)
			if err != nil {
				return err
			}
			err = bareDir(x, d.mode)
			x.Close()
			if err != nil {
				return err
			}
		}
		p := f.ID + "/code/"
		if err := r.WriteFile(p+"new", []byte(code), 0o600); err != nil {
			return err
		}
		return r.Rename(p+"new", p+"index")
	})
}

func (f Fn) code(s State) (string, error) {
	if h := s.share(f.Share); h == nil || shareLocked(*h) {
		return "", errors.New("「" + f.Share + "」已上鎖或尚未掛載，請先解鎖")
	}
	r, err := os.OpenRoot(f.dir(s))
	if err != nil {
		return "", err
	}
	defer r.Close()
	b, err := r.ReadFile("code/index")
	return string(b), err
}

// ownData gives the data to the account of the function, which has another
// number after a move to a new machine.
func (f Fn) ownData(s State, uid, gid int) error {
	data := f.dir(s) + "/data"
	r, err := os.OpenRoot(data)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, d := range []string{"kv", "kv/blobs", "d1", "cron", "cache"} {
		if err := r.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	if _, err := run("chown", "-R", "-h", "-P", fmt.Sprintf("%d:%d", uid, gid), data); err != nil {
		return err
	}
	return nil
}

// ---- the network ----

// fnNets are the networks no function may reach: this machine and those that
// are not public.
const fnNets4 = "0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.0.0.0/24, 192.168.0.0/16, 198.18.0.0/15, 224.0.0.0/3"
const fnNets6 = "::/127, 64:ff9b::/96, 64:ff9b:1::/48, fc00::/7, fe80::/10, fec0::/10, ff00::/8"

// fnTable writes the rules. workerd refuses private addresses by itself; these
// also hold when it has a hole, and for the public addresses of the NAS.
func fnTable(all, noNet []int, dns []string) string {
	var b strings.Builder
	b.WriteString("table inet nasfn\ndelete table inet nasfn\n")
	if len(all) == 0 {
		return b.String()
	}
	set := func(l []int) string { return strings.Trim(strings.ReplaceAll(fmt.Sprint(l), " ", ", "), "[]") }
	b.WriteString("table inet nasfn {\n\tchain out {\n\t\ttype filter hook output priority 0; policy accept;\n\t\tmeta skuid { " + set(all) + " } jump fn\n\t}\n\tchain fn {\n")
	if len(noNet) > 0 {
		b.WriteString("\t\tmeta skuid { " + set(noNet) + " } counter reject\n")
	}
	for _, d := range dns {
		v := "ip"
		if strings.Contains(d, ":") {
			v = "ip6"
		}
		fmt.Fprintf(&b, "\t\t%s daddr %s meta l4proto { tcp, udp } th dport 53 accept\n", v, d)
	}
	fmt.Fprintf(&b, "\t\tfib daddr type { local, broadcast, multicast } counter reject\n\t\tip daddr { %s } counter reject\n\t\tip6 daddr { %s } counter reject\n\t}\n}\n", fnNets4, fnNets6)
	return b.String()
}

func nameservers(conf string) (l []string) {
	for _, x := range strings.Split(conf, "\n") {
		if f := strings.Fields(x); len(f) > 1 && f[0] == "nameserver" {
			a, _, _ := strings.Cut(f[1], "%")
			if net.ParseIP(a) != nil {
				l = append(l, a)
			}
		}
	}
	return l
}

var fnNet = struct {
	sync.Mutex
	last string
}{}

func applyFnNet() error {
	fnNet.Lock()
	defer fnNet.Unlock()
	var all, no []int
	for _, f := range view().Fns {
		if u, err := user.Lookup(f.account()); err == nil {
			n, _ := strconv.Atoi(u.Uid)
			if all = append(all, n); f.NoNet {
				no = append(no, n)
			}
		}
	}
	b, _ := os.ReadFile("/etc/resolv.conf")
	t := fnTable(all, no, nameservers(string(b)))
	if t == fnNet.last {
		if _, err := run("nft", "list", "table", "inet", "nasfn"); err == nil || len(all) == 0 {
			return nil
		}
	}
	if _, err := runOpt(cmdOpt{Stdin: t, Timeout: time.Minute}, "nft", "-f", "-"); err != nil {
		return fmt.Errorf("函式的網路限制沒有套用，所以不啟動：%w", err)
	}
	fnNet.last = t
	return nil
}

// ---- starting and stopping ----

type fnLive struct {
	mu   sync.Mutex // one change at a time
	busy sync.Mutex // one look at its folders at a time

	st     sync.Mutex
	why    string    // why it does not run
	tried  time.Time // last failed start
	silent time.Time // no answer since
	size   int64
	sized  time.Time
}

var fnLives sync.Map

func (f Fn) live() *fnLive {
	x, _ := fnLives.LoadOrStore(f.ID, &fnLive{})
	return x.(*fnLive)
}

func (l *fnLive) set(why string) {
	l.st.Lock()
	if l.why = why; why != "" {
		l.tried = time.Now()
	}
	l.silent = time.Time{}
	l.st.Unlock()
}

func fnClient(f Fn, sock string, wait time.Duration) *http.Client {
	return &http.Client{Timeout: wait, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{DisableKeepAlives: true, DisableCompression: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", f.run()+"/"+sock)
		}}}
}

// ask talks to the side of the function that is only for nasd.
func (f Fn) ask(what string, q, out any, wait time.Duration) error {
	b, _ := json.Marshal(q)
	r, err := http.NewRequest("POST", "http://nas/"+what, bytes.NewReader(b))
	if err != nil {
		return err
	}
	a, err := fnClient(f, "admin.sock", wait).Do(r)
	if err != nil {
		return errors.New("函式沒有回應：" + bareErr(err).Error())
	}
	defer a.Body.Close()
	b, err = io.ReadAll(io.LimitReader(a.Body, 64<<20))
	if err != nil {
		return err
	}
	if a.StatusCode != 200 {
		var e struct{ Error string }
		json.Unmarshal(b, &e)
		return errors.New(firstOf(e.Error, "函式發生錯誤，請看記錄"))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}

func fnAccount(name string) (uid, gid int, err error) {
	u, err := user.Lookup(name)
	if err != nil {
		if _, err := run("useradd", "--system", "--no-create-home", "--home-dir", "/", "--shell", "/usr/sbin/nologin", "--user-group", name); err != nil {
			return 0, 0, err
		}
		if u, err = user.Lookup(name); err != nil {
			return 0, 0, err
		}
	}
	uid, _ = strconv.Atoi(u.Uid)
	gid, _ = strconv.Atoi(u.Gid)
	if uid == 0 || gid == 0 {
		return 0, 0, errors.New("帳號設定錯誤")
	}
	return uid, gid, nil
}

// startFn brings a function up, or up to date. One that already runs with the
// same settings is left alone.
func startFn(f Fn) error {
	err := bringUp(f)
	why := ""
	if err != nil {
		why = err.Error()
	}
	f.live().set(why)
	return err
}

func bringUp(f Fn) error {
	s := view()
	h := s.share(f.Share)
	if h == nil || shareLocked(*h) {
		return errors.New("「" + f.Share + "」已上鎖或尚未掛載，解鎖後會自動啟動")
	}
	if !exists(fnBin) {
		return errors.New("系統裡少了執行引擎，請重新安裝 NAS 系統")
	}
	if f.needStore() {
		u := s.user(f.Owner)
		if u == nil || u.off() || !u.Admin {
			return errors.New("帳號 " + f.Owner + " 不能使用，或已經不是管理員。請由管理員重新儲存這個函式")
		}
		for _, d := range f.Dirs {
			if x := s.share(d.Share); x == nil || shareLocked(*x) {
				return errors.New("「" + d.Share + "」已上鎖或尚未掛載，解鎖後會自動啟動")
			}
		}
	}
	code, err := f.code(s)
	if err != nil {
		return fmt.Errorf("讀不到函式的程式：%w", err)
	}
	js, err := compileFn(code, f.TS)
	if err != nil {
		return err
	}
	uid, gid, err := fnAccount(f.account())
	if err != nil {
		return err
	}
	if err := applyFnNet(); err != nil {
		return err
	}
	if _, _, err := fnAccount(gateUser); err != nil {
		return err
	}
	l, err := f.files(s, js, gid)
	if err != nil {
		return err
	}
	same := unitActive(f.unit())
	for _, x := range l {
		b, err := os.ReadFile(x.path)
		same = same && err == nil && string(b) == x.text
	}
	if same {
		return nil
	}
	haltFn(f)
	if err := f.ownData(s, uid, gid); err != nil {
		return err
	}
	if err := errors.Join(os.MkdirAll(f.run()+"/conf", 0o711), os.Chmod(fnRun, 0o711), os.Chmod(f.run(), 0o711), os.Chown(f.run()+"/conf", 0, gid), os.Chmod(f.run()+"/conf", 0o750)); err != nil {
		return err
	}
	os.Remove(f.run() + "/data")
	if err := os.Symlink(f.dir(s)+"/data", f.run()+"/data"); err != nil {
		return err
	}
	for _, x := range l {
		if err := writeFile(x.path, x.text, x.mode); err != nil {
			return err
		}
		if err := os.Chown(x.path, 0, x.gid); err != nil {
			return err
		}
	}
	if _, err := run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	if f.needStore() {
		if _, err := run("systemctl", "start", f.store()+".socket"); err != nil {
			return err
		}
	}
	if _, err := run("systemctl", "start", f.unit()+".socket"); err != nil {
		return err
	}
	_, proxy, err := fnAccount(gateUser)
	if err != nil {
		return err
	}
	if err := errors.Join(os.Chown(f.run()+"/http.sock", 0, proxy), os.Chmod(f.run()+"/http.sock", 0o660)); err != nil {
		return err
	}
	from := time.Now()
	run("systemctl", "start", "--no-block", f.unit())
	for time.Since(from) < 90*time.Second {
		if err = f.ask("ping", nil, nil, 10*time.Second); err == nil {
			break
		}
		if out, _ := run("systemctl", "show", "-p", "NRestarts", "-p", "ActiveState", f.unit()); !strings.Contains(out, "NRestarts=0") || strings.Contains(out, "ActiveState=failed") {
			break // it ended by itself
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err == nil && len(f.Crons) > 0 {
		_, err = f.next()
	}
	if err != nil {
		why := fnStartError(f, from)
		haltFn(f)
		return errors.New("函式沒有啟動：" + firstOf(why, err.Error()))
	}
	return nil
}

// next tells when the function runs by itself.
func (f Fn) next() (time.Time, error) {
	var x struct{ At map[string]int64 }
	if err := f.ask("next", nil, &x, 30*time.Second); err != nil {
		return time.Time{}, err
	}
	if x.At["main"] == 0 {
		return time.Time{}, errors.New("定時不正確")
	}
	return time.UnixMilli(x.At["main"]), nil
}

var reFnFail = regexp.MustCompile(`(?m)^service (\w+): (Uncaught .*(?:\n  +at .*)?)`)

// fnStartError finds in the log why workerd gave up.
func fnStartError(f Fn, from time.Time) string {
	out, _ := run("journalctl", "-u", f.unit(), "--since", "@"+strconv.FormatInt(from.Unix(), 10), "-o", "cat", "--no-pager", "-n", "200")
	if m := reFnFail.FindStringSubmatch(out); m != nil {
		t := strings.TrimPrefix(m[2], "Uncaught ")
		t = strings.ReplaceAll(t, "file:///bundle/", "")
		if m[1] == "cron" {
			return "定時不正確，" + strings.Split(strings.TrimPrefix(t, "Error: "), "\n")[0]
		}
		if n, ok := strings.CutPrefix(t, "Error: Module not found: "); ok {
			return "找不到模組 " + strings.Split(n, "\n")[0] + "。用到 npm 套件的程式，要先用 wrangler 或 esbuild 打包成一個檔案再貼上"
		}
		return t
	}
	return strings.TrimSpace(lastLines(cleanFnLog(out), 5))
}

var (
	reFnLine  = regexp.MustCompile(`^(\d{4}-\d\d-\d\d)T(\d\d:\d\d:\d\d)\S* (\S+?)\[\d+\]: (.*)$`)
	reFnNoise = regexp.MustCompile(`^(workerd/|details: |stack: |Received a ScheduledEvent but we lack|(Starting|Stopping|Started|Listening on|Closed) |\S+: (Consumed|Deactivated|Scheduled restart|Main process exited|Failed with|Killing process|Triggering))`)
	reFnUnit  = regexp.MustCompile(`^(Started|Stopped) nas-fn-`)
)

// cleanFnLog leaves out what only the makers of workerd and systemd can read.
func cleanFnLog(s string) string {
	l := []string{}
	for _, x := range strings.Split(s, "\n") {
		at := ""
		if m := reFnLine.FindStringSubmatch(x); m != nil {
			at, x = m[1]+" "+m[2]+"  ", m[4]
			if u := reFnUnit.FindStringSubmatch(x); m[3] == "systemd" && u != nil {
				l = append(l, at+map[string]string{"Started": "— 啟動 —", "Stopped": "— 停止 —"}[u[1]])
				continue
			}
		}
		if !reFnNoise.MatchString(x) {
			l = append(l, at+x)
		}
	}
	return strings.Join(l, "\n")
}

// haltFn stops the processes and closes the sockets.
func haltFn(f Fn) {
	u := []string{f.unit() + ".socket", f.unit() + ".service", f.store() + ".socket", f.store() + ".service"}
	run("systemctl", append([]string{"stop"}, u...)...)
	run("systemctl", append([]string{"reset-failed"}, u...)...)
}

// startFns is called when shared folders are there, stopFns before they go.
// share "" means all of them.
func (f Fn) uses(share string) bool {
	return share == "" || f.Share == share || slices.ContainsFunc(f.Dirs, func(d FnDir) bool { return d.Share == share })
}

func startFns(share string) {
	for _, f := range view().Fns {
		if !f.On || !f.uses(share) {
			continue
		}
		l := f.live()
		l.mu.Lock()
		if x := view(); x.fn(f.ID) != nil && x.fn(f.ID).On { // it may have changed meanwhile
			if err := startFn(*x.fn(f.ID)); err != nil {
				alert("fn-"+f.ID, "start", "warn", "函式「"+f.Name+"」沒有執行："+err.Error())
			}
		}
		l.mu.Unlock()
	}
	gateMu.Lock()
	applyGateway()
	gateMu.Unlock()
}

func stopFns(share string) {
	for _, f := range view().Fns {
		if f.uses(share) {
			l := f.live()
			l.mu.Lock()
			haltFn(f)
			l.set("「" + firstOf(share, f.Share) + "」暫時不能使用，之後會自動啟動")
			l.mu.Unlock()
		}
	}
}

// ---- changes ----

type FnReq struct {
	Fn
	Code string `json:"code"`
}

func sameAccess(a, b Fn) bool {
	return a.Owner == b.Owner && slices.Equal(a.Buckets, b.Buckets)
}

// saveFn makes a function or changes one. A program that does not start is
// refused, and the one before goes on.
func saveFn(q FnReq, by string) (string, error) {
	f, s := q.Fn, view()
	var old *Fn
	if f.ID != "" {
		if old = s.fn(f.ID); old == nil {
			return "", errors.New("找不到這個函式")
		}
		if f.Share != old.Share {
			return "", errors.New("資料的存放位置不能更換")
		}
		f.Key, f.Access, f.Secret, f.On = old.Key, old.Access, old.Secret, old.On
	} else {
		f.ID, f.Key, f.Access, f.Secret, f.On = randID(8), randID(20), "", "", true
	}
	f.Owner = by
	if err := f.check(s, old); err != nil {
		return "", err
	}
	if _, err := compileFn(q.Code, f.TS); err != nil {
		return "", err
	}
	l := f.live()
	l.mu.Lock()
	defer l.mu.Unlock()
	h := *s.share(f.Share)
	was := ""
	if old != nil {
		was, _ = old.code(s)
	}
	if err := f.saveCode(h, q.Code); err != nil {
		return "", err
	}
	if err := fnS3Key(&f, old); err != nil {
		if old != nil {
			old.saveCode(h, was)
		} else {
			f.wipe(h)
		}
		return "", err
	}
	put := func(f Fn) error {
		return update(func(s *State) error {
			if x := s.fn(f.ID); x != nil {
				*x = f
			} else {
				s.Fns = append(s.Fns, f)
			}
			return nil
		})
	}
	err := put(f)
	if err == nil && f.On {
		err = startFn(f)
	}
	if err == nil {
		return f.ID, openFn(f)
	}
	// Back to what was there.
	if old == nil {
		f.remove(h)
		return "", err
	}
	old.saveCode(h, was)
	if e := fnS3Key(old, &f); e != nil {
		event("error", "函式「"+f.Name+"」的 S3 權限沒有改回來："+e.Error())
	}
	put(*old)
	if old.On {
		if e := startFn(*old); e != nil {
			event("error", "函式「"+old.Name+"」沒有改回上一版："+e.Error())
		}
	}
	return "", err
}

// fnS3Key gives the function a key of its own to the S3 server, for its
// buckets only.
func fnS3Key(f, old *Fn) error {
	s := view()
	k := s.S3.key(f.Access)
	if len(f.Buckets) == 0 {
		if k != nil {
			if err := delS3Key(f.Access); err != nil {
				return err
			}
		}
		f.Access, f.Secret = "", ""
		return nil
	}
	if k != nil && k.User == f.Owner && old != nil && sameAccess(*f, *old) {
		return nil
	}
	bs, err := listBuckets()
	if err != nil {
		return err
	}
	want := map[string]string{}
	for _, b := range f.Buckets {
		if !slices.ContainsFunc(bs, func(x Bucket) bool { return x.Name == b.Bucket }) {
			return errors.New("找不到儲存桶「" + b.Bucket + "」")
		}
		if b.RW {
			want[b.Bucket] = "rw"
		} else if want[b.Bucket] == "" {
			want[b.Bucket] = "ro"
		}
	}
	if k != nil && k.User != f.Owner {
		if err := delS3Key(f.Access); err != nil {
			return err
		}
		k = nil
	}
	if k == nil {
		n, err := addS3Key(f.Owner, "user")
		if err != nil {
			return err
		}
		f.Access, f.Secret = n.Access, n.Secret
	}
	opMu.Lock()
	defer opMu.Unlock()
	return changeS3Key(f.Access, func(k *S3Key) { k.Buckets, k.Note = want, "函式："+f.Name })
}

func powerFn(id string, on bool) error {
	s := view()
	f := s.fn(id)
	if f == nil {
		return errors.New("找不到這個函式")
	}
	l := f.live()
	l.mu.Lock()
	defer l.mu.Unlock()
	if on && !f.On {
		if err := freePort(fmt.Sprintf("tcp:%d", f.Port)); err != nil {
			return err
		}
	}
	f.On = on
	var err error
	if on {
		err = startFn(*f)
	} else {
		haltFn(*f)
		l.set("")
	}
	if err != nil {
		return err
	}
	if err := update(func(s *State) error {
		if x := s.fn(id); x != nil {
			x.On = on
		}
		return nil
	}); err != nil {
		return err
	}
	return openFn(*f)
}

// openFn brings the address up to date, and waits for it to answer.
func openFn(f Fn) error {
	gateMu.Lock()
	err := applyGateway()
	gateMu.Unlock()
	for range 100 {
		if err != nil || !f.On {
			break
		}
		if c, e := net.DialTimeout("tcp", fmt.Sprint("127.0.0.1:", f.Port), time.Second); e == nil {
			c.Close()
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

func newFnKey(id string) error {
	if err := update(func(s *State) error {
		f := s.fn(id)
		if f == nil {
			return errors.New("找不到這個函式")
		}
		f.Key = randID(20)
		return nil
	}); err != nil {
		return err
	}
	gateMu.Lock()
	defer gateMu.Unlock()
	return applyGateway()
}

func (f Fn) wipe(h Share) error {
	return withFnRoot(h, func(r *os.Root) error { return r.RemoveAll(f.ID) })
}

// remove takes away everything of a function. Its mutex is held.
func (f Fn) remove(h Share) error {
	haltFn(f)
	if k := view(); k.S3.key(f.Access) != nil {
		if err := delS3Key(f.Access); err != nil {
			event("warn", "函式「"+f.Name+"」的 S3 金鑰沒有刪除，請到「S3 儲存」刪除："+err.Error())
		}
	}
	if err := f.wipe(h); err != nil {
		return err
	}
	if err := update(func(s *State) error {
		s.Fns = slices.DeleteFunc(s.Fns, func(x Fn) bool { return x.ID == f.ID })
		return nil
	}); err != nil {
		return err
	}
	for _, u := range []string{f.unit(), f.store()} {
		os.Remove("/run/systemd/system/" + u + ".socket")
		os.Remove("/run/systemd/system/" + u + ".service")
	}
	run("systemctl", "daemon-reload")
	os.RemoveAll(f.run())
	os.Remove(fnSeenFile(f.ID))
	run("userdel", f.account())
	applyFnNet()
	fnLives.Delete(f.ID)
	gateMu.Lock()
	defer gateMu.Unlock()
	return applyGateway()
}

func deleteFn(id string) error {
	s := view()
	f := s.fn(id)
	if f == nil {
		return errors.New("找不到這個函式")
	}
	h := s.share(f.Share)
	if h == nil || shareLocked(*h) {
		return errors.New("「" + f.Share + "」已上鎖或尚未掛載，請先解鎖")
	}
	l := f.live()
	l.mu.Lock()
	defer l.mu.Unlock()
	return f.remove(*h)
}

// ---- older data ----

// FnCopy is a place that holds an older state of a function.
type FnCopy struct {
	From string    `json:"from"` // the name of a snapshot, or a folder with a restored backup
	Snap bool      `json:"snap"`
	Time time.Time `json:"time"`
}

func (f Fn) copyDir(s State, from string, snap bool) string {
	h := s.share(f.Share)
	if h == nil {
		return ""
	}
	if snap {
		if !reSnap.MatchString(from) {
			return ""
		}
		return snapBase(&s, &User{Admin: true}, h) + "/" + from + "/" + fnDir + "/" + f.ID
	}
	if !strings.HasPrefix(from, "還原-") || strings.Contains(from, "/") {
		return ""
	}
	return path.Join(h.path(), from, h.path(), fnDir, f.ID)
}

func fnCopies(f Fn) []FnCopy {
	s, l := view(), []FnCopy{}
	if sn, err := listSnaps(f.Share); err == nil {
		for _, x := range sn {
			if exists(f.copyDir(s, x.Name, true) + "/code/index") {
				l = append(l, FnCopy{x.Name, true, x.Time})
			}
		}
	}
	if h := s.share(f.Share); h != nil {
		es, _ := os.ReadDir(h.path())
		for _, e := range es {
			if d := f.copyDir(s, e.Name(), false); d != "" && exists(d+"/code/index") {
				i, err := e.Info()
				if err == nil {
					l = append(l, FnCopy{e.Name(), false, i.ModTime()})
				}
			}
		}
	}
	slices.SortStableFunc(l, func(a, b FnCopy) int { return b.Time.Compare(a.Time) })
	return l
}

// restoreFn brings the program and the data back. What was there until now is
// only given up once the copy is complete.
func restoreFn(id, from string, snap bool) (*Job, error) {
	s := view()
	f := s.fn(id)
	if f == nil {
		return nil, errors.New("找不到這個函式")
	}
	if !slices.ContainsFunc(fnCopies(*f), func(c FnCopy) bool { return c.From == from && c.Snap == snap }) {
		return nil, errors.New("找不到這個版本")
	}
	return startJob("還原函式「"+f.Name+"」", func(log func(string)) error {
		l := f.live()
		l.mu.Lock()
		defer l.mu.Unlock()
		s := view()
		f := s.fn(id)
		if f == nil {
			return errors.New("找不到這個函式")
		}
		h := s.share(f.Share)
		if h == nil || shareLocked(*h) {
			return errors.New("「" + f.Share + "」已上鎖或尚未掛載")
		}
		haltFn(*f)
		err := withFnRoot(*h, func(r *os.Root) error {
			tmp, old := f.ID+".new", f.ID+".old"
			if err := errors.Join(r.RemoveAll(tmp), r.RemoveAll(old)); err != nil {
				return err
			}
			log("複製資料\n")
			dst := h.path() + "/" + fnDir + "/" + tmp
			if _, err := runOpt(cmdOpt{Timeout: 6 * time.Hour}, "cp", "-R", "-P", "--no-preserve=all", "--sparse=always", f.copyDir(s, from, snap), dst); err != nil {
				r.RemoveAll(tmp)
				return err
			}
			for n, m := range map[string]os.FileMode{tmp: 0o711, tmp + "/code": 0o700, tmp + "/data": 0o700} {
				x, err := r.Open(n)
				if err != nil {
					return err
				}
				err = bareDir(x, m)
				x.Close()
				if err != nil {
					return err
				}
			}
			if err := r.Rename(f.ID, old); err != nil {
				return err
			}
			if err := r.Rename(tmp, f.ID); err != nil {
				r.Rename(old, f.ID)
				return err
			}
			return r.RemoveAll(old)
		})
		if !f.On {
			return err
		}
		log("啟動函式\n")
		return errors.Join(err, startFn(*f))
	}), nil
}
