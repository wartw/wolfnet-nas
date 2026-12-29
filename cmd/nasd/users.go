package main

import (
	"errors"
	"fmt"
	"os/user"
	"slices"
	"strings"
	"unicode/utf8"
)

// Every NAS account is also a Linux account without a login shell, so that
// Samba, FTP, SFTP, NFS mapping and the file manager all use kernel permissions.

const (
	grpUsers = "nasusers"
	grpAdmin = "nasadmin"
	grpSFTP  = "nassftp"
)

func ensureGroups() error {
	for _, g := range []string{grpUsers, grpAdmin, grpSFTP} {
		if _, err := user.LookupGroup(g); err != nil {
			if _, err := run("groupadd", "--system", g); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkPassword(p string) error {
	if utf8.RuneCountInString(p) < 8 {
		return errors.New("密碼至少要 8 個字元")
	}
	if len(p) > 200 {
		return errors.New("密碼太長")
	}
	return oneLine("密碼", p)
}

func setLinuxPassword(name, pass string) error {
	if _, err := runOpt(cmdOpt{Stdin: name + ":" + pass + "\n"}, "chpasswd"); err != nil {
		return err
	}
	_, err := runOpt(cmdOpt{Stdin: pass + "\n" + pass + "\n"}, "smbpasswd", "-s", "-a", name)
	return err
}

type UserReq struct {
	User
	Password string `json:"password"`
}

func linuxGroups(u User, sftp bool) string {
	g := append([]string{grpUsers}, u.Groups...)
	if u.Admin {
		g = append(g, grpAdmin)
	}
	if sftp {
		g = append(g, grpSFTP)
	}
	return strings.Join(g, ",")
}

func saveUser(r UserReq, create bool) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	if err := oneLine("說明", r.Desc+r.Email); err != nil {
		return err
	}
	for _, g := range r.Groups {
		if s.group(g) == nil {
			return fmt.Errorf("沒有群組 %s", g)
		}
	}
	old := s.user(r.Name)
	r.From, r.Gone = "", false
	for _, g := range r.Groups {
		if s.group(g).From == fromDomain && (old == nil || old.From != fromDomain) {
			return fmt.Errorf("%s 是網域的群組，只能在網域裡加入成員", g)
		}
	}
	if create {
		if !reUser.MatchString(r.Name) {
			return errors.New("帳號只能用小寫英文、數字、_ 和 -，並以英文開頭")
		}
		if err := checkPassword(r.Password); err != nil {
			return err
		}
		if old != nil {
			return errors.New("帳號已存在")
		}
		if _, err := user.Lookup(r.Name); err == nil {
			return errors.New("這個名稱是系統保留帳號，請換一個")
		}
		if _, err := user.LookupGroup(r.Name); err == nil {
			return errors.New("這個名稱已被群組使用，請換一個")
		}
		if _, err := run("useradd", "-M", "-d", bindRoot, "-s", "/usr/sbin/nologin", "-U", r.Name); err != nil {
			return err
		}
	} else {
		if old == nil {
			return errors.New("找不到帳號")
		}
		r.From, r.Gone = old.From, old.Gone
		if old.From == fromDomain {
			return saveDomainUser(s, old, r)
		}
		if r.Password != "" {
			if err := checkPassword(r.Password); err != nil {
				return err
			}
		}
		if (!r.Admin || r.Disabled) && old.Admin && !old.Disabled && admins(s) == 1 {
			return errors.New("至少要保留一個可用的管理員")
		}
	}
	undo := func(err error) error {
		if create {
			run("smbpasswd", "-x", r.Name)
			run("userdel", r.Name)
		}
		return err
	}
	if r.Password != "" {
		if err := setLinuxPassword(r.Name, r.Password); err != nil {
			return undo(err)
		}
	}
	if _, err := run("usermod", "-G", linuxGroups(r.User, s.Services.SFTP && s.mayUse(&r.User, "sftp")), r.Name); err != nil {
		return undo(err)
	}
	lock, smb := "-U", "-e"
	if r.Disabled {
		lock, smb = "-L", "-d"
	}
	run("usermod", lock, r.Name)
	run("smbpasswd", smb, r.Name)
	u := r.User
	if err := checkAccess(u.Access); err != nil {
		return undo(err)
	}
	if u.Groups == nil {
		u.Groups = []string{}
	}
	if old != nil {
		u.Hash, u.TOTP = old.Hash, old.TOTP
	} else {
		u.Hash, u.TOTP = "", ""
	}
	if r.Password != "" {
		u.Hash = hashPass(r.Password)
	}
	err := update(func(s *State) error {
		if o := s.user(u.Name); o != nil {
			u.Icons, u.Seen = o.Icons, o.Seen // only the person changes these
			*o = u
		} else {
			u.Icons, u.Seen = nil, Seen{Read: version}
			s.Users = append(s.Users, u)
		}
		return nil
	})
	if err != nil {
		return undo(err)
	}
	if r.Password != "" && !create || r.Disabled {
		dropSessions(r.Name)
	}
	if r.Disabled {
		run("smbcontrol", "smbd", "close-denied-share", "*")
	}
	resetWorkers()
	return nil
}

// saveDomainUser changes what the NAS decides about a directory account:
// rights, local groups and whether it may be used. The rest belongs to the directory.
func saveDomainUser(s State, old *User, r UserReq) error {
	if r.Password != "" {
		return errors.New("這是網域帳號，請在網域更改密碼")
	}
	if (!r.Admin || r.Disabled) && old.Admin && !old.off() && admins(s) == 1 {
		return errors.New("至少要保留一個可用的管理員")
	}
	if err := checkAccess(r.Access); err != nil {
		return err
	}
	dom := func(n string) bool { g := s.group(n); return g != nil && g.From == fromDomain }
	g := []string{}
	for _, n := range r.Groups {
		if !dom(n) {
			g = append(g, n)
		}
	}
	for _, n := range old.Groups {
		if dom(n) {
			g = append(g, n)
		}
	}
	err := update(func(s *State) error {
		u := s.user(r.Name)
		u.Admin, u.Disabled, u.Access, u.Groups = r.Admin, r.Disabled, r.Access, g
		return nil
	})
	if err != nil {
		return err
	}
	if r.Disabled {
		dropSessions(r.Name)
		run("smbcontrol", "smbd", "close-denied-share", "*")
	}
	resetWorkers()
	return nil
}

func admins(s State) int {
	n := 0
	for _, u := range s.Users {
		if u.Admin && !u.off() {
			n++
		}
	}
	return n
}

func deleteUser(name string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	u := s.user(name)
	if u == nil {
		return errors.New("找不到帳號")
	}
	if u.From == fromDomain && !u.Gone {
		return errors.New("這是網域帳號，請在網域刪除，或在這裡停用")
	}
	if u.Admin && !u.off() && admins(s) == 1 {
		return errors.New("不能刪除最後一個管理員")
	}
	for _, k := range s.S3.Keys {
		if k.User == name {
			return errors.New("請先刪除此帳號的 S3 金鑰" + s.hint("s3"))
		}
	}
	for _, f := range s.Fns {
		if f.Owner == name && f.needStore() {
			return errors.New("函式「" + f.Name + "」用這個帳號開啟檔案，請先由別的管理員重新儲存它" + s.hint("fns"))
		}
	}
	err := update(func(s *State) error {
		s.Users = slices.DeleteFunc(s.Users, func(u User) bool { return u.Name == name })
		delete(s.Desks, name)
		s.Links = slices.DeleteFunc(s.Links, func(l Link) bool { return l.User == name })
		for i := range s.Shares {
			delete(s.Shares[i].Perms, "u:"+name)
		}
		for i := range s.VMs {
			s.VMs[i].Users = slices.DeleteFunc(s.VMs[i].Users, func(u string) bool { return u == name })
		}
		return nil
	})
	if err != nil {
		return err
	}
	dropSessions(name)
	resetWorkers()
	run("smbpasswd", "-x", name)
	// Samba or SFTP may still run something for this person.
	run("pkill", "-KILL", "-U", name)
	if u.From != fromDomain {
		if _, err := run("userdel", "-f", name); err != nil {
			return err
		}
	}
	return applyShares()
}

func saveGroup(g Group, create bool) error {
	opMu.Lock()
	defer opMu.Unlock()
	if err := oneLine("說明", g.Desc); err != nil {
		return err
	}
	if err := checkAccess(g.Access); err != nil {
		return err
	}
	for _, m := range g.Manage {
		if manageNames[m] == "" {
			return errors.New("管理權限不正確")
		}
	}
	if create {
		if !reUser.MatchString(g.Name) {
			return errors.New("群組名稱只能用小寫英文、數字、_ 和 -，並以英文開頭")
		}
		if _, err := user.LookupGroup(g.Name); err == nil {
			if v := view(); v.group(g.Name) == nil {
				return errors.New("這個名稱是系統保留的，請換一個")
			}
			return errors.New("群組名稱已被使用")
		}
		if _, err := run("groupadd", g.Name); err != nil {
			return err
		}
	}
	return update(func(s *State) error {
		if o := s.group(g.Name); o != nil {
			g.From = o.From
			*o = g
		} else if create {
			s.Groups = append(s.Groups, g)
		} else {
			return errors.New("找不到群組")
		}
		return nil
	})
}

func deleteGroup(name string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	if g := s.group(name); g == nil {
		return errors.New("找不到群組")
	} else if g.From == fromDomain {
		return errors.New("這是網域的群組，不能在這裡刪除")
	}
	if _, err := run("groupdel", name); err != nil {
		return err
	}
	err := update(func(s *State) error {
		s.Groups = slices.DeleteFunc(s.Groups, func(g Group) bool { return g.Name == name })
		for i := range s.Users {
			s.Users[i].Groups = slices.DeleteFunc(s.Users[i].Groups, func(g string) bool { return g == name })
		}
		for i := range s.Shares {
			delete(s.Shares[i].Perms, "g:"+name)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return applyShares()
}
