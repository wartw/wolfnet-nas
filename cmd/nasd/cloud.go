package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// A cloud folder shows a bucket (or another connection) as a folder inside a
// shared folder. rclone mounts it. Who may open it is decided by the shared
// folder around it, whose top nobody else can enter; who may write, by a Linux
// group that holds the people with that right.

type CloudDir struct {
	ID     string `json:"id"`
	Remote string `json:"remote"`
	Path   string `json:"path"` // bucket/folder
	Share  string `json:"share"`
	Name   string `json:"name"` // of the folder in Share
	RO     bool   `json:"ro"`
	Cache  int    `json:"cache"` // GB on the volume of Share
}

func (c CloudDir) unit() string  { return "nas-cloud-" + c.ID }
func (c CloudDir) group() string { return "nascloud-" + c.ID }

var reCloudName = regexp.MustCompile(`^[^/\\:*?"<>|\x00-\x1f. ][^/\\:*?"<>|\x00-\x1f]{0,79}$`)

func (s *State) cloud(id string) *CloudDir {
	for i := range s.Clouds {
		if s.Clouds[i].ID == id {
			return &s.Clouds[i]
		}
	}
	return nil
}

// cloudsIn lists those in a shared folder.
func (s State) cloudsIn(share string) (l []CloudDir) {
	for _, c := range s.Clouds {
		if c.Share == share {
			l = append(l, c)
		}
	}
	return l
}

func (c CloudDir) dir(s State) string {
	h := s.share(c.Share)
	if h == nil {
		return ""
	}
	return h.path() + "/" + c.Name
}

// nas-cloud is rclone with one change that Samba needs, see build.sh.
const cloudUnit = `[Unit]
Description=NAS cloud folder %[1]s
After=network-online.target
StartLimitIntervalSec=0

[Service]
Type=notify
ExecStart=/opt/nas/bin/nas-cloud mount2 %[2]s %[3]s --config %[4]s --allow-other --default-permissions --uid 0 --gid %[5]s --umask 0 --dir-perms 0775 --file-perms 0664 --vfs-cache-mode full --vfs-cache-max-size %[6]dG --vfs-cache-max-age 168h --vfs-write-back 2s --cache-dir %[7]s --dir-cache-time 10s --poll-interval 10s --contimeout 10s --timeout 60s --low-level-retries 2 --volname nas --log-level NOTICE%[8]s
ExecStopPost=-/usr/bin/fusermount3 -uz %[3]s
TimeoutStartSec=60
TimeoutStopSec=60
Restart=on-failure
RestartSec=20
`

// unitWord quotes an argument in a unit file.
func unitWord(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(s) + `"`
}

func (c CloudDir) unitFile(s State, gid string) string {
	h := s.share(c.Share)
	ro := ""
	if c.RO {
		ro = " --read-only"
	}
	// Documents of Google are no files: they have no size and open empty.
	if r := s.remote(c.Remote); r != nil && r.Type == "drive" {
		ro += " --drive-skip-gdocs --drive-skip-dangling-shortcuts"
	}
	return fmt.Sprintf(cloudUnit, c.ID, unitWord(c.Remote+":"+c.Path), unitWord(c.dir(s)), rcloneConf, gid, max(1, c.Cache), unitWord("/"+h.Volume+"/.cloudcache/"+c.ID), ro)
}

var cloudMu sync.Mutex

// saveCloud makes a cloud folder, or changes one: only RO and Cache then.
func saveCloud(c CloudDir) error {
	cloudMu.Lock()
	defer cloudMu.Unlock()
	s := view()
	if old := s.cloud(c.ID); c.ID != "" {
		if old == nil {
			return errors.New("找不到這個資料夾")
		}
		n := *old
		n.RO, n.Cache = c.RO, c.Cache
		c = n
	}
	c.Path = strings.Trim(strings.TrimSpace(c.Path), "/")
	c.Name = strings.TrimSpace(c.Name)
	r, h := s.remote(c.Remote), s.share(c.Share)
	switch {
	case r == nil:
		return errors.New("請選擇連線")
	case h == nil || shareLocked(*h):
		return errors.New("請選擇一個可用的共享資料夾")
	case h.Lock.On:
		return errors.New("啟用檔案上鎖的資料夾不能放雲端硬碟或外部 S3")
	case s.S3.Enabled && s.S3.Share == h.Name:
		return errors.New("這個資料夾正由 S3 伺服器使用，請選別的")
	case r.Type == "s3" && c.Path == "":
		return errors.New("請選擇儲存桶")
	case !reCloudName.MatchString(c.Name) || strings.HasSuffix(c.Name, ".") || strings.HasSuffix(c.Name, " ") || c.Name[0] == '#':
		return errors.New("資料夾名稱不正確")
	case c.Cache < 1 || c.Cache > 10000:
		return errors.New("快取請用 1 到 10000 GB")
	}
	if err := oneLine("路徑", c.Path); err != nil {
		return err
	}
	if c.ID == "" {
		for _, x := range s.Clouds {
			if x.Share == c.Share && strings.EqualFold(x.Name, c.Name) {
				return errors.New("已經有同名的外部資料夾")
			}
		}
		if e, err := os.ReadDir(h.path() + "/" + c.Name); err == nil && len(e) > 0 {
			return errors.New("「" + c.Name + "」裡面已經有檔案，請用空的資料夾或新的名稱")
		} else if _, err := os.Lstat(h.path() + "/" + c.Name); err == nil && !isRealDir(h.path()+"/"+c.Name) {
			return errors.New("已經有同名的檔案")
		}
		if _, err := rcloneLS(c.Remote, c.Path); err != nil {
			return fmt.Errorf("連不上：%w", err)
		}
		c.ID = randID(8)
	}
	if err := update(func(s *State) error {
		if o := s.cloud(c.ID); o != nil {
			*o = c
		} else {
			s.Clouds = append(s.Clouds, c)
		}
		return nil
	}); err != nil {
		return err
	}
	stopCloud(c)
	return startCloud(c)
}

func isRealDir(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && fi.IsDir()
}

func startCloud(c CloudDir) error {
	s := view()
	h := s.share(c.Share)
	if h == nil || shareLocked(*h) {
		return errors.New("外部資料夾「" + c.Name + "」所在的共享資料夾無法使用")
	}
	g, err := user.LookupGroup(c.group())
	if err != nil {
		if _, err := run("groupadd", "-r", c.group()); err != nil {
			return err
		}
		if g, err = user.LookupGroup(c.group()); err != nil {
			return err
		}
	}
	d := c.dir(s)
	if !isMounted(d) {
		if err := os.MkdirAll(d, 0o770); err != nil {
			return err
		}
		if es, err := os.ReadDir(d); err != nil {
			return err
		} else if len(es) > 0 {
			return errors.New("外部資料夾「" + c.Name + "」的位置已有檔案，沒有掛載")
		}
	}
	cache := "/" + h.Volume + "/.cloudcache/" + c.ID
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return err
	}
	os.Chmod(filepath.Dir(cache), 0o700)
	if err := setCloudMembers(s, c); err != nil {
		return err
	}
	if err := letFuse(); err != nil {
		log.Print("rules for fusermount3: ", err) // without AppArmor it works all the same
	}
	path, text := "/run/systemd/system/"+c.unit()+".service", c.unitFile(s, g.Gid)
	if old, err := os.ReadFile(path); err != nil || string(old) != text {
		if err == nil {
			stopCloud(c) // an update of the NAS mounts it in another way
		}
		if err := writeFile(path, text, 0o644); err != nil {
			return err
		}
		if _, err := run("systemctl", "daemon-reload"); err != nil {
			return err
		}
	}
	_, err = run("systemctl", "start", c.unit())
	return err
}

// fuseProfile is what Ubuntu 26.04 lets fusermount3 do: mount in the home
// folders, /mnt and /media, but not on a volume. The file in local/ is for
// additions and stays when the package is updated.
var fuseProfile = "/etc/apparmor.d/fusermount3"

const fuseRules = `
# NAS: cloud folders on the volumes
mount fstype=fuse.* options=(nosuid,nodev) options in (ro,rw,noatime,dirsync,nodiratime,noexec,sync) -> /volume*/**/,
umount /volume*/**/,
`

func letFuse() error {
	if _, err := os.Stat(fuseProfile); err != nil {
		return nil // Ubuntu 24.04 has no such limit
	}
	p := filepath.Dir(fuseProfile) + "/local/fusermount3"
	old, err := os.ReadFile(p)
	if err != nil && !os.IsNotExist(err) || strings.Contains(string(old), fuseRules) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := writeFile(p, string(old)+fuseRules, 0o644); err != nil {
		return err
	}
	if _, err := run("apparmor_parser", "-r", fuseProfile); err != nil {
		writeFile(p, string(old), 0o644) // it must not break the whole profile
		return err
	}
	return nil
}

// setCloudMembers lets those write who may write in the shared folder.
func setCloudMembers(s State, c CloudDir) error {
	h := s.share(c.Share)
	if h == nil {
		return nil
	}
	if _, err := user.LookupGroup(c.group()); err != nil {
		return nil // not started yet
	}
	l := []string{}
	for _, u := range s.Users {
		if !u.off() && access(&u, h) == "rw" {
			l = append(l, u.Name)
		}
	}
	_, err := run("gpasswd", "-M", strings.Join(l, ","), c.group())
	return err
}

func stopCloud(c CloudDir) {
	run("systemctl", "stop", c.unit())
	run("systemctl", "reset-failed", c.unit())
	if d := c.dir(view()); d != "" && isMounted(d) {
		run("fusermount3", "-uz", d)
	}
}

// startClouds is called when the shared folders are there, stopClouds before
// they go. share "" means all of them.
func startClouds(share string) {
	s := view()
	for _, c := range s.Clouds {
		if h := s.share(c.Share); share != "" && c.Share != share || h == nil || shareLocked(*h) {
			continue // unlocking it calls this again
		}
		if err := startCloud(c); err != nil {
			alert("cloud-"+c.ID, "start", "warn", "外部資料夾「"+c.Name+"」沒有連上，會繼續嘗試："+err.Error())
		}
	}
}

func stopClouds(share string) {
	for _, c := range view().Clouds {
		if share == "" || c.Share == share {
			stopCloud(c)
		}
	}
}

func deleteCloud(id string) error {
	cloudMu.Lock()
	defer cloudMu.Unlock()
	s := view()
	c := s.cloud(id)
	if c == nil {
		return errors.New("找不到這個資料夾")
	}
	if n := c.waiting(s); n > 0 {
		return fmt.Errorf("還有 %d 個檔案沒有上傳完，請稍後再移除", n)
	}
	d, h := c.dir(s), s.share(c.Share)
	stopCloud(*c)
	if d != "" && isMounted(d) {
		return errors.New("還有程式正在使用這個資料夾，請先關閉")
	}
	if err := update(func(s *State) error {
		s.Clouds = slices.DeleteFunc(s.Clouds, func(x CloudDir) bool { return x.ID == id })
		return nil
	}); err != nil {
		return err
	}
	os.Remove("/run/systemd/system/" + c.unit() + ".service")
	run("systemctl", "daemon-reload")
	if d != "" {
		os.Remove(d) // only an empty folder goes
	}
	if h != nil && isMounted("/"+h.Volume) {
		os.RemoveAll("/" + h.Volume + "/.cloudcache/" + c.ID)
	}
	run("groupdel", c.group())
	return nil
}

// waiting counts the files that only the cache holds so far.
func (c CloudDir) waiting(s State) (n int) {
	h := s.share(c.Share)
	if h == nil {
		return 0
	}
	filepath.WalkDir("/"+h.Volume+"/.cloudcache/"+c.ID+"/vfsMeta", func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, err := os.ReadFile(p); err == nil && reDirty.Match(b) {
				n++
			}
		}
		return nil
	})
	return n
}

// rcloneGlob writes a name so that a filter takes it as it is.
var rcloneGlob = strings.NewReplacer(`\`, `\\`, "*", `\*`, "?", `\?`, "[", `\[`, "]", `\]`, "{", `\{`, "}", `\}`)

var reDirty = regexp.MustCompile(`"Dirty":\s*true`)

type CloudState struct {
	CloudDir
	Up      bool   `json:"up"`
	Waiting int    `json:"waiting"`
	Error   string `json:"error"`
	Login   bool   `json:"login"` // the login has ended
}

func listClouds() []CloudState {
	s := view()
	l := []CloudState{}
	for _, c := range s.Clouds {
		x := CloudState{CloudDir: c, Up: isMounted(c.dir(s)), Waiting: c.waiting(s), Login: needsLogin(c.Remote)}
		if h := s.share(c.Share); h == nil || shareLocked(*h) {
			x.Error = "「" + c.Share + "」已上鎖或尚未掛載，解鎖後會自動連上"
		} else if !x.Up {
			out, _ := run("journalctl", "-u", c.unit(), "-n", "3", "-o", "cat", "--no-pager")
			x.Error = strings.TrimSpace(out)
		}
		l = append(l, x)
	}
	return l
}

// cloudLoop brings back what fell off, for example after the line was down.
func cloudLoop() {
	startClouds("")
	for {
		time.Sleep(time.Minute)
		s := view()
		for _, c := range s.Clouds {
			h := s.share(c.Share)
			if h == nil || shareLocked(*h) {
				continue
			}
			if isMounted(c.dir(s)) {
				if wasAlerted("cloud-" + c.ID) {
					event("info", "外部資料夾「"+c.Name+"」已經重新連上")
				}
				continue
			}
			if cloudMu.TryLock() {
				if err := startCloud(c); err != nil {
					alert("cloud-"+c.ID, "start", "warn", "外部資料夾「"+c.Name+"」沒有連上，會繼續嘗試："+err.Error())
				}
				cloudMu.Unlock()
			}
		}
	}
}
