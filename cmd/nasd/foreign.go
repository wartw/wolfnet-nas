package main

import (
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

/*
Every volume carries a description of itself and its shares in .nas, so that
it can be added again after a reinstall or in another machine. Locks travel
with it, which is also why such disks cannot simply be wiped.
*/

type volumeMeta struct {
	Volume Volume  `json:"volume"`
	Shares []Share `json:"shares"`
	// Keys are the sealed passwords of the encrypted folders; see recovery.go.
	Keys map[string]string `json:"keys,omitempty"`
	Pub  string            `json:"pub,omitempty"`
}

type Foreign struct {
	ID     string   `json:"id"`
	Kind   string   `json:"kind"`
	Name   string   `json:"name"`
	Disks  []string `json:"disks"`
	Locked []string `json:"locked"`
	Shares []string `json:"shares"`
	Known  bool     `json:"known"` // made by this system, can be added
	// Saved is when the settings of the whole NAS were last written there.
	Saved  time.Time `json:"saved"`
	Sealed bool      `json:"sealed"`
	sealed string
	meta   volumeMeta
}

func metaPath(dir string) string { return filepath.Join(dir, metaDir, "volume.json") }

func saveMeta() {
	s := view()
	for _, v := range s.Volumes {
		if !isMounted("/" + v.Name) {
			continue
		}
		m := volumeMeta{Volume: v, Shares: []Share{}}
		for _, h := range s.Shares {
			if h.Volume == v.Name {
				m.Shares = append(m.Shares, h)
			}
		}
		m.Pub = s.Recovery.Pub
		for n, k := range s.Recovery.Keys {
			if strings.HasPrefix(n, v.Name+"/") {
				if m.Keys == nil {
					m.Keys = map[string]string{}
				}
				m.Keys[n] = k
			}
		}
		b, _ := json.Marshal(m)
		p := metaPath("/" + v.Name)
		if old, _ := os.ReadFile(p); string(old) != string(b) {
			os.MkdirAll(filepath.Dir(p), 0o700)
			writeFile(p, string(b), 0o600)
		}
	}
	saveSettings()
}

func (f *Foreign) read(dir string) {
	f.Locked = readClockAt(dir)
	b, err := os.ReadFile(metaPath(dir))
	if err != nil || json.Unmarshal(b, &f.meta) != nil {
		return
	}
	f.Known = f.meta.Volume.Name == f.Name && f.meta.Volume.Kind == f.Kind
	for _, h := range f.meta.Shares {
		f.Shares = append(f.Shares, h.Name)
	}
	if i, err := os.Stat(sealedPath(dir)); err == nil && i.Size() < 64<<20 {
		b, _ := os.ReadFile(sealedPath(dir))
		f.sealed, f.Saved, f.Sealed = string(b), i.ModTime(), len(b) > 0
	}
}

var foreignMu sync.Mutex

func foreignVolumes() []Foreign {
	foreignMu.Lock()
	defer foreignMu.Unlock()
	return append(foreignZFS(), foreignMD()...)
}

type poolRef struct {
	Name, ID string
	Disks    []string
}

var reGroup = regexp.MustCompile(`^(mirror|raidz\d?|spare|replacing|draid\S*)-\d+$|^(logs|cache|spares|special|dedup)$`)
var rePool = regexp.MustCompile(`^\s*(pool|id): (\S+)`)

// parseImport reads the list of pools that could be imported.
func parseImport(out string) []poolRef {
	var l []poolRef
	in := false
	for _, x := range strings.Split(out, "\n") {
		if m := rePool.FindStringSubmatch(x); m != nil {
			if m[1] == "pool" {
				l = append(l, poolRef{Name: m[2]})
				in = false
			} else if len(l) > 0 {
				l[len(l)-1].ID = m[2]
			}
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(x), "config:") {
			in = true
			continue
		}
		f := strings.Fields(x)
		if !in || len(f) < 2 || f[0] == l[len(l)-1].Name || reGroup.MatchString(f[0]) {
			continue
		}
		d := f[0]
		for _, dir := range []string{"/dev/disk/by-id/", "/dev/"} {
			if r, err := filepath.EvalSymlinks(dir + f[0]); err == nil {
				d = r
				break
			}
		}
		l[len(l)-1].Disks = append(l[len(l)-1].Disks, baseDisk(filepath.Base(d)))
	}
	return l
}

func foreignZFS() []Foreign {
	out, _ := runOpt(cmdOpt{Timeout: time.Minute}, "zpool", "import", "-d", "/dev/disk/by-id", "-d", "/dev")
	res := []Foreign{}
	for _, p := range parseImport(out) {
		if p.ID == "" {
			continue
		}
		f := Foreign{ID: p.ID, Kind: "zfs", Name: p.Name, Disks: p.Disks, Shares: []string{}, Locked: []string{}}
		tmp := "nastmp" + randHex(4)
		root := runDir + "/" + tmp
		os.MkdirAll(root, 0o700)
		if _, err := run("zpool", "import", "-d", "/dev/disk/by-id", "-d", "/dev", "-f", "-N", "-o", "readonly=on", "-o", "cachefile=none", "-R", root, "-t", p.ID, tmp); err == nil {
			run("zfs", "mount", tmp)
			f.read(root + "/" + p.Name)
			run("zpool", "export", "-f", tmp)
		}
		os.Remove(root + "/" + p.Name)
		os.Remove(root)
		res = append(res, f)
	}
	return res
}

func foreignMD() []Foreign {
	res := []Foreign{}
	startKeptData()
	out, err := run("lvs", "--noheadings", "-o", "vg_name,lv_name")
	if err != nil {
		return res
	}
	s := view()
	for _, l := range strings.Split(out, "\n") {
		x := strings.Fields(l)
		if len(x) != 2 || x[1] != "data" || !strings.HasPrefix(x[0], "nas_") || slices.ContainsFunc(s.Volumes, func(v Volume) bool { return v.Kind == "md" && v.vg() == x[0] }) {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(x[0], "nas_"), "_")
		f := Foreign{ID: x[0], Kind: "md", Name: name, Shares: []string{}, Locked: []string{}, Disks: []string{}}
		devs, _ := lsblk()
		for _, b := range devs {
			b.walk(func(c blockDev) {
				if c.Name == x[0]+"-data" && !slices.Contains(f.Disks, b.Name) {
					f.Disks = append(f.Disks, b.Name)
				}
			})
		}
		run("vgchange", "-ay", x[0])
		root := runDir + "/m" + randHex(4)
		os.MkdirAll(root, 0o700)
		if _, err := run("mount", "-o", "ro", "/dev/"+x[0]+"/data", root); err == nil {
			f.read(root)
			run("umount", root)
		}
		os.Remove(root)
		res = append(res, f)
	}
	return res
}

// adoptVolume adds a volume from an earlier installation with its shares.
func adoptVolume(id, text string) (*Job, error) {
	var key *ecdh.PrivateKey
	if text != "" {
		k, err := parseRecovery(text)
		if err != nil {
			return nil, err
		}
		key = k
	}
	l := foreignVolumes()
	i := slices.IndexFunc(l, func(f Foreign) bool { return f.ID == id })
	if i < 0 || !l[i].Known {
		return nil, errors.New("找不到可以加回的儲存空間")
	}
	f := l[i]
	if s := view(); s.volume(f.Name) != nil {
		return nil, fmt.Errorf("已經有名為 %s 的儲存空間，不能同時使用", f.Name)
	}
	return startJob("加回儲存空間 "+f.Name, func(log func(string)) error {
		opMu.Lock()
		defer opMu.Unlock()
		return adopt(f, key, log)
	}), nil
}

// adopt mounts the volume and takes over its shares. With the recovery key
// it opens the encrypted ones too.
func adopt(f Foreign, key *ecdh.PrivateKey, log func(string)) error {
	v := f.meta.Volume
	prepareMountpoint("/" + v.Name)
	var err error
	if v.Kind == "zfs" {
		err = steps(log, []string{"zpool", "import", "-d", "/dev/disk/by-id", "-f", f.ID}, []string{"zfs", "mount", "-a"})
	} else {
		if err = editFstab(v.Name, fmt.Sprintf("UUID=%s /%s %s noatime,nofail,x-systemd.device-timeout=30s 0 0", v.UUID, v.Name, v.FS)); err == nil {
			err = steps(log, []string{"systemctl", "daemon-reload"}, []string{"mount", "/" + v.Name})
		}
	}
	if err != nil {
		return err
	}
	if !isMounted("/" + v.Name) {
		return errors.New("儲存空間沒有掛載成功")
	}
	s := view()
	var add []Share
	for _, h := range f.meta.Shares {
		if s.share(h.Name) != nil {
			log("已有同名的共享資料夾，略過：" + h.Name + "\n")
			continue
		}
		// People who do not exist here lose their entry; admins keep access.
		for k := range h.Perms {
			t, n, _ := strings.Cut(k, ":")
			if t == "u" && s.user(n) == nil || t == "g" && s.group(n) == nil && n != grpUsers {
				delete(h.Perms, k)
			}
		}
		h.NFS = slices.DeleteFunc(h.NFS, func(r NFSRule) bool { return r.MapUser != "" && s.user(r.MapUser) == nil })
		h.Lock.Readers = slices.DeleteFunc(h.Lock.Readers, func(k string) bool {
			t, n, _ := strings.Cut(k, ":")
			return t == "u" && s.user(n) == nil || t == "g" && s.group(n) == nil
		})
		add = append(add, h)
	}
	if err := update(func(s *State) error {
		s.Volumes = append(s.Volumes, v)
		s.Shares = append(s.Shares, add...)
		// Without a key of its own, the NAS goes on with that of the volume.
		if s.Recovery.Pub == "" && f.meta.Pub != "" {
			s.Recovery = Recovery{Pub: f.meta.Pub, Made: time.Now()}
		}
		if s.Recovery.Pub == f.meta.Pub && len(f.meta.Keys) > 0 {
			if s.Recovery.Keys == nil {
				s.Recovery.Keys = map[string]string{}
			}
			maps.Copy(s.Recovery.Keys, f.meta.Keys)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, h := range add {
		if t := f.meta.Keys[h.dataset()]; key != nil && h.Encrypted && t != "" {
			if err := openShare(h, key, t); err != nil {
				log("「" + h.Name + "」沒有自動解鎖，請用它的密碼解鎖：" + err.Error() + "\n")
			}
		}
		if !shareLocked(h) {
			if err := applyACL(h); err != nil {
				log(err.Error() + "\n")
			}
		}
	}
	return applyShares()
}
