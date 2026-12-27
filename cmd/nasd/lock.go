package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

/*
File locks (WORM)

A locked file has the kernel's immutable flag, so nobody can change, rename or
delete it through SMB, NFS, FTP, S3, containers or the file manager. The end of
the lock is kept in an extended attribute that only root can write.

nasd has no way to end a lock early, for administrators either. Everything that
would remove the data (deleting the folder, the volume, or wiping its disks)
asks liveShare / liveVolume / diskLocked first.

Time comes from a clock of its own, one per volume, stored on that volume. It
only moves forward while the NAS runs with the volume mounted, and never looks
at the system time. Changing the system time therefore does nothing; time that
the NAS is switched off is added to the lock.
*/

const (
	lockAttr   = "trusted.nas.lock" // "<end of lock> <mtime in ns when locked>"
	metaDir    = ".nas"
	maxDays    = 3650
	askDays    = 90
	day        = int64(86400)
	flImmut    = 0x10 // FS_IMMUTABLE_FL in linux/fs.h
	flAppend   = 0x20 // FS_APPEND_FL
	errConfirm = "上鎖超過 90 天，需要再確認一次"
)

// LockPolicy belongs to a share. With On, files can be locked there; the
// folder is then only served by SMB, WebDAV and the file manager, because
// those know who the person is and can record every access.
type LockPolicy struct {
	On    bool `json:"on"`
	Auto  bool `json:"auto"`
	Grace int  `json:"grace"` // minutes without a change before a file is locked
	Days  int  `json:"days"`
	Snap  int  `json:"snap"` // days a new snapshot cannot be deleted
	// Readers may open and copy locked files, next to administrators. Empty
	// means everyone who can read the folder.
	Readers []string `json:"readers"` // "u:name", "g:name"
}

// ---- clock ----

type clockFile struct {
	T     int64            `json:"t"`
	Until map[string]int64 `json:"until"` // share -> latest end of any lock in it
}

type volClock struct {
	clockFile
	at time.Duration // boot time at which T was right
}

var clocks = struct {
	sync.Mutex
	m map[string]*volClock
}{m: map[string]*volClock{}}

// sinceBoot cannot be set by anyone; it also counts time in standby.
func sinceBoot() time.Duration {
	var t unix.Timespec
	unix.ClockGettime(unix.CLOCK_BOOTTIME, &t)
	return time.Duration(t.Nano())
}

func clockPath(vol string) string { return "/" + vol + "/" + metaDir + "/clock.json" }

// withClock runs fn on the up-to-date clock of a mounted volume.
func withClock(vol string, fn func(*volClock)) error {
	clocks.Lock()
	defer clocks.Unlock()
	c := clocks.m[vol]
	if c == nil {
		if !isMounted("/" + vol) {
			return errors.New("儲存空間尚未掛載")
		}
		var f clockFile
		b, err := os.ReadFile(clockPath(vol))
		if errors.Is(err, fs.ErrNotExist) {
			f.T = time.Now().Unix()
		} else if err == nil {
			err = json.Unmarshal(b, &f)
			if err != nil || f.T <= 0 {
				return fmt.Errorf("%s 的上鎖時鐘讀不到，鎖定會一直保留", vol)
			}
		} else {
			return err
		}
		if f.Until == nil {
			f.Until = map[string]int64{}
		}
		c = &volClock{f, sinceBoot()}
		clocks.m[vol] = c
	}
	now := sinceBoot()
	if d := int64((now - c.at) / time.Second); d > 0 {
		c.T += d
		c.at += time.Duration(d) * time.Second
	}
	fn(c)
	return nil
}

func saveClock(vol string, c *volClock) error {
	d := "/" + vol + "/" + metaDir
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(c.clockFile)
	return writeFile(clockPath(vol), string(b), 0o600)
}

func volNow(vol string) (t int64, err error) {
	err = withClock(vol, func(c *volClock) { t = c.T })
	return
}

// raise records that a share holds a lock until t. It is saved before the
// lock is set, so that a crash cannot leave a lock nobody knows about.
func raise(vol, share string, t int64) error {
	var e error
	err := withClock(vol, func(c *volClock) {
		if t > c.Until[share] {
			old := c.Until[share]
			c.Until[share] = t
			if e = saveClock(vol, c); e != nil {
				c.Until[share] = old
			}
		}
	})
	if err != nil {
		return err
	}
	return e
}

// lockLeft tells how many seconds the longest lock in a share still runs. A
// clock that cannot be read counts as locked.
func lockLeft(h Share) int64 {
	var left int64
	if err := withClock(h.Volume, func(c *volClock) { left = c.Until[h.Name] - c.T }); err != nil {
		if !isMounted("/" + h.Volume) {
			return 0
		}
		return day
	}
	return max(left, 0)
}

func liveShare(h Share) error {
	if l := lockLeft(h); l > 0 {
		return fmt.Errorf("「%s」裡有上鎖的檔案或快照，%s後才能刪除。任何人都不能提早解除", h.Name, span(l))
	}
	return nil
}

func liveVolume(vol string) error {
	var names []string
	err := withClock(vol, func(c *volClock) {
		for n, t := range c.Until {
			if t > c.T {
				names = append(names, n)
			}
		}
	})
	if err != nil && isMounted("/"+vol) {
		return err
	}
	if len(names) > 0 {
		slices.Sort(names)
		return fmt.Errorf("%s 上有還沒到期的鎖定（%s），不能刪除或清空", vol, strings.Join(names, "、"))
	}
	return nil
}

// checkLock validates the settings; old is nil for a new share.
func checkLock(s State, h, old *Share, confirmed bool) error {
	p := &h.Lock
	if p.Readers == nil {
		p.Readers = []string{}
	}
	if !p.On {
		if old != nil && old.Lock.On {
			if err := liveShare(*old); err != nil {
				return fmt.Errorf("不能關閉檔案上鎖：%w", err)
			}
		}
		p.Auto = false
	}
	if p.Snap < 0 || p.Snap > maxDays {
		return fmt.Errorf("快照保護天數請用 0 到 %d", maxDays)
	}
	raised := old == nil || p.Snap > old.Lock.Snap
	if p.Snap > askDays && raised && !confirmed {
		return errors.New(errConfirm)
	}
	if !p.On {
		return nil
	}
	if p.Auto {
		if p.Grace < 1 || p.Grace > 7*1440 {
			return errors.New("自動上鎖的等待時間請用 1 分鐘到 7 天")
		}
		if err := checkDays(p.Days, confirmed || old != nil && old.Lock.Auto && old.Lock.Days == p.Days); err != nil {
			return err
		}
	}
	for _, r := range p.Readers {
		t, n, _ := strings.Cut(r, ":")
		if !(t == "u" && s.user(n) != nil || t == "g" && s.group(n) != nil) {
			return fmt.Errorf("找不到帳號或群組：%s", n)
		}
	}
	if len(h.NFS) > 0 {
		return errors.New("啟用檔案上鎖的資料夾不能用 NFS，因為 NFS 無法辨識是誰在讀取")
	}
	if h.TimeMachine {
		return errors.New("Time Machine 需要改寫舊檔案，不能放在啟用檔案上鎖的資料夾")
	}
	if s.S3.Enabled && s.S3.Share == h.Name {
		return errors.New("S3 使用的資料夾不能啟用檔案上鎖")
	}
	if a := appUsing(s, *h); a != "" {
		return fmt.Errorf("應用程式 %s 正在使用這個資料夾，不能啟用檔案上鎖", a)
	}
	return nil
}

// appUsing names an app whose Compose file mentions the folder.
func appUsing(s State, h Share) string {
	for _, a := range s.Apps {
		b, _ := os.ReadFile(appDir(a) + "/compose.yml")
		if strings.Contains(string(b), h.path()) {
			return a.ID
		}
	}
	return ""
}

func anyLive() bool {
	for _, v := range view().Volumes {
		if liveVolume(v.Name) != nil {
			return true
		}
	}
	return false
}

func span(s int64) string {
	switch {
	case s >= 2*day:
		return fmt.Sprintf("%d 天", (s+day-1)/day)
	case s >= 7200:
		return fmt.Sprintf("%d 小時", (s+3599)/3600)
	}
	return fmt.Sprintf("%d 分鐘", (s+59)/60)
}

func checkDays(days int, confirmed bool) error {
	if days < 1 || days > maxDays {
		return fmt.Errorf("上鎖天數請用 1 到 %d", maxDays)
	}
	if days > askDays && !confirmed {
		return errors.New(errConfirm)
	}
	return nil
}

// ---- one file ----

var errInUse = errors.New("檔案正在寫入，請關閉後再上鎖")

func readLock(f *os.File) (until, mtime int64) {
	b := make([]byte, 64)
	n, err := unix.Fgetxattr(int(f.Fd()), lockAttr, b)
	if err != nil {
		return 0, 0
	}
	a, m, _ := strings.Cut(string(b[:n]), " ")
	until, _ = strconv.ParseInt(a, 10, 64)
	mtime, _ = strconv.ParseInt(m, 10, 64)
	return
}

func flags(f *os.File) (int, error) { return unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS) }

func setImmutable(f *os.File, on bool) error {
	n, err := flags(f)
	if err != nil {
		return err
	}
	n &^= flImmut
	if on {
		n |= flImmut
	}
	return unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, n)
}

// lockOpen locks an open file or folder until the given time. A lock can be
// made longer, never shorter. A file somebody has open for writing is refused:
// that program could go on writing after the flag is set.
func lockOpen(f *os.File, until int64, readers []string) (int64, error) {
	i, err := f.Stat()
	if err != nil {
		return 0, err
	}
	n, err := flags(f)
	if err != nil {
		return 0, fmt.Errorf("這個檔案系統不支援上鎖：%w", err)
	}
	old, _ := readLock(f)
	was := n&flImmut != 0
	if was && (old >= until || old == 0) {
		return old, nil
	}
	fd := int(f.Fd())
	if i.Mode().IsRegular() {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETLEASE, unix.F_RDLCK); err != nil {
			return 0, errInUse
		}
		defer unix.FcntlInt(uintptr(fd), unix.F_SETLEASE, unix.F_UNLCK)
	}
	if was {
		if err := setImmutable(f, false); err != nil {
			return 0, err
		}
	}
	if !was && i.Mode().IsRegular() {
		if err := lockACL(f, readers); err != nil {
			return 0, err
		}
	}
	v := fmt.Sprintf("%d %d", until, i.ModTime().UnixNano())
	err = unix.Fsetxattr(fd, lockAttr, []byte(v), 0)
	if e := setImmutable(f, true); err == nil {
		err = e
	}
	if err != nil {
		return 0, err
	}
	if i.Mode().IsRegular() && !was {
		// Someone opened the file for writing in the last moment.
		if l, err := unix.FcntlInt(uintptr(fd), unix.F_GETLEASE, 0); err == nil && l != unix.F_RDLCK {
			setImmutable(f, false)
			unix.Fremovexattr(fd, lockAttr)
			return 0, errInUse
		}
	}
	return until, nil
}

// lockACL leaves only read access. The owner has to be root, since an owner
// could otherwise always read the file.
func lockACL(f *os.File, readers []string) error {
	if len(readers) == 0 {
		return nil
	}
	if err := f.Chown(0, 0); err != nil {
		return err
	}
	e := []string{"u::r-X", "g::---", "o::---", "m::r-X", "g:" + grpAdmin + ":r-X"}
	for _, r := range readers {
		e = append(e, r+":r-X")
	}
	_, err := run("setfacl", "--set", strings.Join(e, ","), fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), f.Fd()))
	return err
}

func skipLock(rel string, d fs.DirEntry) bool {
	return rel == recycleDir || rel == ".zfs" || rel == ".snapshots" || strings.HasPrefix(d.Name(), uploadTmp)
}

// lockPaths locks what a person picked in the file manager. Folders are
// locked with everything in them, and then take no new files.
func lockPaths(u *User, paths []string, days int, confirmed bool, ip string) (int, error) {
	if err := checkDays(days, confirmed); err != nil {
		return 0, err
	}
	s := view()
	done := 0
	for _, p := range paths {
		h, rel, err := lockTarget(s, u, p)
		if err != nil {
			return done, err
		}
		now, err := volNow(h.Volume)
		if err != nil {
			return done, err
		}
		until := now + int64(days)*day
		if err := raise(h.Volume, h.Name, until); err != nil {
			return done, err
		}
		r, err := os.OpenRoot(h.path())
		if err != nil {
			return done, err
		}
		var dirs []string
		err = fs.WalkDir(r.FS(), rel, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if skipLock(p, d) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				dirs = append(dirs, p)
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if _, err := lockAt(r, p, until, h.Lock.Readers); err != nil {
				return fmt.Errorf("%s：%w", p, err)
			}
			done++
			opLog(*h, OpEntry{User: u.Name, IP: ip, Via: "網頁", Op: "lock", Path: p, OK: true})
			return nil
		})
		for i := len(dirs) - 1; err == nil && i >= 0; i-- {
			if _, err = lockAt(r, dirs[i], until, nil); err == nil {
				done++
			}
		}
		r.Close()
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

func lockTarget(s State, u *User, p string) (*Share, string, error) {
	n, rel, _ := strings.Cut(strings.TrimPrefix(path.Clean("/"+p), "/"), "/")
	h := s.share(n)
	if h == nil || access(u, h) == "" || shareLocked(*h) {
		return nil, "", errors.New("找不到檔案或資料夾")
	}
	if access(u, h) != "rw" {
		return nil, "", errors.New("沒有權限")
	}
	if !h.Lock.On {
		return nil, "", errors.New("這個共享資料夾沒有啟用檔案上鎖，請管理員在「共享資料夾」開啟")
	}
	if rel == "" {
		return nil, "", errors.New("要鎖整個共享資料夾，請在「共享資料夾」設定自動上鎖")
	}
	if rel == recycleDir || strings.HasPrefix(rel, recycleDir+"/") || strings.HasPrefix(rel, ".zfs") {
		return nil, "", errors.New("這裡的檔案不能上鎖")
	}
	return h, rel, nil
}

func lockAt(r *os.Root, p string, until int64, readers []string) (int64, error) {
	f, err := r.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return lockOpen(f, until, readers)
}

// lockInfo returns the seconds a file stays locked, 0 when it is not locked.
func lockInfo(u *User, p string) (int64, error) {
	h, rel, err := lockTarget(view(), u, p)
	if err != nil {
		return 0, err
	}
	r, err := os.OpenRoot(h.path())
	if err != nil {
		return 0, err
	}
	defer r.Close()
	f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if n, err := flags(f); err != nil || n&flImmut == 0 {
		return 0, err
	}
	until, _ := readLock(f)
	now, err := volNow(h.Volume)
	return max(until-now, 1), err
}

// ---- automatic locking and expiry ----

type seen struct{ ctime, until int64 }

// lockSeen remembers files whose state is known, so that a pass over a large
// folder only opens what changed.
var lockSeen = map[string]map[uint64]seen{}

type sweepStat struct{ Locked, Expired, Busy int }

func sweepShare(h Share, now int64) (st sweepStat, err error) {
	r, err := os.OpenRoot(h.path())
	if err != nil {
		return st, err
	}
	defer r.Close()
	old, next := lockSeen[h.Name], map[uint64]seen{}
	p := h.Lock
	until := now + int64(p.Days)*day
	if p.Auto {
		if err := raise(h.Volume, h.Name, until); err != nil {
			return st, err
		}
	}
	err = fs.WalkDir(r.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // removed meanwhile
		}
		if skipLock(rel, d) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() && !d.Type().IsRegular() {
			return nil
		}
		i, err := d.Info()
		if err != nil {
			return nil
		}
		y := i.Sys().(*syscall.Stat_t)
		ct := y.Ctim.Nano()
		if k, ok := old[y.Ino]; ok && k.ctime == ct && (k.until == 0 || k.until > now) {
			next[y.Ino] = k
			return nil
		}
		f, err := r.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil
		}
		defer f.Close()
		remember := func(until int64) {
			if i, err := f.Stat(); err == nil {
				next[y.Ino] = seen{i.Sys().(*syscall.Stat_t).Ctim.Nano(), until}
			}
		}
		n, err := flags(f)
		if err != nil {
			return nil
		}
		end, mt := readLock(f)
		if n&flImmut != 0 {
			if end > 0 && end <= now {
				if setImmutable(f, false) == nil {
					st.Expired++
					opLog(h, OpEntry{User: "系統", Via: "到期", Op: "unlock", Path: rel, OK: true})
				}
			} else {
				remember(end)
			}
			return nil
		}
		if !p.Auto || d.IsDir() {
			remember(0)
			return nil
		}
		if end > 0 && mt == i.ModTime().UnixNano() {
			remember(0) // expired and not changed since; may be deleted now
			return nil
		}
		// A time in the future means the system time was changed.
		if age := time.Since(time.Unix(0, ct)); age >= 0 && age < time.Duration(p.Grace)*time.Minute {
			return nil
		}
		if _, err := lockOpen(f, until, p.Readers); err != nil {
			st.Busy++
			return nil
		}
		st.Locked++
		opLog(h, OpEntry{User: "系統", Via: "自動上鎖", Op: "lock", Path: rel, OK: true})
		remember(until)
		return nil
	})
	lockSeen[h.Name] = next
	return st, err
}

func lockLoop() {
	next := map[string]time.Duration{}
	for {
		s := view()
		for _, v := range s.Volumes {
			if !isMounted("/" + v.Name) {
				clocks.Lock()
				delete(clocks.m, v.Name)
				clocks.Unlock()
				continue
			}
			err := withClock(v.Name, func(c *volClock) {
				for n, t := range c.Until {
					// Kept for a day so that a last pass lifts the flags.
					if t+day < c.T {
						delete(c.Until, n)
					}
				}
				if err := saveClock(v.Name, c); err != nil {
					fmt.Println("clock:", err)
				}
			})
			if err != nil {
				alert("clock:"+v.Name, err.Error(), "error", err.Error())
			}
		}
		saveMeta()
		for _, h := range s.Shares {
			if shareLocked(h) || sinceBoot() < next[h.Name] {
				continue
			}
			now, err := volNow(h.Volume)
			has := false
			if err == nil {
				withClock(h.Volume, func(c *volClock) { has = c.Until[h.Name] > 0 })
			}
			if err != nil || !h.Lock.Auto && !has {
				continue
			}
			t := sinceBoot()
			if _, err := sweepShare(h, now); err != nil {
				alert("lock:"+h.Name, err.Error(), "warn", "「"+h.Name+"」自動上鎖時發生錯誤："+err.Error())
			}
			took := sinceBoot() - t
			next[h.Name] = sinceBoot() + max(50*time.Second, 20*took)
		}
		time.Sleep(time.Minute)
	}
}

// ---- protection of disks from another installation ----

// readClockAt reads the locks on a volume mounted somewhere else.
func readClockAt(dir string) (names []string) {
	b, err := os.ReadFile(filepath.Join(dir, metaDir, "clock.json"))
	if err != nil {
		return nil
	}
	var c clockFile
	if json.Unmarshal(b, &c) != nil {
		return []string{"（時鐘讀不到）"}
	}
	for n, t := range c.Until {
		if t > c.T {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

// diskLocked refuses to wipe a disk that belongs to a volume with live locks
// which this installation does not know, for example after a reinstall.
func diskLocked(d Disk) error {
	for _, f := range foreignVolumes() {
		if slices.Contains(f.Disks, d.Name) && len(f.Locked) > 0 {
			return fmt.Errorf("%s 屬於之前的儲存空間「%s」，上面有還沒到期的鎖定（%s），不能清空。請在「儲存空間」把它加回來", d.Name, f.Name, strings.Join(f.Locked, "、"))
		}
	}
	return nil
}
