package main

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

func (h Share) path() string { return "/" + h.Volume + "/" + h.Name }

// dataset is the ZFS name of a share. ZFS accepts ASCII only, so other names
// get a stable hash and keep their real name in the mountpoint.
func (h Share) dataset() string {
	n := h.Name
	for _, r := range n {
		if r > 126 {
			s := sha1.Sum([]byte(n))
			n = "s-" + hex.EncodeToString(s[:8])
			break
		}
	}
	return h.Volume + "/" + n
}

const bindRoot = "/srv/nas"

// access returns "rw", "ro" or "" for a user. It mirrors the ACL that
// aclSpec writes: a user entry wins over groups; of the groups the best wins.
func access(u *User, h *Share) string {
	if u.Admin {
		return "rw"
	}
	if p := h.Perms["u:"+u.Name]; p != "" {
		if p == "none" {
			return ""
		}
		return p
	}
	best := ""
	for _, g := range append([]string{grpUsers}, u.Groups...) {
		switch h.Perms["g:"+g] {
		case "rw":
			return "rw"
		case "ro":
			best = "ro"
		}
	}
	return best
}

func aclSpec(h Share) string {
	bits := map[string]string{"rw": "rwX", "ro": "r-X", "none": "---"}
	e := []string{"u::rwX", "g::---", "o::---", "m::rwX", "g:" + grpAdmin + ":rwX"}
	keys := make([]string, 0, len(h.Perms))
	for k := range h.Perms {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if b := bits[h.Perms[k]]; b != "" {
			if strings.Contains(k, " ") { // setfacl would end the name there
				g, err := findGroup(k[2:])
				if err != nil {
					continue
				}
				k = "g:" + g.Gid
			}
			e = append(e, k+":"+b)
		}
	}
	n := len(e)
	for i := 0; i < n; i++ {
		e = append(e, "d:"+e[i])
	}
	return strings.Join(e, ",")
}

func applyACL(h Share) error {
	if len(view().cloudsIn(h.Name)) > 0 { // not into the outside storage
		stopClouds(h.Name)
		defer startClouds(h.Name)
	}
	// Ownership is reset because an owner always keeps full access, also
	// after an administrator has reduced that person's permission.
	if err := acrossShare(h, "chown", "-h", "root:root"); err != nil && lockLeft(h) == 0 {
		return err
	}
	// Locked files keep the permissions they had when they were locked.
	locked := lockLeft(h) > 0
	err := acrossShare(h, "setfacl", "--set", aclSpec(h))
	if locked {
		return nil
	}
	return err
}

// acrossShare runs chown or setfacl on everything in a shared folder, but not
// on the data of functions, which nobody else may open.
func acrossShare(h Share, name string, args ...string) error {
	all := append([]string{"-R", "-P"}, args...)
	o := cmdOpt{Timeout: 6 * time.Hour}
	if len(view().fnsIn(h.Name)) == 0 {
		_, err := runOpt(o, name, append(all, h.path())...)
		return err
	}
	_, err := run(name, append(slices.Clone(args), h.path())...)
	es, e := os.ReadDir(h.path())
	err = errors.Join(err, e)
	es = slices.DeleteFunc(es, func(e os.DirEntry) bool { return e.Name() == fnDir || e.Name() == ".zfs" })
	for c := range slices.Chunk(es, 200) {
		a := slices.Clone(all)
		for _, x := range c {
			a = append(a, h.path()+"/"+x.Name())
		}
		_, e := runOpt(o, name, a...)
		err = errors.Join(err, e)
	}
	return err
}

var reHost = regexp.MustCompile(`^[A-Za-z0-9*?][A-Za-z0-9.*?-]*$`)
var reWorkgroup = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,14}$`)

func checkShare(s State, h *Share) error {
	h.Versions = min(max(h.Versions, -1), 1440)
	if err := oneLine("說明", h.Desc); err != nil {
		return err
	}
	if h.Perms == nil {
		h.Perms = map[string]string{}
	}
	for k, p := range h.Perms {
		t, n, _ := strings.Cut(k, ":")
		if !(t == "u" && s.user(n) != nil || t == "g" && (s.group(n) != nil || n == grpUsers)) {
			return fmt.Errorf("找不到帳號或群組：%s", n)
		}
		if p != "rw" && p != "ro" && !(p == "none" && t == "u") {
			return errors.New("權限設定不正確")
		}
	}
	if h.NFS == nil {
		h.NFS = []NFSRule{}
	}
	for _, r := range h.NFS {
		_, _, err := net.ParseCIDR(r.Host)
		if err != nil && net.ParseIP(r.Host) == nil && !reHost.MatchString(r.Host) {
			return fmt.Errorf("NFS 來源不正確：%s", r.Host)
		}
		if r.MapUser != "" && s.user(r.MapUser) == nil {
			return fmt.Errorf("找不到帳號：%s", r.MapUser)
		}
	}
	if h.QuotaGB < 0 {
		return errors.New("容量上限不能是負數")
	}
	return nil
}

func createShare(h Share, passphrase string, confirmed bool) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	if err := checkShareName(h.Name); err != nil {
		return err
	}
	for _, o := range s.Shares {
		if strings.EqualFold(o.Name, h.Name) {
			return errors.New("已有同名的共享資料夾")
		}
	}
	v := s.volume(h.Volume)
	if v == nil || !isMounted("/"+h.Volume) {
		return errors.New("儲存空間不存在或尚未掛載")
	}
	if err := checkShare(s, &h); err != nil {
		return err
	}
	if err := checkLock(s, &h, nil, confirmed); err != nil {
		return err
	}
	if h.Encrypted && v.Kind != "zfs" {
		return errors.New("加密資料夾需要 ZFS 儲存空間")
	}
	p := h.path()
	if _, err := os.Lstat(p); err == nil {
		return errors.New("儲存空間上已有同名的資料夾")
	}
	var err error
	switch v.FS {
	case "zfs":
		a := []string{"create", "-o", "mountpoint=" + p}
		o := cmdOpt{}
		if h.Encrypted {
			if err := checkPassphrase(passphrase); err != nil {
				return err
			}
			a = append(a, "-o", "encryption=aes-256-gcm", "-o", "keyformat=passphrase", "-o", "keylocation=prompt")
			o.Stdin = passphrase + "\n" + passphrase + "\n"
		}
		if _, e := run("zfs", "list", h.dataset()); e == nil {
			return errors.New("ZFS 上已有同名的資料集")
		}
		if _, err = runOpt(o, "zfs", append(a, h.dataset())...); err != nil {
			// zfs can create the dataset and then fail to mount it.
			run("zfs", "destroy", h.dataset())
		}
	case "btrfs":
		_, err = run("btrfs", "subvolume", "create", p)
	default:
		err = os.Mkdir(p, 0o770)
	}
	if err != nil {
		return err
	}
	if h.QuotaGB > 0 {
		if err := setQuota(*v, h); err != nil {
			removeShareData(*v, h)
			return err
		}
	}
	if err := applyACL(h); err != nil {
		return err
	}
	if err := update(func(s *State) error { s.Shares = append(s.Shares, h); return nil }); err != nil {
		return err
	}
	if h.Encrypted {
		keepPassphrase(h, passphrase)
	}
	return applyShares()
}

func setQuota(v Volume, h Share) error {
	switch v.FS {
	case "zfs":
		q := "none"
		if h.QuotaGB > 0 {
			q = fmt.Sprintf("%dG", h.QuotaGB)
		}
		_, err := run("zfs", "set", "refquota="+q, h.dataset())
		return err
	case "btrfs":
		q := "none"
		if h.QuotaGB > 0 {
			q = fmt.Sprintf("%dG", h.QuotaGB)
			if _, err := run("btrfs", "quota", "enable", "/"+v.Name); err != nil {
				return err
			}
		}
		_, err := run("btrfs", "qgroup", "limit", q, h.path())
		return err
	}
	if h.QuotaGB > 0 {
		return errors.New("容量上限需要 ZFS 或 Btrfs 儲存空間")
	}
	return nil
}

func updateShare(h Share, confirmed bool) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	old := s.share(h.Name)
	if old == nil {
		return errors.New("找不到共享資料夾")
	}
	h.Volume, h.Encrypted = old.Volume, old.Encrypted
	if err := checkShare(s, &h); err != nil {
		return err
	}
	if shareLocked(*old) {
		return errors.New("請先解鎖這個加密資料夾")
	}
	if err := checkLock(s, &h, old, confirmed); err != nil {
		return err
	}
	if h.QuotaGB != old.QuotaGB {
		if err := setQuota(*s.volume(h.Volume), h); err != nil {
			return err
		}
	}
	if err := update(func(s *State) error { *s.share(h.Name) = h; return nil }); err != nil {
		return err
	}
	if aclSpec(h) != aclSpec(*old) {
		startJob("套用「"+h.Name+"」的權限", func(func(string)) error { return applyACL(h) })
	}
	return applyShares()
}

func removeShareData(v Volume, h Share) error {
	switch v.FS {
	case "zfs":
		_, err := run("zfs", "destroy", "-r", h.dataset())
		for i := 0; i < 10 && err != nil && strings.Contains(err.Error(), "busy"); i++ {
			time.Sleep(3 * time.Second) // a program that read the folder is just ending
			_, err = run("zfs", "destroy", "-r", h.dataset())
		}
		if err == nil {
			run("chattr", "-i", h.path()) // set by lockShare
			os.Remove(h.path())
		}
		return err
	case "btrfs":
		snaps, _ := filepath.Glob(snapDir(v, h) + "/*")
		for _, p := range snaps {
			if strings.HasPrefix(filepath.Base(p), ".") {
				os.Remove(p) // a mark, see snapshot.go. Glob finds these as well
				continue
			}
			if _, err := run("btrfs", "subvolume", "delete", p); err != nil {
				return err
			}
		}
		os.Remove(snapDir(v, h))
		_, err := run("btrfs", "subvolume", "delete", h.path())
		return err
	}
	run("chattr", "-R", "-i", h.path()) // locks that have ended
	return os.RemoveAll(h.path())
}

func deleteShare(name string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	h := s.share(name)
	if h == nil {
		return errors.New("找不到共享資料夾")
	}
	if s.S3.Enabled && s.S3.Share == name {
		return errors.New("S3 服務正在使用這個資料夾，請先停用 S3")
	}
	for _, t := range s.Tasks {
		if slices.Contains(t.Shares, name) {
			return fmt.Errorf("排程「%s」正在使用這個資料夾", t.Name)
		}
	}
	if l := s.cloudsIn(name); len(l) > 0 {
		return errors.New("裡面有外部資料夾「" + l[0].Name + "」，請先移除它")
	}
	if n := s.fnUsing(name); n != "" {
		return errors.New("函式「" + n + "」正在使用這個資料夾，請先刪除它或改用別的資料夾" + s.hint("fns"))
	}
	if err := liveShare(*h); err != nil {
		return err
	}
	// Remove it from every service first, so that nothing holds it open.
	if err := update(func(s *State) error {
		s.Shares = slices.DeleteFunc(s.Shares, func(x Share) bool { return x.Name == name })
		return nil
	}); err != nil {
		return err
	}
	err := applyShares()
	run("smbcontrol", "smbd", "close-share", name)
	letGo(name)
	defer stopSnapWork(name, "")()
	if err == nil {
		err = removeShareData(*s.volume(h.Volume), *h)
	}
	if err != nil {
		update(func(s *State) error { s.Shares = append(s.Shares, *h); return nil })
		applyShares()
	}
	return err
}

// shareLocked is true for an encrypted share without its key, and for any
// share whose volume is not mounted.
func shareLocked(h Share) bool {
	if !isMounted("/" + h.Volume) {
		return true
	}
	if _, busy := locking.Load(h.Name); busy {
		return true
	}
	return h.Encrypted && !isMounted(h.path())
}

// locking holds the names of folders that are being locked right now.
var locking sync.Map

func lockShare(name string, lock bool, pass string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	h := s.share(name)
	if h == nil || !h.Encrypted {
		return errors.New("找不到加密資料夾")
	}
	if !lock {
		pass = folderPass(*h, pass)
		if _, err := runOpt(cmdOpt{Stdin: pass + "\n"}, "zfs", "load-key", h.dataset()); err != nil && !strings.Contains(err.Error(), "already loaded") {
			return errors.New("加密密碼不正確")
		}
		if s.Recovery.Keys[h.dataset()] == "" && rightPassphrase(*h, pass) {
			keepPassphrase(*h, pass)
		}
		if _, err := run("zfs", "mount", h.dataset()); err != nil {
			return err
		}
		err := applyShares()
		go startClouds(name)
		go startFns(name)
		return err
	}
	// From here on the folder counts as locked, so that the file manager's
	// processes let go of it and no new one opens it.
	locking.Store(name, true)
	defer locking.Delete(name)
	run("smbcontrol", "smbd", "close-share", name)
	unbind(name)
	resetWorkers()
	stopClouds(name)
	stopFns(name)
	defer stopSnapWork(name, "")()
	run("exportfs", "-ua")
	run("exportfs", "-f")
	var err error
	for i := 0; i < 6; i++ { // closing takes the other programs a moment
		letGo(name)
		if _, err = run("zfs", "unmount", "-f", h.dataset()); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if err != nil {
		locking.Delete(name)
		applyShares()
		go startClouds(name)
		go startFns(name)
		return errors.New("還有程式正在使用這個資料夾，沒有上鎖。請先停止使用它的容器、SFTP 或 FTP 連線")
	}
	run("chattr", "+i", h.path())
	if _, err := run("zfs", "unload-key", h.dataset()); err != nil {
		return err
	}
	return applyShares()
}

func unbind(name string) {
	p := bindRoot + "/" + name
	if isMounted(p) {
		if _, err := run("umount", p); err != nil {
			run("umount", "-l", p)
		}
	}
	os.Remove(p)
}

// applyShares writes the configuration of every file service from the state.
func applyShares() error {
	s := view()
	open := []Share{}
	for _, h := range s.Shares {
		if !shareLocked(h) {
			open = append(open, h)
		}
	}
	// A root-owned tree with one bind mount per share is the chroot for
	// FTP and SFTP.
	os.MkdirAll(bindRoot, 0o755)
	want := map[string]bool{}
	// FTP and SFTP do not record who reads what, so folders with file locks
	// stay out of their tree.
	tree := slices.DeleteFunc(slices.Clone(open), func(h Share) bool { return h.Lock.On })
	for _, h := range tree {
		want[h.Name] = true
	}
	if es, err := os.ReadDir(bindRoot); err == nil {
		for _, e := range es {
			if !want[e.Name()] {
				unbind(e.Name())
			}
		}
	}
	for _, h := range tree {
		p := bindRoot + "/" + h.Name
		if !isMounted(p) {
			os.Mkdir(p, 0o755)
			if _, err := run("mount", "--bind", h.path(), p); err != nil {
				return err
			}
		}
	}
	defer resetWorkers()
	if err := writeFile("/etc/samba/smb.conf", smbConf(s, open), 0o644); err != nil {
		return err
	}
	if _, err := run("testparm", "-s", "/etc/samba/smb.conf"); err != nil {
		return err
	}
	if err := toggle(s.Services.SMB, "smbd", "wsdd"); err != nil {
		return err
	}
	if s.Services.SMB {
		run("smbcontrol", "all", "reload-config")
	}
	os.MkdirAll("/etc/exports.d", 0o755)
	if err := writeFile("/etc/exports.d/nas.exports", exportsConf(s, open), 0o644); err != nil {
		return err
	}
	if err := toggle(s.Services.NFS, "nfs-server"); err != nil {
		return err
	}
	if s.Services.NFS {
		if _, err := run("exportfs", "-ra"); err != nil {
			return err
		}
	}
	return nil
}

func unitActive(u string) bool {
	_, err := run("systemctl", "is-active", "--quiet", u)
	return err == nil
}

func toggle(on bool, units ...string) error {
	for i, u := range units {
		var err error
		if on {
			if !unitActive(u) {
				run("systemctl", "unmask", u)
				_, err = run("systemctl", "enable", "--now", u)
			}
		} else {
			_, err = run("systemctl", "disable", "--now", u)
		}
		if err != nil && i == 0 {
			return err // later units are helpers such as network discovery
		}
	}
	return nil
}

func smbConf(s State, open []Share) string {
	role := smbDomain(s.Domain)
	if role == "" {
		role = "\tserver role = standalone server\n\tsecurity = user\n"
	}
	var b strings.Builder
	enc := "desired"
	if s.Services.SMBEnc {
		enc = "required"
	}
	fmt.Fprintf(&b, `# Written by nasd. Changes here are lost.
[global]
	workgroup = %s
	server string = NAS
%s	map to guest = never
	passdb backend = tdbsam
	server min protocol = SMB2_10
	server smb encrypt = %s
	log file = /var/log/samba/log.%%m
	log level = 0 auth_json_audit:2@/var/log/samba/nas-auth.log
	max log size = 1000
	load printers = no
	printing = bsd
	printcap name = /dev/null
	disable spoolss = yes
	unix extensions = no
	wide links = no
	access based share enum = yes
	fruit:metadata = stream
	fruit:model = MacSamba
	include = /etc/samba/nas-extra.conf
`, s.Services.Workgroup, role, enc)
	yn := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	for _, h := range open {
		vol := s.volume(h.Volume)
		var valid, write []string
		for i := range s.Users {
			u := &s.Users[i]
			if u.off() || s.Guard.Blocked[u.Name] != 0 || !s.mayUse(u, "smb") {
				continue
			}
			switch access(u, &h) {
			case "rw":
				write = append(write, u.Name)
				valid = append(valid, u.Name)
			case "ro":
				valid = append(valid, u.Name)
			}
		}
		if len(valid) == 0 {
			valid = []string{"root"} // an empty list would mean everyone
		}
		vfs := []string{"full_audit", "catia", "fruit", "streams_xattr"}
		if h.Recycle {
			vfs = append(vfs, "recycle")
		}
		snap := vol != nil && (vol.FS == "zfs" || vol.FS == "btrfs")
		if snap = snap && (!h.Lock.On || len(h.Lock.Readers) == 0); snap { // see snapBase
			vfs = append(vfs, "shadow_copy2")
		}
		fmt.Fprintf(&b, "\n[%s]\n\tpath = %s\n\tcomment = %s\n\tbrowseable = %s\n\tread only = yes\n\tvalid users = %s\n", h.Name, h.path(), strings.ReplaceAll(h.Desc, "%", "%%"), yn(!h.Hidden), strings.Join(valid, " "))
		if len(write) > 0 {
			fmt.Fprintf(&b, "\twrite list = %s\n", strings.Join(write, " "))
		}
		fmt.Fprintf(&b, "\tcreate mask = 0770\n\tdirectory mask = 0770\n\tinherit acls = yes\n\tveto files = /.zfs/.~upload-*/.functions/\n\tdelete veto files = no\n\tvfs objects = %s\n", strings.Join(vfs, " "))
		if h.Recycle {
			b.WriteString("\trecycle:repository = #recycle\n\trecycle:keeptree = yes\n\trecycle:versions = yes\n\trecycle:touch = yes\n\trecycle:directory_mode = 0770\n")
		}
		if snap {
			d := ".zfs/snapshot"
			if vol.FS == "btrfs" {
				d = snapDir(*vol, h)
			}
			fmt.Fprintf(&b, "\tshadow:snapdir = %s\n\tshadow:format = %s\n\tshadow:sort = desc\n\tshadow:localtime = no\n", d, "GMT-%Y.%m.%d-%H.%M.%S")
		}
		ops, bad := "connect renameat unlinkat", "none"
		if h.Lock.On {
			bad = "create_file renameat unlinkat mkdirat"
			ops = "connect " + bad
		}
		fmt.Fprintf(&b, "\tfull_audit:prefix = %%u|%s|%%I\n\tfull_audit:success = %s\n\tfull_audit:failure = %s\n\tfull_audit:facility = local5\n\tfull_audit:priority = notice\n", h.Name, ops, bad)
		if h.TimeMachine {
			b.WriteString("\tfruit:time machine = yes\n")
		}
	}
	return b.String()
}

func exportsConf(s State, open []Share) string {
	var b strings.Builder
	b.WriteString("# Written by nasd. Changes here are lost.\n")
	for _, h := range open {
		if len(h.NFS) == 0 {
			continue
		}
		id := sha1.Sum([]byte("nas-share:" + h.Name))
		x := hex.EncodeToString(id[:16])
		fsid := fmt.Sprintf("%s-%s-%s-%s-%s", x[:8], x[8:12], x[12:16], x[16:20], x[20:32])
		fmt.Fprintf(&b, "\"%s\"", h.path())
		for _, r := range h.NFS {
			o := "ro"
			if r.RW {
				o = "rw"
			}
			o += ",sync,no_subtree_check,fsid=" + fsid
			if r.MapUser != "" {
				if u, err := findUser(r.MapUser); err == nil {
					o += ",all_squash,anonuid=" + u.Uid + ",anongid=" + u.Gid
				}
			} else {
				o += ",root_squash"
			}
			fmt.Fprintf(&b, " %s(%s)", r.Host, o)
		}
		b.WriteString("\n")
	}
	return b.String()
}

const vsftpdConf = `# Written by nasd. Changes here are lost.
listen=NO
listen_ipv6=YES
anonymous_enable=NO
local_enable=YES
write_enable=YES
local_umask=007
chroot_local_user=YES
local_root=/srv/nas
userlist_enable=YES
userlist_deny=NO
userlist_file=/etc/vsftpd.nas-users
pam_service_name=nas-ftp
utf8_filesystem=YES
ssl_enable=YES
force_local_logins_ssl=%s
force_local_data_ssl=%s
require_ssl_reuse=NO
rsa_cert_file=/var/lib/nasd/tls/cert.pem
rsa_private_key_file=/var/lib/nasd/tls/key.pem
ssl_ciphers=HIGH
pasv_min_port=55536
pasv_max_port=55663
secure_chroot_dir=/var/run/vsftpd/empty
xferlog_enable=YES
xferlog_std_format=NO
vsftpd_log_file=/var/log/vsftpd.log
`

func applyServices() error {
	s := view()
	names := ""
	for _, u := range s.Users {
		if !u.off() && s.mayUse(&u, "ftp") {
			names += u.Name + "\n"
		}
	}
	if err := writeFile("/etc/vsftpd.nas-users", names, 0o600); err != nil {
		return err
	}
	if err := writeFile("/etc/pam.d/nas-ftp", "@include common-auth\n@include common-account\n@include common-session-noninteractive\n", 0o644); err != nil {
		return err
	}
	if s.Services.FTP {
		if err := writeFile("/etc/vsftpd.conf", fmt.Sprintf(vsftpdConf, "YES", "YES"), 0o600); err != nil {
			return err
		}
		run("systemctl", "stop", "vsftpd")
	}
	if err := toggle(s.Services.FTP, "vsftpd"); err != nil {
		return err
	}
	sshd := "/etc/ssh/sshd_config.d/nas-sftp.conf"
	if s.Services.SFTP {
		conf := "# Written by nasd\nMatch Group " + grpSFTP + "\n\tChrootDirectory " + bindRoot + "\n\tForceCommand internal-sftp -u 0007\n\tPasswordAuthentication yes\n\tAllowTcpForwarding no\n\tX11Forwarding no\n\tPermitTunnel no\nMatch all\n"
		if err := writeFile(sshd, conf, 0o644); err != nil {
			return err
		}
		if _, err := run("sshd", "-t"); err != nil {
			os.Remove(sshd)
			return err
		}
		if err := toggle(true, "ssh"); err != nil {
			return err
		}
	} else {
		os.Remove(sshd)
	}
	for _, u := range s.Users {
		if u.From == fromDomain {
			continue
		}
		run("usermod", "-G", linuxGroups(u, s.Services.SFTP && s.mayUse(&u, "sftp")), u.Name)
	}
	if err := domainMembers(s); err != nil {
		return err
	}
	run("systemctl", "reload", "ssh")
	if _, err := os.Stat("/etc/samba/nas-extra.conf"); err != nil {
		writeFile("/etc/samba/nas-extra.conf", "# Your own Samba [global] settings go here.\n", 0o644)
	}
	return applyShares()
}
