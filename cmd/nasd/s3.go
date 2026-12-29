package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The S3 server is versitygw. Its root is a shared folder: every bucket is a
// folder and every object a normal file, so the same data is also reachable
// through SMB, NFS and the file manager.

const s3Unit = `[Unit]
Description=NAS S3 server
After=network.target nasd.service

[Service]
EnvironmentFile=/var/lib/nasd/s3.env
ExecStartPre=/bin/bash -c 'for i in {1..120}; do (exec 3<>/dev/tcp/%s) 2>/dev/null && exit 0; sleep 0.5; done; exit 0'
ExecStart=/opt/nas/bin/versitygw --port :%d --iam-dir /var/lib/nasd/s3iam --iam-cache-ttl 10 --health /_health --quiet %s posix --chuid --chgid --inherit-default-acl --dir-perms 0770 --file-perms 0660 --exclude-dirs "%s" --versioning-dir %s %s
Restart=on-failure
RestartSec=5
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=%s /var/lib/nasd/s3iam
ProtectHome=yes
PrivateTmp=yes

[Install]
WantedBy=multi-user.target
`

var reBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
var reDomain = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)
var reRegion = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

func saveS3(c S3Conf) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	old := s.S3
	c.Keys, c.RootAccess, c.RootSecret, c.LogKey = old.Keys, old.RootAccess, old.RootSecret, old.LogKey
	if !c.Enabled {
		if err := update(func(s *State) error { s.S3.Enabled = false; return nil }); err != nil {
			return err
		}
		if _, err := os.Stat("/etc/systemd/system/nas-s3.service"); err == nil {
			_, err := run("systemctl", "disable", "--now", "nas-s3")
			return err
		}
		return nil
	}
	h := s.share(c.Share)
	if h != nil && h.Lock.On {
		return errors.New("啟用檔案上鎖的資料夾不能給 S3 使用")
	}
	if h == nil || shareLocked(*h) {
		return errors.New("請選擇一個可用的共享資料夾")
	}
	if old.Share != c.Share && !emptyShare(h.path()) {
		return errors.New("S3 要用空的共享資料夾。「" + h.Name + "」裡面已經有檔案，請選別的或新增一個")
	}
	for _, r := range h.path() {
		if r > 126 {
			return errors.New("S3 使用的共享資料夾名稱請用英文")
		}
	}
	if c.Port < 1024 || c.Port > 65535 || c.Port == 5000 || c.Port == 5001 {
		return errors.New("連接埠請用 1024 到 65535，且不能是 5000、5001")
	}
	if !reRegion.MatchString(c.Region) {
		return errors.New("區域名稱不正確")
	}
	if c.Domain != "" && !reDomain.MatchString(c.Domain) {
		return errors.New("網域名稱不正確")
	}
	if old.Share != "" && old.Share != c.Share && len(old.Keys) > 0 {
		return errors.New("已有金鑰時不能更換資料夾，請先刪除金鑰")
	}
	if c.RootAccess == "" {
		c.RootAccess, c.RootSecret = "root"+randID(10), randID(30)
	}
	if err := update(func(s *State) error { s.S3 = c; return nil }); err != nil {
		return err
	}
	return startS3()
}

// emptyShare: nothing in it but what the NAS itself keeps there.
func emptyShare(p string) bool {
	es, err := os.ReadDir(p)
	if err != nil {
		return false
	}
	for _, e := range es {
		switch e.Name() {
		case recycleDir, ".zfs", ".snapshots", metaDir:
		default:
			return false
		}
	}
	return true
}

func startS3() error {
	s := view()
	c := s.S3
	h := s.share(c.Share)
	if h == nil || shareLocked(*h) {
		return errors.New("S3 使用的共享資料夾無法使用")
	}
	env := fmt.Sprintf("ROOT_ACCESS_KEY=%s\nROOT_SECRET_KEY=%s\nVGW_REGION=%s\n", c.RootAccess, c.RootSecret, c.Region)
	if c.LogKey == "" { // so that failed logins can be blocked
		c.LogKey = randID(20)
		if err := update(func(s *State) error { s.S3.LogKey = c.LogKey; return nil }); err != nil {
			return err
		}
	}
	env += "VGW_LOG_WEBHOOK_URL=http://" + s3LogAddr + "/" + c.LogKey + "\n"
	if c.Domain != "" {
		env += "VGW_VIRTUAL_DOMAIN=" + c.Domain + "\n"
	}
	os.MkdirAll(filepath.Join(stateDir, "s3iam"), 0o700)
	ver := "/" + h.Volume + "/.s3versions"
	os.MkdirAll(ver, 0o700)
	if err := writeFile(filepath.Join(stateDir, "s3.env"), env, 0o600); err != nil {
		return err
	}
	tls := ""
	if c.TLS {
		tls = "--cert /var/lib/nasd/tls/cert.pem --key /var/lib/nasd/tls/key.pem"
	}
	unit := fmt.Sprintf(s3Unit, strings.Replace(s3LogAddr, ":", "/", 1), c.Port, tls, recycleDir, ver, h.path(), "/"+h.Volume)
	if err := writeFile("/etc/systemd/system/nas-s3.service", unit, 0o644); err != nil {
		return err
	}
	if err := steps(func(string) {}, []string{"systemctl", "daemon-reload"}, []string{"systemctl", "enable", "nas-s3"}, []string{"systemctl", "restart", "nas-s3"}); err != nil {
		return err
	}
	for i := 0; i < 60; i++ {
		if n, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", c.Port), time.Second); err == nil {
			n.Close()
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	out, _ := run("journalctl", "-u", "nas-s3", "-n", "15", "-o", "cat", "--no-pager")
	return errors.New("S3 服務沒有啟動：" + out)
}

func s3Admin(args ...string) (string, error) {
	c := view().S3
	if !c.Enabled {
		return "", errors.New("請先啟用 S3 服務")
	}
	scheme := "http"
	if c.TLS {
		scheme = "https"
	}
	return runOpt(cmdOpt{Timeout: 30 * time.Second, Env: []string{"ADMIN_ACCESS_KEY=" + c.RootAccess, "ADMIN_SECRET_KEY=" + c.RootSecret,
		"ADMIN_REGION=" + c.Region, "ADMIN_ALLOW_INSECURE=true", fmt.Sprintf("ADMIN_ENDPOINT_URL=%s://127.0.0.1:%d", scheme, c.Port)}},
		"/opt/nas/bin/versitygw", append([]string{"admin"}, args...)...)
}

func addS3Key(name, role string) (S3Key, error) {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	if s.user(name) == nil {
		return S3Key{}, errors.New("找不到帳號")
	}
	if role != "user" && role != "userplus" && role != "admin" {
		return S3Key{}, errors.New("角色不正確")
	}
	u, err := findUser(name)
	if err != nil {
		return S3Key{}, err
	}
	k := S3Key{Access: "NAS" + strings.ToUpper(randID(11)), Secret: randID(25), User: name, Role: role}
	if _, err := s3Admin("create-user", "--access", k.Access, "--secret", k.Secret, "--role", role, "--user-id", u.Uid, "--group-id", u.Gid); err != nil {
		return S3Key{}, err
	}
	return k, update(func(s *State) error {
		x := k
		x.Secret = "" // shown once, never stored by nasd
		s.S3.Keys = append(s.S3.Keys, x)
		return nil
	})
}

func delS3Key(access string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	if !slices.ContainsFunc(s.S3.Keys, func(k S3Key) bool { return k.Access == access }) {
		return errors.New("找不到金鑰")
	}
	if err := setS3Grants(access, nil); err != nil {
		return err
	}
	if !s.S3.key(access).Off {
		if _, err := s3Admin("delete-user", "--access", access); err != nil {
			return err
		}
	}
	return update(func(s *State) error {
		s.S3.Keys = slices.DeleteFunc(s.S3.Keys, func(k S3Key) bool { return k.Access == access })
		return nil
	})
}

func addBucket(name, owner string) error {
	if !reBucket.MatchString(name) || strings.Contains(name, "..") {
		return errors.New("儲存桶名稱只能用小寫英文、數字、- 和 .，3 到 63 字")
	}
	s := view()
	if !slices.ContainsFunc(s.S3.Keys, func(k S3Key) bool { return k.Access == owner }) {
		return errors.New("請選擇擁有者金鑰")
	}
	_, err := s3Admin("create-bucket", "--bucket", name, "--owner", owner)
	return err
}

type Bucket struct {
	Name  string `json:"name"`
	Owner string `json:"owner"`
}

func listBuckets() ([]Bucket, error) {
	out, err := s3Admin("list-buckets")
	if err != nil {
		return nil, err
	}
	return parseBuckets(out), nil
}

func parseBuckets(out string) []Bucket {
	r := []Bucket{}
	for i, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		if i == 0 || len(f) == 0 || strings.HasPrefix(f[0], "---") {
			continue
		}
		b := Bucket{Name: f[0]}
		if len(f) > 1 {
			b.Owner = f[1]
		}
		r = append(r, b)
	}
	return r
}
