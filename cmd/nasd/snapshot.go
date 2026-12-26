package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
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
	Size int64     `json:"size"`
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
	add := func(n string, auto bool, size int64) {
		if reSnap.MatchString(n) {
			t, _ := time.Parse(snapFormat, n)
			out = append(out, Snap{n, t, auto, size})
		}
	}
	if v.FS == "zfs" {
		o, err := run("zfs", "list", "-Hp", "-t", "snapshot", "-d", "1", "-o", "name,used,nas:auto", h.dataset())
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(o, "\n") {
			if f := strings.Fields(l); len(f) == 3 {
				_, n, _ := strings.Cut(f[0], "@")
				sz, _ := strconv.ParseInt(f[1], 10, 64)
				add(n, f[2] == "1", sz)
			}
		}
	} else {
		es, _ := os.ReadDir(snapDir(v, h))
		for _, e := range es {
			_, err := os.Stat(filepath.Join(snapDir(v, h), "."+e.Name()+".auto"))
			add(e.Name(), err == nil, -1)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name > out[j].Name })
	return out, nil
}

func takeSnap(share string, auto bool) (string, error) {
	v, h, err := snapTarget(share)
	if err != nil {
		return "", err
	}
	n := time.Now().UTC().Format(snapFormat)
	if v.FS == "zfs" {
		a := []string{"snapshot"}
		if auto {
			a = append(a, "-o", "nas:auto=1")
		}
		_, err = run("zfs", append(a, h.dataset()+"@"+n)...)
		return n, err
	}
	d := snapDir(v, h)
	if err := os.MkdirAll(d, 0o755); err != nil {
		return "", err
	}
	if _, err = run("btrfs", "subvolume", "snapshot", "-r", h.path(), d+"/"+n); err == nil && auto {
		err = os.WriteFile(d+"/."+n+".auto", nil, 0o600)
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
	if v.FS == "zfs" {
		_, err = run("zfs", "destroy", h.dataset()+"@"+name)
		return err
	}
	d := snapDir(v, h)
	if _, err = run("btrfs", "subvolume", "delete", d+"/"+name); err == nil {
		os.Remove(d + "/." + name + ".auto")
	}
	return err
}

func pruneSnaps(share string, keep int) error {
	l, err := listSnaps(share)
	if err != nil || keep < 1 {
		return err
	}
	l = slices.DeleteFunc(l, func(s Snap) bool { return !s.Auto })
	for i := keep; i < len(l); i++ {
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
		_, err = runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "rsync", "-aHAX", "--delete", "--info=stats1", src+"/", h.path()+"/")
		return err
	}), nil
}
