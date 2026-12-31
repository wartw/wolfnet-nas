package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Snapshot names follow the format Windows "Previous Versions" needs, so SMB
// clients can open them. "auto" snapshots are the ones retention may delete.

const snapFormat = "GMT-2006.01.02-15.04.05"

var reSnap = regexp.MustCompile(`^GMT-\d{4}\.\d\d\.\d\d-\d\d\.\d\d\.\d\d$`)

type Snap struct {
	Name string    `json:"name"`
	Time time.Time `json:"time"`
	Auto bool      `json:"auto"`
	Ver  bool      `json:"ver"`  // taken because files changed, see versions.go
	Size int64     `json:"size"` // what only this snapshot holds; -1: not measured yet, -2: failed
	Left int64     `json:"left"` // seconds until it may be deleted
	Wait bool      `json:"wait"` // the size is being measured
}

func snapDir(v Volume, h Share) string { return "/" + v.Name + "/.snapshots/" + h.Name }

func snapTarget(share string) (Volume, Share, error) {
	s := view()
	h := s.share(share)
	if h == nil {
		return Volume{}, Share{}, errors.New("找不到共享資料夾")
	}
	v := s.volume(h.Volume)
	if v == nil || v.FS != "zfs" && v.FS != "btrfs" {
		return Volume{}, Share{}, errors.New("快照需要 ZFS 或 Btrfs 儲存空間")
	}
	if shareLocked(*h) {
		return Volume{}, Share{}, errors.New("資料夾已上鎖或尚未掛載")
	}
	return *v, *h, nil
}

func listSnaps(share string) ([]Snap, error) {
	v, h, err := snapTarget(share)
	if err != nil {
		return nil, err
	}
	out := []Snap{}
	now, _ := volNow(v.Name)
	add := func(n string, auto, ver bool, size int64, until string) {
		if reSnap.MatchString(n) {
			t, _ := time.Parse(snapFormat, n)
			e, _ := strconv.ParseInt(until, 10, 64)
			out = append(out, Snap{n, t, auto, ver, size, max(0, e-now), false})
		}
	}
	if v.FS == "zfs" {
		o, err := run("zfs", "list", "-Hp", "-t", "snapshot", "-d", "1", "-o", "name,used,nas:auto,nas:until", h.dataset())
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(o, "\n") {
			if f := strings.Fields(l); len(f) == 4 {
				_, n, _ := strings.Cut(f[0], "@")
				sz, _ := strconv.ParseInt(f[1], 10, 64)
				add(n, f[2] == "1", f[2] == "2", sz, f[3])
			}
		}
	} else {
		es, _ := os.ReadDir(snapDir(v, h))
		for _, e := range es {
			_, err := os.Stat(filepath.Join(snapDir(v, h), "."+e.Name()+".auto"))
			until, _ := os.ReadFile(filepath.Join(snapDir(v, h), "."+e.Name()+".until"))
			_, e2 := os.Stat(filepath.Join(snapDir(v, h), "."+e.Name()+".ver"))
			add(e.Name(), err == nil, e2 == nil, -1, string(until))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

func takeSnap(share string, auto bool) (string, error) { return takeSnapFor(share, auto, 0) }

// takeSnapFor protects the snapshot for at least this many days.
func takeSnapFor(share string, auto bool, days int) (string, error) {
	v, h, err := snapTarget(share)
	if err != nil {
		return "", err
	}
	until := int64(0)
	if days = max(days, h.Lock.Snap); days > 0 {
		now, err := volNow(v.Name)
		if err != nil {
			return "", err
		}
		until = now + int64(days)*day
		if err := raise(v.Name, h.Name, until); err != nil {
			return "", err
		}
	}
	kind := ""
	if auto {
		kind = "1"
	}
	return snapshot(v, h, kind, until)
}

var snapLast = struct {
	sync.Mutex
	m map[string]string
}{m: map[string]string{}}

// snapshot marks what may be removed: "1" by the schedule, "2" as a version.
func snapshot(v Volume, h Share, kind string, until int64) (n string, err error) {
	// The names only count seconds, so two in one second have to wait.
	snapLast.Lock()
	for n = time.Now().UTC().Format(snapFormat); snapLast.m[h.Name] == n; n = time.Now().UTC().Format(snapFormat) {
		time.Sleep(50 * time.Millisecond)
	}
	snapLast.m[h.Name] = n
	snapLast.Unlock()
	if v.FS == "zfs" {
		a := []string{"snapshot"}
		if kind != "" {
			a = append(a, "-o", "nas:auto="+kind)
		}
		if until > 0 {
			a = append(a, "-o", fmt.Sprintf("nas:until=%d", until))
		}
		if _, err = run("zfs", append(a, h.dataset()+"@"+n)...); err == nil && until > 0 {
			_, err = run("zfs", "hold", "nas", h.dataset()+"@"+n)
		}
		return n, err
	}
	d := snapDir(v, h)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", err
	}
	if until > 0 {
		if err := writeFile(d+"/."+n+".until", fmt.Sprint(until), 0o600); err != nil {
			return "", err
		}
	}
	if _, err = run("btrfs", "subvolume", "snapshot", "-r", h.path(), d+"/"+n); err == nil && kind != "" {
		err = os.WriteFile(d+"/."+n+map[string]string{"1": ".auto", "2": ".ver"}[kind], nil, 0o600)
	}
	return n, err
}

func deleteSnap(share, name string) error {
	if !reSnap.MatchString(name) {
		return errors.New("快照名稱不正確")
	}
	v, h, err := snapTarget(share)
	if err != nil {
		return err
	}
	l, err := listSnaps(share)
	if err != nil {
		return err
	}
	for _, x := range l {
		if x.Name == name && x.Left > 0 {
			return fmt.Errorf("這份快照受保護，%s後才能刪除。任何人都不能提早刪除", span(x.Left))
		}
	}
	defer stopSnapWork(share, name)()
	if v.FS == "zfs" {
		run("zfs", "release", "nas", h.dataset()+"@"+name)
		_, err = run("zfs", "destroy", h.dataset()+"@"+name)
		return err
	}
	d := snapDir(v, h)
	if _, err = run("btrfs", "subvolume", "delete", d+"/"+name); err == nil {
		os.Remove(d + "/." + name + ".auto")
		os.Remove(d + "/." + name + ".ver")
		os.Remove(d + "/." + name + ".until")
		snapJobs.Lock()
		delete(snapJobs.clean, v.Name)
		snapJobs.Unlock()
	}
	return err
}

func pruneSnaps(share string, keep int) error {
	l, err := listSnaps(share)
	if err != nil || keep < 1 {
		return err
	}
	if len(view().Guard.Blocked) > 0 {
		return nil // keep every version until the attack has been looked at
	}
	l = slices.DeleteFunc(l, func(s Snap) bool { return !s.Auto })
	for i := keep; i < len(l); i++ {
		if l[i].Left > 0 {
			continue
		}
		if err := deleteSnap(share, l[i].Name); err != nil {
			return err
		}
	}
	return nil
}

// restoreSnap copies the snapshot back. Unlike "zfs rollback" this keeps
// newer snapshots, and the state before the restore gets a snapshot as well.
func restoreSnap(share, name string) (*Job, error) {
	l, err := listSnaps(share)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(l, func(s Snap) bool { return s.Name == name }) {
		return nil, errors.New("找不到快照")
	}
	v, h, err := snapTarget(share)
	if err != nil {
		return nil, err
	}
	src := h.path() + "/.zfs/snapshot/" + name
	if v.FS == "btrfs" {
		src = snapDir(v, h) + "/" + name
	}
	return startJob("還原「"+share+"」的快照", func(log func(string)) error {
		opMu.Lock()
		defer opMu.Unlock()
		safe, err := takeSnap(share, false)
		if err != nil {
			return err
		}
		log("還原前的狀態已存為快照 " + safe + "\n")
		if h.Lock.On {
			// Locked files cannot be replaced, so the old state goes next to them.
			dst := h.path() + "/還原-" + time.Now().Format("20060102-1504")
			if err := os.Mkdir(dst, 0o770); err != nil {
				return err
			}
			log("這個資料夾有檔案上鎖，還原到 " + dst + "\n")
			_, err = runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "rsync", "-rltHA", "--info=stats1", src+"/", dst+"/")
			return err
		}
		// Functions are running programs; each goes back on its own page.
		if len(view().fnsIn(share)) > 0 {
			log("函式的程式和資料不會一起還原，要還原請到「無伺服器」\n")
		}
		_, err = runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "rsync", "-aHAX", "--delete", "--exclude=/"+fnDir, "--info=stats1", src+"/", h.path()+"/")
		return err
	}), nil
}
