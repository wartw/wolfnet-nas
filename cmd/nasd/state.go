package main

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"
)

var stateDir = "/var/lib/nasd"

type User struct {
	Name     string   `json:"name"`
	Desc     string   `json:"desc"`
	Email    string   `json:"email"`
	Admin    bool     `json:"admin"`
	Disabled bool     `json:"disabled"`
	Groups   []string `json:"groups"`
	Hash     string   `json:"hash,omitempty"`
	TOTP     string   `json:"totp,omitempty"`
	// Access allows or denies single services; see mayUse.
	Access map[string]string `json:"access,omitempty"`
	From   string            `json:"from,omitempty"` // "domain": from a directory
	Gone   bool              `json:"gone,omitempty"` // no longer in the directory
	// Icons is the order of the icons on this person's desktop.
	Icons []string `json:"icons,omitempty"`
	// Seen is which windows about updates this person has closed.
	Seen Seen `json:"seen,omitzero"`
}

// off tells that an account must not be used for anything.
func (u *User) off() bool { return u.Disabled || u.Gone }

type Group struct {
	Name string `json:"name"`
	Desc string `json:"desc"`
	// A permission group: which services its members may use, and which parts
	// of the administration they may do without being an administrator.
	Access map[string]string `json:"access,omitempty"`
	Manage []string          `json:"manage,omitempty"`
	From   string            `json:"from,omitempty"`
}

// Volume is one storage pool with one file system, mounted at /<Name>.
type Volume struct {
	Name  string `json:"name"`
	Kind  string `json:"kind"`  // md, zfs
	Level string `json:"level"` // see storage.go
	FS    string `json:"fs"`
	UUID  string `json:"uuid"`
	// Tag makes array and volume group names unique. A disk from an earlier
	// "volume2" that comes back must not be taken for part of the new one.
	Tag  string `json:"tag"`
	Goal *Goal  `json:"goal,omitempty"` // a change that is not finished
}

func (v Volume) md() string { return v.Name + "_" + v.Tag + "-" }
func (v Volume) vg() string { return "nas_" + v.Name + "_" + v.Tag }

type NFSRule struct {
	Host    string `json:"host"`
	RW      bool   `json:"rw"`
	MapUser string `json:"mapUser"`
}

type Share struct {
	Name        string            `json:"name"`
	Desc        string            `json:"desc"`
	Volume      string            `json:"volume"`
	Perms       map[string]string `json:"perms"` // "u:name" / "g:name" -> rw, ro, none
	Recycle     bool              `json:"recycle"`
	Hidden      bool              `json:"hidden"`
	TimeMachine bool              `json:"timeMachine"`
	Encrypted   bool              `json:"encrypted"`
	QuotaGB     int               `json:"quotaGB"`
	NFS         []NFSRule         `json:"nfs"`
	Lock        LockPolicy        `json:"lock"`
	Versions    int               `json:"versions"` // minutes between versions; 0 automatic, -1 off
}

type Remote struct {
	ID     string            `json:"id"`
	Name   string            `json:"name"`
	Type   string            `json:"type"`
	Params map[string]string `json:"params"`
	// Account is whose cloud drive it is, as far as the service tells.
	Account string `json:"account,omitempty"`
}

type Schedule struct {
	Every string `json:"every"` // manual, hourly, daily, weekly, monthly
	Hour  int    `json:"hour"`
	Min   int    `json:"min"`
	Dow   int    `json:"dow"`
	Dom   int    `json:"dom"`
}

type Task struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Type     string    `json:"type"` // snapshot, sync, backup, scrub, smart, script
	Enabled  bool      `json:"enabled"`
	Schedule Schedule  `json:"schedule"`
	Shares   []string  `json:"shares"`
	Volume   string    `json:"volume"`
	Remote   string    `json:"remote"`
	Path     string    `json:"path"`
	Dir      string    `json:"dir"`  // up, down
	Mode     string    `json:"mode"` // copy, sync
	Keep     int       `json:"keep"`
	Script   string    `json:"script"`
	Password string    `json:"password,omitempty"`
	Owner    string    `json:"owner"` // who saved it; scripts run as this account
	LastRun  time.Time `json:"lastRun"`
	LastOK   bool      `json:"lastOK"`
	LastMsg  string    `json:"lastMsg"`
}

type Link struct {
	Token   string    `json:"token"`
	User    string    `json:"user"`
	Path    string    `json:"path"`
	Hash    string    `json:"hash,omitempty"`
	HasPass bool      `json:"hasPass"`
	Expires time.Time `json:"expires"`
	Created time.Time `json:"created"`
}

type S3Key struct {
	Access string `json:"access"`
	Secret string `json:"secret,omitempty"`
	User   string `json:"user"`
	Role   string `json:"role"`
	// Buckets of others that this key may use: "ro" or "rw".
	Buckets map[string]string `json:"buckets,omitempty"`
	Until   int64             `json:"until,omitempty"` // Unix time when it ends
	Off     bool              `json:"off,omitempty"`   // the S3 server does not know it now
	Note    string            `json:"note,omitempty"`
}

type S3Conf struct {
	Enabled    bool    `json:"enabled"`
	Share      string  `json:"share"`
	Port       int     `json:"port"`
	Region     string  `json:"region"`
	TLS        bool    `json:"tls"`
	Domain     string  `json:"domain"`
	RootAccess string  `json:"rootAccess,omitempty"`
	RootSecret string  `json:"rootSecret,omitempty"`
	LogKey     string  `json:"logKey,omitempty"`
	Keys       []S3Key `json:"keys"`
}

type Services struct {
	SMB       bool   `json:"smb"`
	NFS       bool   `json:"nfs"`
	FTP       bool   `json:"ftp"`
	SFTP      bool   `json:"sftp"`
	WebDAV    bool   `json:"webdav"`
	Workgroup string `json:"workgroup"`
	SMBEnc    bool   `json:"smbEncrypt"`
}

type Notify struct {
	Webhook  string `json:"webhook"`
	SMTPHost string `json:"smtpHost"`
	SMTPPort int    `json:"smtpPort"`
	SMTPUser string `json:"smtpUser"`
	SMTPPass string `json:"smtpPass"`
	From     string `json:"from"`
	To       string `json:"to"`
	// Messengers. Discord and Slack give out an address that is the key.
	TgToken   string `json:"tgToken,omitempty"`
	TgChat    string `json:"tgChat,omitempty"`
	LineToken string `json:"lineToken,omitempty"`
	LineTo    string `json:"lineTo,omitempty"`
	Discord   string `json:"discord,omitempty"`
	Slack     string `json:"slack,omitempty"`
}

type App struct {
	ID      string `json:"id"`
	Volume  string `json:"volume"`
	Port    int    `json:"port"`
	Compose string `json:"compose"`
	GPU     bool   `json:"gpu"`
}

type State struct {
	Users  []User  `json:"users"`
	Groups []Group `json:"groups"`
	// Everyone holds the service rights of people without an own rule.
	Everyone  map[string]string `json:"everyone,omitempty"`
	Volumes   []Volume          `json:"volumes"`
	Shares    []Share           `json:"shares"`
	Remotes   []Remote          `json:"remotes"`
	Clouds    []CloudDir        `json:"clouds,omitempty"`
	Fns       []Fn              `json:"fns,omitempty"`
	Tasks     []Task            `json:"tasks"`
	RootLock  time.Time         `json:"rootLock"` // nobody but nasd gets root since then
	Links     []Link            `json:"links"`
	S3        S3Conf            `json:"s3"`
	Services  Services          `json:"services"`
	Notify    Notify            `json:"notify"`
	Apps      []App             `json:"apps"`
	SAN       SAN               `json:"san"`
	UPS       UPSConf           `json:"ups"`
	Guard     Guard             `json:"guard"`
	Updates   UpdateConf        `json:"updates"`
	Net       NetConf           `json:"net"`
	NTP       []string          `json:"ntp"`
	DDNS      []DDNS            `json:"ddns"`
	Certs     []Cert            `json:"certs"`
	Domain    Domain            `json:"domain"`
	Gateway   Gateway           `json:"gateway"`
	Firewall  Firewall          `json:"firewall"`
	AutoBlock AutoBlock         `json:"autoBlock"`
	Blocks    []Block           `json:"blocks"`
	Tail      TailConf          `json:"tail"`
	VMs       []VM              `json:"vms"`
	PCs       []PC              `json:"pcs"`
	GonePCs   []GonePC          `json:"gonePCs,omitempty"`
	Care      CareConf          `json:"care"`
	Sys       SysConf           `json:"sys"`
	Health    HealthConf        `json:"health"`
	Recovery  Recovery          `json:"recovery"`
	// Modules, Desks and Swap are kept apart from what they belong to, because an
	// older version only keeps what it does not know at this level.
	Modules map[string]Module `json:"modules,omitempty"`
	Desks   map[string]Desk   `json:"desks,omitempty"`
	Swap    SwapConf          `json:"swap"`
	Guided  bool              `json:"guided"` // the first steps are done or skipped
}

var (
	stMu sync.RWMutex
	st   State
	// stMore are settings of a newer version. They must survive when the NAS
	// went back to this one.
	stMore map[string]json.RawMessage
	// opMu serialises operations that change the operating system
	// (disks, accounts, shares) so that two requests cannot interleave.
	opMu sync.Mutex
)

func loadState() error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	stMu.Lock()
	defer stMu.Unlock()
	st = State{Services: Services{SMB: true, Workgroup: "WORKGROUP"}, S3: S3Conf{Port: 7070, Region: "us-east-1"}}
	b, err := os.ReadFile(filepath.Join(stateDir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return err
	}
	stMore = unknownKeys(b)
	return nil
}

func unknownKeys(b []byte) map[string]json.RawMessage {
	m := map[string]json.RawMessage{}
	json.Unmarshal(b, &m)
	t := reflect.TypeFor[State]()
	for i := range t.NumField() {
		k, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		delete(m, k)
	}
	return m
}

// withMore adds the settings that this version does not know.
func withMore(out []byte, more map[string]json.RawMessage) ([]byte, error) {
	if len(more) == 0 {
		return out, nil
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(out, &m); err != nil {
		return nil, err
	}
	for k, v := range more {
		if _, ok := m[k]; !ok {
			m[k] = v
		}
	}
	return json.MarshalIndent(m, "", " ")
}

// view reads the state; the copy is safe to use after the lock is released.
func view() State {
	stMu.RLock()
	defer stMu.RUnlock()
	b, _ := json.Marshal(&st)
	var c State
	json.Unmarshal(b, &c)
	return c
}

// update changes the state and saves it. A failed change leaves it as it was.
func update(fn func(*State) error) error {
	stMu.Lock()
	defer stMu.Unlock()
	b, _ := json.Marshal(&st)
	var c State
	json.Unmarshal(b, &c)
	if err := fn(&c); err != nil {
		return err
	}
	out, err := json.MarshalIndent(&c, "", " ")
	if err == nil {
		out, err = withMore(out, stMore)
	}
	if err != nil {
		return err
	}
	if err := writeFile(filepath.Join(stateDir, "state.json"), string(out), 0o600); err != nil {
		return err
	}
	st = c
	changed()
	return nil
}

func (s *State) user(n string) *User {
	for i := range s.Users {
		if s.Users[i].Name == n {
			return &s.Users[i]
		}
	}
	return nil
}
func (s *State) group(n string) *Group {
	for i := range s.Groups {
		if s.Groups[i].Name == n {
			return &s.Groups[i]
		}
	}
	return nil
}
func (s *State) volume(n string) *Volume {
	for i := range s.Volumes {
		if s.Volumes[i].Name == n {
			return &s.Volumes[i]
		}
	}
	return nil
}
func (s *State) share(n string) *Share {
	for i := range s.Shares {
		if s.Shares[i].Name == n {
			return &s.Shares[i]
		}
	}
	return nil
}
func (s *State) remote(id string) *Remote {
	for i := range s.Remotes {
		if s.Remotes[i].ID == id {
			return &s.Remotes[i]
		}
	}
	return nil
}
func (s State) remoteName(id string) string {
	if r := s.remote(id); r != nil {
		return r.Name
	}
	return ""
}
func (s *State) task(id string) *Task {
	for i := range s.Tasks {
		if s.Tasks[i].ID == id {
			return &s.Tasks[i]
		}
	}
	return nil
}

var (
	reUser  = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)
	reIcon  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,30}$`)
	reShare = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}_-]{0,59}$`)
)

var reservedShares = map[string]bool{"global": true, "homes": true, "printers": true, "print": true, "ipc": true}

func checkShareName(n string) error {
	if !reShare.MatchString(n) || reservedShares[strings.ToLower(n)] {
		return errors.New("資料夾名稱只能用文字、數字、_ 和 -，最多 60 字")
	}
	return nil
}

func oneLine(what, s string) error {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s不能有換行或控制字元", what)
		}
	}
	return nil
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func randID(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}
