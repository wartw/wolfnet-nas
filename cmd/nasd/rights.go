package main

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
)

// Services that can be allowed or denied for each account and group.
var useNames = map[string]string{"smb": "SMB", "files": "網頁檔案管理", "webdav": "WebDAV", "ftp": "FTP", "sftp": "SFTP"}

// Parts of the administration that a group can be given. Docker, tasks and
// storage are left out on purpose: whoever may start a container or a script
// has root rights and so is an administrator in any case.
var manageNames = map[string]string{"users": "管理一般使用者", "shares": "管理共享資料夾", "monitor": "查看系統監控與記錄"}

// mayUse decides about one service. A rule on the account wins. Of the groups
// a refusal wins over a permission. Then comes the rule for everyone.
func (s *State) mayUse(u *User, what string) bool {
	if u.Admin {
		return true
	}
	if r := u.Access[what]; r != "" {
		return r == "allow"
	}
	allow := false
	for _, n := range u.Groups {
		if g := s.group(n); g != nil {
			switch g.Access[what] {
			case "deny":
				return false
			case "allow":
				allow = true
			}
		}
	}
	return allow || s.Everyone[what] != "deny"
}

// mayManage tells whether a group gives this person a part of the administration.
func (s *State) mayManage(u *User, area string) bool {
	if u.Admin {
		return true
	}
	return slices.ContainsFunc(u.Groups, func(n string) bool {
		g := s.group(n)
		return g != nil && slices.Contains(g.Manage, area)
	})
}

// managed lists the parts for the web page.
func (s *State) managed(u *User) []string {
	l := []string{}
	for _, a := range []string{"users", "shares", "monitor"} {
		if !u.Admin && s.mayManage(u, a) {
			l = append(l, a)
		}
	}
	return l
}

// areasOf tells which parts of the administration may use an address. An
// address that is not named here is for administrators only.
func areasOf(method, path string) []string {
	first, rest, _ := strings.Cut(strings.TrimPrefix(path, "/api/"), "/")
	if method == "GET" && rest == "" {
		switch first {
		case "users", "groups", "volumes":
			return []string{"users", "shares", "monitor"}
		case "shares":
			return []string{"shares"}
		case "events", "disks":
			return []string{"monitor"}
		}
	}
	switch {
	case first == "users" && method != "GET":
		return []string{"users"}
	// Locks, going back to a snapshot and the log of who read what stay with
	// the administrators.
	case first == "shares" && (method == "POST" && rest == "" || method == "DELETE" && !strings.Contains(rest, "/")):
		return []string{"shares"}
	}
	return nil
}

// allowed is the rule for every address that needs rights.
func (s *State) allowed(u *User, method, path string) bool {
	return u.Admin || slices.ContainsFunc(areasOf(method, path), func(a string) bool { return s.mayManage(u, a) })
}

func checkAccess(m map[string]string) error {
	for k, v := range m {
		if useNames[k] == "" || v != "allow" && v != "deny" {
			return errors.New("服務權限不正確")
		}
	}
	return nil
}

// limitUser keeps somebody who only manages accounts from gaining more rights
// than they have: no administrators, and no groups that give administration.
func limitUser(by *User, q *UserReq) error {
	if by.Admin {
		return nil
	}
	s := view()
	old := s.user(q.Name)
	if q.Admin || old != nil && old.Admin {
		return errors.New("只有管理員能變更管理員帳號")
	}
	if old != nil && old.Name == by.Name {
		return errors.New("不能變更自己的權限，請到「我的帳號」修改密碼")
	}
	had := []string{}
	if old != nil {
		had = old.Groups
		if len(s.managed(old)) > 0 {
			return errors.New("這個帳號有管理權限，只有管理員能變更")
		}
	}
	for _, n := range q.Groups {
		if g := s.group(n); g != nil && len(g.Manage) > 0 && !slices.Contains(had, n) {
			return fmt.Errorf("群組 %s 有管理權限，只有管理員能把人加進去", n)
		}
	}
	return nil
}

type GroupReq struct {
	Group
	Create  bool      `json:"create"`
	Members *[]string `json:"members"`
}

// setMembers writes the member list from the group's side.
func setMembers(name string, members []string) error {
	s := view()
	if g := s.group(name); g != nil && g.From == fromDomain {
		return nil // the directory decides
	}
	for _, m := range members {
		if s.user(m) == nil {
			return fmt.Errorf("沒有帳號 %s", m)
		}
	}
	return update(func(s *State) error {
		for i := range s.Users {
			u := &s.Users[i]
			u.Groups = slices.DeleteFunc(u.Groups, func(g string) bool { return g == name })
			if slices.Contains(members, u.Name) {
				u.Groups = append(u.Groups, name)
			}
		}
		return nil
	})
}

// renameUser gives an account another name. Files keep their owner, because
// the kernel stores numbers. Passwords stay as they are.
func renameUser(from, to string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	if u := s.user(from); u == nil {
		return errors.New("找不到帳號")
	} else if u.From == fromDomain {
		return errors.New("這是網域帳號，請在網域改名")
	}
	if from == to {
		return errors.New("新的名稱和原來一樣")
	}
	if err := unusedName(to); err != nil {
		return err
	}
	// Samba finds a password by name. Its export line carries the hash.
	smb, err := run("pdbedit", "-L", "-w", "-u", from)
	if err != nil {
		return err
	}
	line := ""
	for _, l := range strings.Split(smb, "\n") {
		if strings.HasPrefix(l, from+":") {
			line = strings.TrimPrefix(l, from) + "\n"
		}
	}
	if line == "" {
		return errors.New("讀不到這個帳號的 SMB 密碼，沒有改名")
	}
	put := func(name string) error {
		tmp := filepath.Join(stateDir, ".smb-"+randHex(6))
		if err := os.WriteFile(tmp, []byte(name+line), 0o600); err != nil {
			return err
		}
		defer os.Remove(tmp)
		if _, err := run("pdbedit", "-i", "smbpasswd:"+tmp); err != nil {
			return err
		}
		_, err := run("pdbedit", "-L", "-u", name)
		return err
	}
	resetWorkers()
	run("pkill", "-KILL", "-U", from)
	// Samba numbers its accounts after the Linux ones, so the old entry has to
	// go first: two with the same number are refused. That needs the old name.
	if _, err := run("smbpasswd", "-x", from); err != nil {
		return err
	}
	if _, err := run("usermod", "-l", to, from); err != nil {
		put(from)
		return err
	}
	undo := func(err error) error {
		run("groupmod", "-n", from, to)
		run("usermod", "-l", from, to)
		put(from)
		return err
	}
	if _, err := run("groupmod", "-n", to, from); err != nil {
		return undo(err)
	}
	if err := put(to); err != nil {
		return undo(err)
	}
	if err := update(func(s *State) error { s.renameUser(from, to); return nil }); err != nil {
		run("smbpasswd", "-x", to)
		return undo(err)
	}
	dropSessions(from, "")
	resetWorkers()
	return applyServices()
}

func unusedName(n string) error {
	if !reUser.MatchString(n) {
		return errors.New("帳號只能用小寫英文、數字、_ 和 -，並以英文開頭")
	}
	if _, err := user.Lookup(n); err == nil {
		return errors.New("這個名稱已經有人使用，或是系統保留帳號")
	}
	if _, err := user.LookupGroup(n); err == nil {
		return errors.New("這個名稱已被群組使用，請換一個")
	}
	return nil
}

// renameUser changes every place in the settings that names the account.
func (s *State) renameUser(from, to string) {
	if u := s.user(from); u != nil {
		u.Name = to
	}
	for i := range s.Shares {
		h := &s.Shares[i]
		if p, ok := h.Perms["u:"+from]; ok {
			delete(h.Perms, "u:"+from)
			h.Perms["u:"+to] = p
		}
		for j := range h.NFS {
			if h.NFS[j].MapUser == from {
				h.NFS[j].MapUser = to
			}
		}
	}
	for i := range s.S3.Keys {
		if s.S3.Keys[i].User == from {
			s.S3.Keys[i].User = to
		}
	}
	for i := range s.Shares {
		renameIn(s.Shares[i].Lock.Readers, "u:"+from, "u:"+to)
	}
	for i := range s.Links {
		if s.Links[i].User == from {
			s.Links[i].User = to
		}
	}
	for i := range s.VMs {
		renameIn(s.VMs[i].Users, from, to)
	}
	if t, ok := s.Guard.Blocked[from]; ok {
		delete(s.Guard.Blocked, from)
		s.Guard.Blocked[to] = t
	}
}

func renameIn(l []string, from, to string) {
	for i := range l {
		if l[i] == from {
			l[i] = to
		}
	}
}

// renameGroup is the same for a group.
func renameGroup(from, to string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	if g := s.group(from); g == nil {
		return errors.New("找不到群組")
	} else if g.From == fromDomain {
		return errors.New("這是網域的群組，請在網域改名")
	}
	if err := unusedName(to); err != nil {
		return err
	}
	if _, err := run("groupmod", "-n", to, from); err != nil {
		return err
	}
	err := update(func(s *State) error {
		s.group(from).Name = to
		for i := range s.Users {
			for j, g := range s.Users[i].Groups {
				if g == from {
					s.Users[i].Groups[j] = to
				}
			}
		}
		for i := range s.Shares {
			if p, ok := s.Shares[i].Perms["g:"+from]; ok {
				delete(s.Shares[i].Perms, "g:"+from)
				s.Shares[i].Perms["g:"+to] = p
			}
			renameIn(s.Shares[i].Lock.Readers, "g:"+from, "g:"+to)
		}
		return nil
	})
	if err != nil {
		run("groupmod", "-n", from, to)
		return err
	}
	return applyServices()
}
