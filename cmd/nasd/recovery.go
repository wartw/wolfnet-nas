package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

/*
What is needed after broken hardware is replaced. Nothing that opens data is
tied to the machine: an encrypted folder opens with its password anywhere.
The recovery key covers the rest. The NAS keeps only its public half and
seals two things to it, next to the data on every volume: the passwords of
the encrypted folders, and the settings with the accounts. Whoever has the
disks but not the key can read neither. On a new machine the key brings back
everything at once. File locks are not part of this: they live on the volume.
*/

type Recovery struct {
	Pub  string    `json:"pub,omitempty"`
	Made time.Time `json:"made"`
	// Keys are the sealed passwords of encrypted folders, by dataset.
	Keys map[string]string `json:"keys,omitempty"`
}

const recoveryInfo = "nas recovery v1"

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// recoveryText writes the key so that it can be typed from paper.
func recoveryText(k *ecdh.PrivateKey) string {
	sum := sha256.Sum256(k.Bytes())
	s := b32.EncodeToString(append(k.Bytes(), sum[:3]...))
	p := []string{"NAS"}
	for i := 0; i < len(s); i += 7 {
		p = append(p, s[i:min(i+7, len(s))])
	}
	return strings.Join(p, "-")
}

var errRecovery = errors.New("復原金鑰不正確，請檢查有沒有打錯")

func parseRecovery(s string) (*ecdh.PrivateKey, error) {
	s = strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= '2' && r <= '7' {
			return r
		}
		return -1
	}, strings.ToUpper(s))
	b, err := b32.DecodeString(strings.TrimPrefix(s, "NAS"))
	if err != nil || len(b) != 35 {
		return nil, errRecovery
	}
	if sum := sha256.Sum256(b[:32]); string(sum[:3]) != string(b[32:]) {
		return nil, errRecovery
	}
	return ecdh.X25519().NewPrivateKey(b[:32])
}

func sealKey(shared, eph, pub []byte) (cipher.AEAD, error) {
	k, err := hkdf.Key(sha256.New, shared, append(slices.Clone(eph), pub...), recoveryInfo, 32)
	if err != nil {
		return nil, err
	}
	c, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(c)
}

// seal encrypts for the owner of the recovery key. Every call uses a new key,
// so the fixed nonce is used once. what binds the text to its place.
func seal(pub string, what string, b []byte) (string, error) {
	raw, err := base64.StdEncoding.DecodeString(pub)
	if err != nil {
		return "", err
	}
	p, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return "", err
	}
	e, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	sh, err := e.ECDH(p)
	if err != nil {
		return "", err
	}
	eph := e.PublicKey().Bytes()
	g, err := sealKey(sh, eph, raw)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(g.Seal(eph, make([]byte, g.NonceSize()), b, []byte(what))), nil
}

func unseal(k *ecdh.PrivateKey, what, text string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(text)
	if err != nil || len(b) < 48 {
		return nil, errors.New("備份檔案損壞")
	}
	p, err := ecdh.X25519().NewPublicKey(b[:32])
	if err != nil {
		return nil, err
	}
	sh, err := k.ECDH(p)
	if err != nil {
		return nil, err
	}
	g, err := sealKey(sh, b[:32], k.PublicKey().Bytes())
	if err != nil {
		return nil, err
	}
	out, err := g.Open(nil, make([]byte, g.NonceSize()), b[32:], []byte(what))
	if err != nil {
		return nil, errors.New("這把復原金鑰不能解開這份資料")
	}
	return out, nil
}

// ---- keys of encrypted folders ----

// keepPassphrase seals the password of a folder that was just used.
func keepPassphrase(h Share, pass string) {
	r := view().Recovery
	if r.Pub == "" {
		return
	}
	t, err := seal(r.Pub, h.dataset(), []byte(pass))
	if err == nil {
		err = update(func(s *State) error {
			if s.Recovery.Keys == nil {
				s.Recovery.Keys = map[string]string{}
			}
			s.Recovery.Keys[h.dataset()] = t
			return nil
		})
	}
	if err != nil {
		event("warn", "「"+h.Name+"」的密碼沒有存進復原資料："+err.Error())
	}
}

// folderPass accepts the password of a folder or the recovery key.
func folderPass(h Share, text string) string {
	k, err := parseRecovery(text)
	if err != nil {
		return text
	}
	if b, err := unseal(k, h.dataset(), view().Recovery.Keys[h.dataset()]); err == nil {
		return string(b)
	}
	return text
}

func openShare(h Share, key *ecdh.PrivateKey, sealed string) error {
	b, err := unseal(key, h.dataset(), sealed)
	if err != nil {
		return err
	}
	if _, err := runOpt(cmdOpt{Stdin: string(b) + "\n"}, "zfs", "load-key", h.dataset()); err != nil {
		return err
	}
	if _, err = run("zfs", "mount", h.dataset()); err != nil {
		return err
	}
	if s := view(); s.Recovery.Keys[h.dataset()] == "" { // this NAS has another key
		keepPassphrase(h, string(b))
	}
	return nil
}

func checkPassphrase(p string) error {
	if len(p) < 8 {
		return errors.New("加密密碼至少要 8 個字元")
	}
	if len(p) > 512 {
		return errors.New("加密密碼太長")
	}
	return oneLine("加密密碼", p)
}

// rightPassphrase tests a password without changing anything.
func rightPassphrase(h Share, pass string) bool {
	_, err := runOpt(cmdOpt{Stdin: pass + "\n"}, "zfs", "load-key", "-n", h.dataset())
	return err == nil
}

// setPassphrase changes the password of an encrypted folder. With an empty
// new one it only notes the present one for the recovery key.
func setPassphrase(name, old, pass string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	h := s.share(name)
	if h == nil || !h.Encrypted {
		return errors.New("找不到加密資料夾")
	}
	if shareLocked(*h) {
		return errors.New("請先解鎖這個資料夾")
	}
	old = folderPass(*h, old)
	if !rightPassphrase(*h, old) {
		return errors.New("目前的密碼不正確")
	}
	if pass != "" {
		if err := checkPassphrase(pass); err != nil {
			return err
		}
		if _, err := runOpt(cmdOpt{Stdin: pass + "\n" + pass + "\n"}, "zfs", "change-key", "-o", "keyformat=passphrase", "-o", "keylocation=prompt", h.dataset()); err != nil {
			return err
		}
		old = pass
	}
	keepPassphrase(*h, old)
	saveMeta()
	return nil
}

// newRecovery makes a key and returns its text, which is not kept. With the
// earlier key the sealed passwords move to the new one.
func newRecovery(old string) (string, error) {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	r := Recovery{Pub: base64.StdEncoding.EncodeToString(k.PublicKey().Bytes()), Made: time.Now(), Keys: map[string]string{}}
	if old != "" {
		o, err := parseRecovery(old)
		if err != nil {
			return "", err
		}
		if base64.StdEncoding.EncodeToString(o.PublicKey().Bytes()) != s.Recovery.Pub {
			return "", errors.New("這不是目前的復原金鑰")
		}
		for n, t := range s.Recovery.Keys {
			b, err := unseal(o, n, t)
			if err != nil {
				return "", err
			}
			if r.Keys[n], err = seal(r.Pub, n, b); err != nil {
				return "", err
			}
		}
	}
	if err := update(func(s *State) error { s.Recovery = r; return nil }); err != nil {
		return "", err
	}
	saveMeta()
	return recoveryText(k), nil
}

type recoveryView struct {
	Made    time.Time `json:"made"`
	On      bool      `json:"on"`
	Volumes []struct {
		Name   string    `json:"name"`
		At     time.Time `json:"at"`     // when the settings were last saved there
		System bool      `json:"system"` // on the disks of the system
	} `json:"volumes"`
	Shares []struct {
		Name string `json:"name"`
		Kept bool   `json:"kept"` // the recovery key opens it
	} `json:"shares"`
}

func recoveryStatus() recoveryView {
	s := view()
	v := recoveryView{Made: s.Recovery.Made, On: s.Recovery.Pub != ""}
	for _, x := range s.Volumes {
		var at time.Time
		if i, err := os.Stat(sealedPath("/" + x.Name)); err == nil && isMounted("/"+x.Name) {
			at = i.ModTime()
		}
		i, _ := lastInfo(x)
		v.Volumes = append(v.Volumes, struct {
			Name   string    `json:"name"`
			At     time.Time `json:"at"`
			System bool      `json:"system"`
		}{x.Name, at, i.OnSystem == "yes"})
	}
	for _, h := range s.Shares {
		if h.Encrypted {
			v.Shares = append(v.Shares, struct {
				Name string `json:"name"`
				Kept bool   `json:"kept"`
			}{h.Name, s.Recovery.Keys[h.dataset()] != ""})
		}
	}
	return v
}

// ---- settings next to the data ----

type savedID struct {
	Name   string `json:"name"`
	UID    int    `json:"uid"`
	GID    int    `json:"gid"`
	Shadow string `json:"shadow,omitempty"` // Linux password hash
	SMB    string `json:"smb,omitempty"`    // the rest of its smbpasswd line
}

type savedSettings struct {
	Version string            `json:"version"`
	State   json.RawMessage   `json:"state"`
	Users   []savedID         `json:"users"`
	Groups  []savedID         `json:"groups"`
	Files   map[string][]byte `json:"files"` // below stateDir
}

const sealedName = "settings.sealed"

func sealedPath(dir string) string { return filepath.Join(dir, metaDir, sealedName) }

// savedDirs hold certificates. Their keys cannot be made again without the
// certificate authority.
var savedDirs = []string{"tls", "certs"}

func collectSettings() (savedSettings, error) {
	s := savedSettings{Version: version, Files: map[string][]byte{}}
	b, err := os.ReadFile(filepath.Join(stateDir, "state.json"))
	if err != nil {
		return s, err
	}
	s.State = b
	shadow := map[string]string{}
	if b, err := os.ReadFile("/etc/shadow"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Split(l, ":"); len(f) > 1 {
				shadow[f[0]] = f[1]
			}
		}
	}
	smb, _ := run("pdbedit", "-L", "-w")
	now := view()
	for _, u := range now.Users {
		if u.From == fromDomain {
			continue
		}
		x, err := user.Lookup(u.Name)
		if err != nil {
			continue
		}
		id := savedID{Name: u.Name, Shadow: strings.TrimLeft(shadow[u.Name], "!")}
		id.UID, _ = strconv.Atoi(x.Uid)
		id.GID, _ = strconv.Atoi(x.Gid)
		for _, l := range strings.Split(smb, "\n") {
			if r, ok := strings.CutPrefix(l, u.Name+":"); ok {
				id.SMB = ":" + r
			}
		}
		s.Users = append(s.Users, id)
	}
	gs := []string{grpUsers, grpAdmin, grpSFTP}
	for _, g := range now.Groups {
		if g.From != fromDomain {
			gs = append(gs, g.Name)
		}
	}
	for _, n := range gs {
		if g, err := user.LookupGroup(n); err == nil {
			id, _ := strconv.Atoi(g.Gid)
			s.Groups = append(s.Groups, savedID{Name: n, GID: id})
		}
	}
	for _, d := range savedDirs {
		filepath.WalkDir(filepath.Join(stateDir, d), func(p string, e os.DirEntry, err error) error {
			if err == nil && e.Type().IsRegular() {
				if i, err := e.Info(); err == nil && i.Size() < 1<<20 {
					if b, err := os.ReadFile(p); err == nil {
						r, _ := filepath.Rel(stateDir, p)
						s.Files[r] = b
					}
				}
			}
			return nil
		})
	}
	return s, nil
}

// saveSettings writes the sealed settings to every volume when they changed.
// Beside each copy lies a hash that only this NAS can make, so that writing
// nothing new needs no key.
func saveSettings() {
	s := view()
	if s.Recovery.Pub == "" || len(s.Volumes) == 0 {
		return
	}
	c, err := collectSettings()
	if err != nil {
		return
	}
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(append([]byte(s.Recovery.Pub), b...))
	mark := hex.EncodeToString(sum[:])
	text := ""
	for _, v := range s.Volumes {
		note := filepath.Join(stateDir, "saved-"+v.Name)
		if !isMounted("/" + v.Name) {
			continue
		}
		if old, _ := os.ReadFile(note); string(old) == mark && exists(sealedPath("/"+v.Name)) {
			continue
		}
		if text == "" {
			if text, err = seal(s.Recovery.Pub, sealedName, b); err != nil {
				return
			}
		}
		if err := writeFile(sealedPath("/"+v.Name), text, 0o600); err != nil {
			alert("settings:"+v.Name, err.Error(), "warn", "NAS 的設定沒有備份到 "+v.Name+"："+err.Error())
			continue
		}
		alert("settings:"+v.Name, "", "", "")
		writeFile(note, mark, 0o600)
	}
}

// ---- a new machine ----

// smbLine is the entry of an account in Samba, without the name.
func smbLine(name string) (string, error) {
	out, err := run("pdbedit", "-L", "-w", "-u", name)
	if err != nil {
		return "", err
	}
	for _, l := range strings.Split(out, "\n") {
		if r, ok := strings.CutPrefix(l, name+":"); ok {
			return ":" + r, nil
		}
	}
	return "", errors.New("讀不到這個帳號的 SMB 密碼")
}

func putSMB(name, line string) error {
	// The second field is the number of the account, which may have changed.
	f := strings.Split(line, ":")
	x, err := user.Lookup(name)
	if err != nil {
		return err
	}
	if len(f) < 5 || strings.ContainsAny(line, "\n\r") {
		return errors.New("SMB 密碼的格式不正確")
	}
	f[1] = x.Uid
	tmp := filepath.Join(stateDir, ".smb-"+randHex(6))
	if err := os.WriteFile(tmp, []byte(name+strings.Join(f, ":")+"\n"), 0o600); err != nil {
		return err
	}
	defer os.Remove(tmp)
	if _, err := run("pdbedit", "-i", "smbpasswd:"+tmp); err != nil {
		return err
	}
	_, err = run("pdbedit", "-L", "-u", name)
	return err
}

func badID(n int) bool { return n < 1000 || n > 59999 }

func freeID(taken map[int]bool) int {
	for n := 1000; ; n++ {
		_, e1 := user.LookupId(strconv.Itoa(n))
		_, e2 := user.LookupGroupId(strconv.Itoa(n))
		if e1 != nil && e2 != nil && !taken[n] {
			return n
		}
	}
}

// moveID gives an account of this machine another number. It owns nothing
// yet, because this only happens before there is any volume.
func moveID(name string, uid int) error {
	line, serr := smbLine(name)
	if serr == nil {
		if _, err := run("smbpasswd", "-x", name); err != nil {
			return err
		}
	}
	run("pkill", "-KILL", "-U", name)
	_, err := run("groupmod", "-g", strconv.Itoa(uid), name)
	if err == nil {
		_, err = run("usermod", "-u", strconv.Itoa(uid), "-g", strconv.Itoa(uid), name)
	}
	if serr == nil {
		err = errors.Join(err, putSMB(name, line))
	}
	return err
}

func (f *Foreign) settings(key *ecdh.PrivateKey) (*savedSettings, *State, error) {
	if f.sealed == "" {
		return nil, nil, errors.New("這些硬碟上沒有設定備份")
	}
	b, err := unseal(key, sealedName, f.sealed)
	if err != nil {
		return nil, nil, err
	}
	var c savedSettings
	var s State
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(c.State, &s); err != nil {
		return nil, nil, err
	}
	if len(unknownKeys(c.State)) > 0 {
		return nil, nil, fmt.Errorf("這份備份來自較新的版本（%s）。請先更新這台 NAS，再重試", c.Version)
	}
	return &c, &s, nil
}

// restoreNAS takes over the accounts, settings and volumes of a NAS whose
// disks were moved into this new one.
func restoreNAS(id, text string) (*Job, error) {
	key, err := parseRecovery(text)
	if err != nil {
		return nil, err
	}
	l := foreignVolumes()
	i := slices.IndexFunc(l, func(f Foreign) bool { return f.ID == id })
	if i < 0 {
		return nil, errors.New("找不到這個儲存空間")
	}
	c, old, err := l[i].settings(key)
	if err != nil {
		return nil, err
	}
	fresh := func() error {
		if s := view(); len(s.Volumes)+len(s.Shares)+len(s.Apps) > 0 || s.Domain.Kind != "" {
			return errors.New("這台 NAS 已經有自己的儲存空間或網域。整台接回只能在剛安裝好的 NAS 上做，這裡請改用「只加回儲存空間」")
		}
		return nil
	}
	if err := fresh(); err != nil {
		return nil, err
	}
	return startJob("接回舊 NAS", func(log func(string)) error {
		opMu.Lock()
		defer opMu.Unlock()
		if err := fresh(); err != nil {
			return err
		}
		log("恢復帳號和群組\n")
		if err := restoreAccounts(c, old, log); err != nil {
			return err
		}
		for n, b := range c.Files {
			if !filepath.IsLocal(n) || !slices.Contains(savedDirs, strings.Split(n, "/")[0]) {
				continue
			}
			p := filepath.Join(stateDir, n)
			os.MkdirAll(filepath.Dir(p), 0o700)
			if err := writeFile(p, string(b), 0o600); err != nil {
				return err
			}
		}
		var missing []string
		for _, v := range old.Volumes {
			j := slices.IndexFunc(l, func(f Foreign) bool { return f.Known && f.Name == v.Name && f.meta.Volume.Tag == v.Tag })
			if j < 0 {
				missing = append(missing, v.Name)
				continue
			}
			log("加回儲存空間 " + v.Name + "\n")
			if err := adopt(l[j], key, log); err != nil {
				log(err.Error() + "\n")
				missing = append(missing, v.Name)
			}
		}
		if err := applyServices(); err != nil {
			log(err.Error() + "\n")
		}
		if len(view().Apps) > 0 {
			if err := wakeDocker(); err != nil {
				log(err.Error() + "\n")
			}
		}
		for _, a := range view().Apps {
			if !exists(appDir(a) + "/compose.yml") {
				continue
			}
			log("啟動應用 " + a.ID + "\n")
			if err := compose(a, log, "up", "-d"); err != nil {
				log("沒有啟動，之後可以在「應用」重試：" + err.Error() + "\n")
			}
		}
		if len(missing) > 0 {
			event("warn", "接回舊 NAS 時，這些儲存空間沒有加回："+strings.Join(missing, "、"))
			log("沒有加回：" + strings.Join(missing, "、") + "。接上硬碟後，可以到「儲存空間」單獨加回\n")
		}
		if old.Domain.Kind != "" {
			event("warn", "舊 NAS 有加入網域，請到「網域」重新加入，並重新設定網域帳號的資料夾權限")
			log("舊 NAS 有加入網域，要重新加入一次\n")
		}
		event("info", "已接回舊 NAS 的帳號、設定和儲存空間")
		log("完成。NAS 服務會在幾秒後重新啟動，請用原本的帳號登入\n")
		_, err := run("systemd-run", "--quiet", "--collect", "--on-active=5", "systemctl", "restart", "nasd")
		return err
	}), nil
}

// restoreAccounts brings accounts back under their old numbers, because the
// permissions of locked files hold numbers and can no longer be changed.
func restoreAccounts(c *savedSettings, old *State, log func(string)) error {
	now := view()
	taken := map[int]bool{}
	for _, x := range append(slices.Clone(c.Users), c.Groups...) {
		taken[x.UID], taken[x.GID] = true, true
	}
	for _, u := range now.Users { // out of the way
		if err := moveID(u.Name, freeID(taken)); err != nil {
			return err
		}
	}
	for _, g := range c.Groups {
		id := strconv.Itoa(g.GID)
		if slices.Contains([]string{grpUsers, grpAdmin, grpSFTP}, g.Name) {
			cur, err := user.LookupGroup(g.Name)
			if err != nil || cur.Gid == id || g.GID < 100 || g.GID > 999 {
				continue
			}
			if _, err := run("groupmod", "-g", id, g.Name); err != nil {
				log("群組編號 " + id + " 已被系統使用，" + g.Name + " 改用新的編號\n")
			}
			continue
		}
		if !reUser.MatchString(g.Name) || badID(g.GID) {
			return errors.New("備份裡的群組不正確：" + g.Name)
		}
		if _, err := user.LookupGroup(g.Name); err == nil {
			if now.group(g.Name) == nil {
				return errors.New("群組名稱已被系統使用：" + g.Name)
			}
			run("groupdel", g.Name)
		}
		if _, err := run("groupadd", "-g", id, g.Name); err != nil {
			return err
		}
	}
	keep := map[string]savedID{}
	for _, u := range c.Users {
		if !reUser.MatchString(u.Name) || badID(u.UID) || badID(u.GID) {
			return errors.New("備份裡的帳號不正確：" + u.Name)
		}
		if now.user(u.Name) != nil {
			if err := moveID(u.Name, u.UID); err != nil {
				return err
			}
			if u.GID != u.UID {
				run("groupmod", "-g", strconv.Itoa(u.GID), u.Name)
			}
			keep[u.Name] = u
			continue
		}
		if _, err := user.Lookup(u.Name); err == nil {
			return errors.New("帳號名稱已被系統使用：" + u.Name)
		}
		if err := steps(func(string) {}, []string{"groupadd", "-g", strconv.Itoa(u.GID), u.Name},
			[]string{"useradd", "-M", "-d", bindRoot, "-s", "/usr/sbin/nologin", "-u", strconv.Itoa(u.UID), "-g", strconv.Itoa(u.GID), u.Name}); err != nil {
			return err
		}
		if u.Shadow != "" && !strings.ContainsAny(u.Shadow, ":\n\r") {
			if _, err := runOpt(cmdOpt{Stdin: u.Name + ":" + u.Shadow + "\n"}, "chpasswd", "-e"); err != nil {
				return err
			}
		}
		if u.SMB != "" {
			if err := putSMB(u.Name, u.SMB); err != nil {
				log(u.Name + " 的 SMB 密碼沒有恢復，請重設密碼：" + err.Error() + "\n")
			}
		}
		keep[u.Name] = u
	}
	next := *old
	next.Users = slices.DeleteFunc(next.Users, func(u User) bool { return u.From == fromDomain || keep[u.Name].Name == "" })
	next.Groups = slices.DeleteFunc(next.Groups, func(g Group) bool { return g.From == fromDomain })
	for i := range next.Users {
		u := &next.Users[i]
		u.Groups = slices.DeleteFunc(u.Groups, func(g string) bool { return next.group(g) == nil })
	}
	// Whoever set up the new machine keeps the password chosen there.
	for _, u := range now.Users {
		if o := next.user(u.Name); o != nil {
			o.Hash, o.TOTP, o.Admin, o.Disabled = u.Hash, u.TOTP, o.Admin || u.Admin, false
		} else {
			u.Groups = []string{}
			next.Users = append(next.Users, u)
		}
	}
	gone := func(n string) bool { return next.user(n) == nil }
	next.S3.Keys = slices.DeleteFunc(next.S3.Keys, func(k S3Key) bool { return k.User != "" && gone(k.User) })
	next.Links = slices.DeleteFunc(next.Links, func(l Link) bool { return gone(l.User) })
	for _, u := range next.Users {
		if _, err := run("usermod", "-G", linuxGroups(u, next.Services.SFTP && next.mayUse(&u, "sftp")), u.Name); err != nil {
			return err
		}
		if u.Disabled {
			run("usermod", "-L", u.Name)
			run("smbpasswd", "-d", u.Name)
		}
	}
	// These belong to the machine or come with the volumes.
	next.Volumes, next.Shares, next.Domain = nil, nil, Domain{}
	next.Net, next.RootLock = now.Net, now.RootLock
	next.Swap.Kind = now.Swap.Kind
	resetWorkers()
	return update(func(s *State) error { *s = next; return nil })
}
