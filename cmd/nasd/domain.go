package main

import (
	"bufio"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/user"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-ldap/ldap/v3"
)

// Accounts from a directory. The NAS joins an Active Directory with winbind, or
// asks an LDAP server through SSSD. In both cases Linux itself knows the people
// and groups, so that all file rights keep working in the kernel. nasd keeps a
// copy of the list in its settings and refreshes it.

type Domain struct {
	Kind   string    `json:"kind"`   // "", ad, ldap
	Realm  string    `json:"realm"`  // example.com
	Short  string    `json:"short"`  // EXAMPLE
	DNS    string    `json:"dns"`    // address of a domain controller
	URI    string    `json:"uri"`    // ldap://…, ldaps://…
	Base   string    `json:"base"`   // dc=example,dc=com
	BindDN string    `json:"bindDN"` // empty: anonymous
	BindPW string    `json:"bindPW,omitempty"`
	CA     string    `json:"ca"` // PEM
	Group  string    `json:"group"`
	Synced time.Time `json:"synced"`
	Error  string    `json:"error"`
	Skip   []string  `json:"skipped"`
}

const fromDomain = "domain"

var (
	reDomUser  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	reDomGroup = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N} ._-]{0,63}$`)
	reShort    = regexp.MustCompile(`^[A-Z0-9][A-Z0-9-]{0,14}$`)
	reBase     = regexp.MustCompile(`^[A-Za-z]+=[^\r\n]+$`)
)

const domainMax = 2000

// ---- lookups that also see directory accounts ----
// nasd is linked statically, and Go's own code then only reads /etc/passwd.

func findUser(name string) (*user.User, error) {
	if u, err := user.Lookup(name); err == nil {
		return u, nil
	}
	out, err := run("getent", "passwd", "--", name)
	f := strings.Split(strings.TrimSpace(out), ":")
	if err != nil || len(f) < 7 {
		return nil, errors.New("找不到系統帳號 " + name)
	}
	return &user.User{Username: f[0], Uid: f[2], Gid: f[3], HomeDir: f[5]}, nil
}

func findGroup(name string) (*user.Group, error) {
	if g, err := user.LookupGroup(name); err == nil {
		return g, nil
	}
	out, err := run("getent", "group", "--", name)
	f := strings.Split(strings.TrimSpace(out), ":")
	if err != nil || len(f) < 3 {
		return nil, errors.New("找不到系統群組 " + name)
	}
	return &user.Group{Name: f[0], Gid: f[2]}, nil
}

// ---- LDAP ----

func (d Domain) dial() (*ldap.Conn, error) {
	c := &tls.Config{MinVersion: tls.VersionTLS12}
	if u, err := url.Parse(d.URI); err == nil {
		c.ServerName = u.Hostname()
	}
	if d.CA != "" {
		c.RootCAs = x509.NewCertPool()
		if !c.RootCAs.AppendCertsFromPEM([]byte(d.CA)) {
			return nil, errors.New("CA 憑證不正確")
		}
	}
	l, err := ldap.DialURL(d.URI, ldap.DialWithTLSConfig(c))
	if err != nil {
		return nil, err
	}
	l.SetTimeout(20 * time.Second)
	if strings.HasPrefix(d.URI, "ldap://") {
		if err := l.StartTLS(c); err != nil {
			l.Close()
			return nil, fmt.Errorf("伺服器不支援加密連線（StartTLS），密碼會外洩，所以不連線：%w", err)
		}
	}
	return l, nil
}

func (d Domain) bound() (*ldap.Conn, error) {
	l, err := d.dial()
	if err != nil {
		return nil, err
	}
	if d.BindDN != "" {
		if err := l.Bind(d.BindDN, d.BindPW); err != nil {
			l.Close()
			return nil, errors.New("查詢帳號的 DN 或密碼不正確")
		}
	}
	return l, nil
}

func (d Domain) ldapLogin(name, pass string) bool {
	if pass == "" { // LDAP takes an empty password as a guest and says yes
		return false
	}
	l, err := d.bound()
	if err != nil {
		return false
	}
	defer l.Close()
	r, err := l.Search(ldap.NewSearchRequest(d.Base, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 20, false, "(&(objectClass=posixAccount)(uid="+ldap.EscapeFilter(name)+"))", []string{"dn"}, nil))
	return err == nil && len(r.Entries) == 1 && l.Bind(r.Entries[0].DN, pass) == nil
}

type domPerson struct {
	Name, Desc, Mail string
	Groups           []string
}

func (d Domain) ldapPeople() (p []domPerson, g []string, err error) {
	l, err := d.bound()
	if err != nil {
		return nil, nil, err
	}
	defer l.Close()
	find := func(f string, a ...string) (*ldap.SearchResult, error) {
		return l.SearchWithPaging(ldap.NewSearchRequest(d.Base, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 0, 60, false, f, a, nil), 500)
	}
	r, err := find("(objectClass=posixAccount)", "uid", "cn", "mail", "gidNumber")
	if err != nil {
		return nil, nil, err
	}
	gr, err := find("(objectClass=posixGroup)", "cn", "gidNumber", "memberUid", "member")
	if err != nil {
		return nil, nil, err
	}
	of := map[string][]string{}
	for _, e := range gr.Entries {
		n := e.GetAttributeValue("cn")
		g = append(g, n)
		for _, m := range e.GetAttributeValues("memberUid") {
			of["u:"+m] = append(of["u:"+m], n)
		}
		for _, m := range e.GetAttributeValues("member") {
			of["d:"+strings.ToLower(m)] = append(of["d:"+strings.ToLower(m)], n)
		}
		k := "g:" + e.GetAttributeValue("gidNumber")
		of[k] = append(of[k], n)
	}
	for _, e := range r.Entries {
		u := e.GetAttributeValue("uid")
		x := append(append(append([]string{}, of["u:"+u]...), of["d:"+strings.ToLower(e.DN)]...), of["g:"+e.GetAttributeValue("gidNumber")]...)
		slices.Sort(x)
		p = append(p, domPerson{u, e.GetAttributeValue("cn"), e.GetAttributeValue("mail"), slices.Compact(x)})
	}
	return p, g, nil
}

var ldapSeen sync.Map

// ldapSMB sets the password for network folders. Windows never sends the real
// password to a file server, and an LDAP server does not have what Samba needs
// instead. So it is taken over when somebody signs in to the web page.
func ldapSMB(name, pass string) {
	h := sha256.Sum256([]byte(name + "\x00" + pass))
	if v, ok := ldapSeen.Load(name); ok && v == h {
		return
	}
	if _, err := runOpt(cmdOpt{Stdin: pass + "\n" + pass + "\n"}, "smbpasswd", "-s", "-a", name); err != nil {
		event("warn", name+" 的網路資料夾密碼沒有設定成功："+err.Error())
		return
	}
	run("smbpasswd", "-e", name)
	ldapSeen.Store(name, h)
}

// ---- Active Directory ----

func (d Domain) adLogin(name, pass string) bool {
	if pass == "" || strings.ContainsAny(name+pass, "\r\n") {
		return false
	}
	// The password goes through standard input, so that no process list shows it.
	out, err := runOpt(cmdOpt{Stdin: "Username:: " + b64(name) + "\nPassword:: " + b64(pass) + "\nNT-Domain:: " + b64(d.Short) + "\n.\n", Timeout: 30 * time.Second}, "ntlm_auth", "--helper-protocol=ntlm-server-1")
	return err == nil && strings.Contains(out, "Authenticated: Yes")
}

func (d Domain) adPeople() (p []domPerson, g []string, err error) {
	// Kerberos with the machine's own account; nothing has to be stored.
	search := func(f string, a ...string) ([]map[string][]string, error) {
		out, err := runOpt(cmdOpt{Timeout: 3 * time.Minute}, "net", append([]string{"ads", "search", "-P", f}, a...)...)
		if err != nil {
			return nil, err
		}
		var l []map[string][]string
		m := map[string][]string{}
		s := bufio.NewScanner(strings.NewReader(out + "\n\n"))
		s.Buffer(nil, 1<<20)
		for s.Scan() {
			t := s.Text()
			if strings.TrimSpace(t) == "" {
				if len(m) > 0 {
					l = append(l, m)
					m = map[string][]string{}
				}
			} else if k, v, ok := strings.Cut(t, ": "); ok {
				m[k] = append(m[k], v)
			}
		}
		return l, nil
	}
	groups, err := search("(&(objectCategory=group)(groupType:1.2.840.113556.1.4.803:=2147483648))", "sAMAccountName", "distinguishedName", "member")
	if err != nil {
		return nil, nil, err
	}
	// Groups inside groups count, as they do for the kernel.
	name, in := map[string]string{}, map[string][]string{}
	for _, x := range groups {
		if len(x["sAMAccountName"]) == 0 || len(x["distinguishedName"]) == 0 {
			continue
		}
		dn := x["distinguishedName"][0]
		name[dn] = strings.ToLower(x["sAMAccountName"][0])
		g = append(g, name[dn])
		for _, m := range x["member"] {
			in[m] = append(in[m], dn)
		}
	}
	users, err := search("(&(objectCategory=person)(objectClass=user)(!(userAccountControl:1.2.840.113556.1.4.803:=2)))", "sAMAccountName", "distinguishedName", "displayName", "mail")
	if err != nil {
		return nil, nil, err
	}
	for _, x := range users {
		if len(x["sAMAccountName"]) == 0 || len(x["distinguishedName"]) == 0 {
			continue
		}
		seen := map[string]bool{}
		todo := []string{x["distinguishedName"][0]}
		q := domPerson{Name: strings.ToLower(x["sAMAccountName"][0]), Desc: strings.Join(x["displayName"], " "), Mail: strings.Join(x["mail"], " ")}
		for len(todo) > 0 {
			k := todo[0]
			todo = todo[1:]
			for _, dn := range in[k] {
				if !seen[dn] {
					seen[dn] = true
					todo = append(todo, dn)
					q.Groups = append(q.Groups, name[dn])
				}
			}
		}
		slices.Sort(q.Groups)
		p = append(p, q)
	}
	return p, g, nil
}

// ---- the copy in the settings ----

func (d Domain) people() ([]domPerson, []string, error) {
	if d.Kind == "ad" {
		return d.adPeople()
	}
	return d.ldapPeople()
}

// syncDomain refreshes the list of directory accounts. What an administrator
// set for one of them on the NAS stays.
func syncDomain() error {
	d := view().Domain
	if d.Kind == "" {
		return errors.New("還沒有加入網域")
	}
	p, g, err := d.people()
	if err != nil {
		update(func(s *State) error { s.Domain.Error = err.Error(); return nil })
		return err
	}
	opMu.Lock()
	defer opMu.Unlock()
	if d.Group != "" {
		p = slices.DeleteFunc(p, func(x domPerson) bool { return !slices.Contains(x.Groups, d.Group) })
	}
	msg := ""
	if len(p) > domainMax {
		msg = fmt.Sprintf("網域有 %d 個帳號，只加入前 %d 個。請指定一個群組來限制範圍", len(p), domainMax)
		p = p[:domainMax]
	}
	if len(p) == 0 {
		err := errors.New("網域沒有回傳任何帳號，保留原本的名單")
		update(func(s *State) error { s.Domain.Error = err.Error(); return nil })
		return err
	}
	s := view()
	var skip []string
	used := map[string]bool{}
	for _, x := range p {
		for _, n := range x.Groups {
			used[n] = true
		}
	}
	okG := map[string]bool{}
	slices.Sort(g)
	for _, n := range slices.Compact(g) {
		o := s.group(n)
		if !used[n] {
			continue
		}
		if !reDomGroup.MatchString(n) || o != nil && o.From != fromDomain {
			skip = append(skip, "群組 "+n)
			continue
		}
		if _, err := findGroup(n); err != nil {
			skip = append(skip, "群組 "+n)
			continue
		}
		okG[n] = true
	}
	okU := map[string]domPerson{}
	for _, x := range p {
		o := s.user(x.Name)
		if !reDomUser.MatchString(x.Name) || o != nil && o.From != fromDomain {
			skip = append(skip, x.Name)
			continue
		}
		// An account that the NAS or Ubuntu has itself wins over the directory.
		if _, err := user.Lookup(x.Name); err == nil {
			skip = append(skip, x.Name)
			continue
		}
		if u, err := findUser(x.Name); err != nil {
			skip = append(skip, x.Name)
			continue
		} else if n, _ := strconv.Atoi(u.Uid); n < 1000 {
			skip = append(skip, x.Name)
			continue
		}
		x.Groups = slices.DeleteFunc(x.Groups, func(n string) bool { return !okG[n] })
		okU[x.Name] = x
	}
	err = update(func(s *State) error {
		s.Domain.Synced, s.Domain.Error, s.Domain.Skip = time.Now(), msg, skip
		s.Groups = slices.DeleteFunc(s.Groups, func(g Group) bool { return g.From == fromDomain && !okG[g.Name] && !s.groupUsed(g.Name) })
		for n := range okG {
			if s.group(n) == nil {
				s.Groups = append(s.Groups, Group{Name: n, From: fromDomain})
			}
		}
		for i := range s.Users {
			u := &s.Users[i]
			if u.From != fromDomain {
				continue
			}
			x, ok := okU[u.Name]
			u.Gone = !ok
			if ok {
				// Local groups that were given on the NAS stay.
				own := slices.DeleteFunc(slices.Clone(u.Groups), func(n string) bool { g := s.group(n); return g == nil || g.From == fromDomain })
				u.Desc, u.Email, u.Groups = x.Desc, x.Mail, append(own, x.Groups...)
				delete(okU, u.Name)
			}
		}
		for _, x := range okU {
			s.Users = append(s.Users, User{Name: x.Name, Desc: x.Desc, Email: x.Mail, Groups: append([]string{}, x.Groups...), From: fromDomain})
		}
		slices.SortStableFunc(s.Users, func(a, b User) int {
			if a.From != b.From {
				return strings.Compare(a.From, b.From)
			}
			if a.From == "" {
				return 0
			}
			return strings.Compare(a.Name, b.Name)
		})
		return nil
	})
	if err != nil {
		return err
	}
	resetWorkers()
	return applyServices()
}

func (s *State) groupUsed(n string) bool {
	return slices.ContainsFunc(s.Shares, func(h Share) bool { return h.Perms["g:"+n] != "" || slices.Contains(h.Lock.Readers, "g:"+n) })
}

// domainMembers puts directory accounts into the local groups that nasd uses.
// usermod only knows local accounts, so the lines are written with gpasswd.
func domainMembers(s State) error {
	want := map[string][]string{grpUsers: {}, grpAdmin: {}, grpSFTP: {}}
	for _, g := range s.Groups {
		if g.From == "" {
			want[g.Name] = []string{}
		}
	}
	any := false
	for _, u := range s.Users {
		for _, g := range strings.Split(linuxGroups(u, s.Services.SFTP && s.mayUse(&u, "sftp")), ",") {
			if x := s.group(g); x != nil && x.From == fromDomain {
				continue
			}
			if u.From == fromDomain && u.off() {
				continue
			}
			want[g] = append(want[g], u.Name)
		}
		any = any || u.From == fromDomain
	}
	if !any {
		return nil
	}
	for g, l := range want {
		if _, err := run("gpasswd", "-M", strings.Join(l, ","), g); err != nil {
			return err
		}
	}
	return nil
}

func domainLoop() {
	for {
		time.Sleep(15 * time.Minute)
		if view().Domain.Kind == "" {
			continue
		}
		if err := syncDomain(); err != nil {
			alert("domain", "x", "warn", "網域帳號同步失敗："+err.Error())
		} else {
			wasAlerted("domain")
		}
	}
}

// ---- joining and leaving ----

func pam(name, module string) {
	// pam-auth-update knows how to put modules into Ubuntu's own files.
	run("pam-auth-update", "--package", "--"+name, module)
}

func nss(module string, on bool) error {
	b, err := os.ReadFile("/etc/nsswitch.conf")
	if err != nil {
		return err
	}
	out := ""
	for _, l := range strings.SplitAfter(string(b), "\n") {
		if strings.HasPrefix(l, "passwd:") || strings.HasPrefix(l, "group:") {
			f := slices.DeleteFunc(strings.Fields(l), func(x string) bool { return x == module })
			if on {
				f = slices.Insert(f, 2, module)
			}
			l = strings.Join(f, " ") + "\n"
		}
		out += l
	}
	return writeFile("/etc/nsswitch.conf", out, 0o644)
}

func resolver(dns, realm string) error {
	p := "/etc/systemd/resolved.conf.d/nas-domain.conf"
	if dns == "" {
		os.Remove(p)
	} else {
		os.MkdirAll("/etc/systemd/resolved.conf.d", 0o755)
		if err := writeFile(p, "# Written by nasd\n[Resolve]\nDNS="+dns+"\nDomains=~"+realm+"\n", 0o644); err != nil {
			return err
		}
	}
	if err := stubResolver("/etc/resolv.conf", dns != ""); err != nil {
		return err
	}
	_, err := run("systemctl", "restart", "systemd-resolved")
	return err
}

// stubResolver makes programs that read resolv.conf themselves, such as
// Samba, ask systemd-resolved. Ubuntu does so by default, but a file that
// someone wrote by hand would hide the name server of the domain.
func stubResolver(p string, on bool) error {
	const stub = "../run/systemd/resolve/stub-resolv.conf"
	keep := p + ".before-domain"
	l, _ := os.Readlink(p)
	if !on {
		if _, err := os.Lstat(keep); err == nil {
			return os.Rename(keep, p)
		}
		return nil
	}
	if strings.HasSuffix(l, "/systemd/resolve/stub-resolv.conf") {
		return nil
	}
	if err := os.Rename(p, keep); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Symlink(stub, p)
}

// smbDomain is the part of smb.conf for a member of a domain.
func smbDomain(d Domain) string {
	if d.Kind != "ad" {
		return ""
	}
	return fmt.Sprintf(`	security = ads
	realm = %s
	idmap config * : backend = tdb
	idmap config * : range = 100000-199999
	idmap config %s : backend = rid
	idmap config %s : range = 1000000-99999999
	winbind use default domain = yes
	winbind refresh tickets = yes
	winbind offline logon = yes
	kerberos method = secrets and keytab
	template shell = /usr/sbin/nologin
	template homedir = %s
`, strings.ToUpper(d.Realm), d.Short, d.Short, bindRoot)
}

type JoinReq struct {
	Domain
	User string `json:"user"`
	Pass string `json:"pass"`
}

func joinDomain(log func(string), q JoinReq) error {
	d := q.Domain
	d.Skip, d.Error, d.Synced = nil, "", time.Time{}
	d.Realm, d.Short, d.Group = strings.ToLower(strings.TrimSpace(d.Realm)), strings.ToUpper(strings.TrimSpace(d.Short)), strings.TrimSpace(d.Group)
	if view().Domain.Kind != "" {
		return errors.New("已經加入網域，請先離開")
	}
	if oneLine("網域設定", d.Realm+d.URI+d.Base+d.BindDN+d.BindPW+d.Group+q.User+q.Pass) != nil {
		return errors.New("網域設定有不能用的字元")
	}
	old := view().Services.Workgroup
	undo := func(err error) error {
		log("還原設定\n")
		if e := leaveSystem(d); e != nil {
			log(e.Error() + "\n")
		}
		update(func(s *State) error { s.Domain, s.Services.Workgroup = Domain{}, old; return nil })
		applyServices()
		return err
	}
	pkgs := []string{"winbind", "libnss-winbind", "libpam-winbind", "krb5-user"}
	switch d.Kind {
	case "ad":
		if !reFQDN.MatchString(d.Realm) {
			return errors.New("網域名稱要像 example.com")
		}
		if d.Short == "" {
			d.Short = strings.ToUpper(strings.Split(d.Realm, ".")[0])
		}
		if !reShort.MatchString(d.Short) {
			return errors.New("NetBIOS 名稱不正確")
		}
		if d.DNS != "" && !reServer.MatchString(d.DNS) {
			return errors.New("DNS 伺服器要填網域控制站的 IP")
		}
		if q.User == "" || q.Pass == "" || strings.Contains(q.User, "%") {
			return errors.New("請填有權限加入網域的帳號和密碼")
		}
		d.URI, d.Base, d.BindDN, d.BindPW, d.CA = "", "", "", "", ""
	case "ldap":
		u, err := url.Parse(d.URI)
		if err != nil || u.Scheme != "ldap" && u.Scheme != "ldaps" || u.Host == "" {
			return errors.New("伺服器要像 ldaps://ldap.example.com")
		}
		if !reBase.MatchString(d.Base) {
			return errors.New("Base DN 要像 dc=example,dc=com")
		}
		d.Realm, d.Short, d.DNS = "", "", ""
		p, _, err := d.ldapPeople() // before anything is installed
		if err != nil {
			return err
		}
		if len(p) == 0 {
			return errors.New("連得上，但在這個 Base DN 找不到帳號（posixAccount）")
		}
		log(fmt.Sprintf("找到 %d 個帳號\n", len(p)))
		pkgs = []string{"sssd-ldap", "libnss-sss", "libpam-sss"}
	default:
		return errors.New("網域類型不正確")
	}
	aptHeal(log)
	log("安裝需要的套件\n")
	if _, err := runOpt(cmdOpt{Timeout: 20 * time.Minute, Log: log, Env: []string{"DEBIAN_FRONTEND=noninteractive", "NEEDRESTART_MODE=l"}}, "apt-get", append([]string{"-o", "DPkg::Lock::Timeout=600", "install", "-y", "-q", "--no-install-recommends"}, pkgs...)...); err != nil {
		return err
	}
	opMu.Lock()
	err := func() error {
		if d.Kind == "ldap" {
			return setupLDAP(d)
		}
		return setupAD(log, d, q)
	}()
	if err == nil {
		err = update(func(s *State) error {
			s.Domain = d
			if d.Kind == "ad" {
				s.Services.Workgroup = d.Short
			}
			return nil
		})
	}
	if err != nil {
		err = undo(err)
		opMu.Unlock()
		return err
	}
	opMu.Unlock()
	log("讀取帳號和群組\n")
	for i := 0; ; i++ {
		if err = syncDomain(); err == nil {
			break
		}
		if i == 6 {
			opMu.Lock()
			defer opMu.Unlock()
			return undo(err)
		}
		time.Sleep(5 * time.Second)
	}
	s := view()
	n := 0
	for _, u := range s.Users {
		if u.From == fromDomain {
			n++
		}
	}
	log(fmt.Sprintf("完成，加入 %d 個帳號\n", n))
	event("info", fmt.Sprintf("已加入網域 %s，有 %d 個帳號", d.name(), n))
	return nil
}

func (d Domain) name() string {
	if d.Kind == "ad" {
		return d.Realm
	}
	return d.URI
}

func setupAD(log func(string), d Domain, q JoinReq) error {
	if err := resolver(d.DNS, d.Realm); err != nil {
		return err
	}
	up := strings.ToUpper(d.Realm)
	if err := writeFile("/etc/krb5.conf", "# Written by nasd\n[libdefaults]\n\tdefault_realm = "+up+"\n\tdns_lookup_realm = false\n\tdns_lookup_kdc = true\n\trdns = false\n", 0o644); err != nil {
		return err
	}
	s := view()
	s.Domain, s.Services.Workgroup = d, d.Short
	if err := writeFile("/etc/samba/smb.conf", smbConf(s, nil), 0o644); err != nil {
		return err
	}
	if _, err := runOpt(cmdOpt{Stdin: q.Pass + "\n", Timeout: 2 * time.Minute, Log: log}, "net", "ads", "join", "-U", q.User); err != nil {
		t := err.Error()
		switch {
		case strings.Contains(t, "NT_STATUS_LOGON_FAILURE") || strings.Contains(t, "attempted logon is invalid") || strings.Contains(t, "Preauthentication failed"):
			return errors.New("加入網域的帳號或密碼不正確")
		case strings.Contains(t, "Clock skew"):
			return errors.New("NAS 和網域控制站的時間相差太多，請先到「設定」的「時間」校正")
		case strings.Contains(t, "failed to find DC") || strings.Contains(t, "NT_STATUS_NO_LOGON_SERVERS"):
			return errors.New("找不到網域控制站，請在 DNS 伺服器填它的 IP")
		}
		return err
	}
	if err := nss("winbind", true); err != nil {
		return err
	}
	pam("enable", "winbind")
	return steps(log, []string{"systemctl", "enable", "winbind"}, []string{"systemctl", "restart", "winbind"}, []string{"systemctl", "restart", "smbd"})
}

func setupLDAP(d Domain) error {
	ca := "/etc/sssd/nas-ca.pem"
	os.MkdirAll("/etc/sssd", 0o711)
	c := "# Written by nasd\n[sssd]\nservices = nss, pam\ndomains = nas\n\n[domain/nas]\nid_provider = ldap\nauth_provider = ldap\naccess_provider = permit\nldap_uri = " + d.URI + "\nldap_search_base = " + d.Base + "\ncache_credentials = true\nldap_tls_reqcert = demand\noverride_shell = /usr/sbin/nologin\noverride_homedir = " + bindRoot + "\nmin_id = 1000\n"
	if strings.HasPrefix(d.URI, "ldap://") {
		c += "ldap_id_use_start_tls = true\n"
	}
	if d.BindDN != "" {
		c += "ldap_default_bind_dn = " + d.BindDN + "\nldap_default_authtok = " + d.BindPW + "\n"
	}
	if d.CA != "" {
		if err := writeFile(ca, d.CA, 0o644); err != nil {
			return err
		}
		c += "ldap_tls_cacert = " + ca + "\n"
	}
	if err := writeFile("/etc/sssd/sssd.conf", c, 0o600); err != nil {
		return err
	}
	// SSSD of 26.04 runs as its own user and wants to own the file. In 24.04
	// the user exists too, but the service runs as root.
	as, _ := run("systemctl", "show", "sssd", "-p", "User", "--value")
	if u, err := user.Lookup("sssd"); err == nil && strings.TrimSpace(as) == "sssd" {
		run("chown", u.Uid+":"+u.Gid, "/etc/sssd/sssd.conf")
	}
	if err := nss("sss", true); err != nil {
		return err
	}
	pam("enable", "sss")
	return steps(func(string) {}, []string{"systemctl", "enable", "sssd"}, []string{"systemctl", "restart", "sssd"})
}

func leaveSystem(d Domain) error {
	if d.Kind == "ldap" {
		pam("disable", "sss")
		nss("sss", false)
		run("systemctl", "disable", "--now", "sssd")
		os.Remove("/etc/sssd/sssd.conf")
		return nil
	}
	pam("disable", "winbind")
	nss("winbind", false)
	run("systemctl", "disable", "--now", "winbind")
	return resolver("", "")
}

func leaveDomain(u, pass string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	d := s.Domain
	if d.Kind == "" {
		return errors.New("沒有加入網域")
	}
	if !slices.ContainsFunc(s.Users, func(u User) bool { return u.Admin && !u.Disabled && u.From == "" }) {
		return errors.New("請先建立一個不屬於網域的管理員，否則離開後沒有人能登入")
	}
	if d.Kind == "ad" && u != "" {
		if _, err := runOpt(cmdOpt{Stdin: pass + "\n", Timeout: time.Minute}, "net", "ads", "leave", "-U", u); err != nil {
			return errors.New("網域控制站沒有刪除這台 NAS 的帳號。請檢查帳號密碼，或把帳號留空只在 NAS 上離開")
		}
	}
	var gone []string
	err := update(func(s *State) error {
		for _, u := range s.Users {
			if u.From == fromDomain {
				gone = append(gone, u.Name)
			}
		}
		drop := func(m map[string]string) {
			for k := range m {
				n := k[2:]
				if u := s.user(n); k[0] == 'u' && u != nil && u.From == fromDomain {
					delete(m, k)
				}
				if g := s.group(n); k[0] == 'g' && g != nil && g.From == fromDomain {
					delete(m, k)
				}
			}
		}
		for i := range s.Shares {
			drop(s.Shares[i].Perms)
		}
		s.Links = slices.DeleteFunc(s.Links, func(l Link) bool { return slices.Contains(gone, l.User) })
		s.S3.Keys = slices.DeleteFunc(s.S3.Keys, func(k S3Key) bool { return slices.Contains(gone, k.User) })
		s.Users = slices.DeleteFunc(s.Users, func(u User) bool { return u.From == fromDomain })
		s.Groups = slices.DeleteFunc(s.Groups, func(g Group) bool { return g.From == fromDomain })
		for i := range s.Users {
			s.Users[i].Groups = slices.DeleteFunc(s.Users[i].Groups, func(n string) bool { return s.group(n) == nil })
		}
		s.Domain = Domain{}
		if d.Kind == "ad" {
			s.Services.Workgroup = "WORKGROUP"
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, n := range gone {
		dropSessions(n, "")
		run("smbpasswd", "-x", n)
	}
	s = view()
	for _, g := range append([]Group{{Name: grpUsers}, {Name: grpAdmin}, {Name: grpSFTP}}, s.Groups...) {
		l := []string{}
		for _, u := range s.Users {
			if slices.Contains(strings.Split(linuxGroups(u, s.Services.SFTP && s.mayUse(&u, "sftp")), ","), g.Name) {
				l = append(l, u.Name)
			}
		}
		run("gpasswd", "-M", strings.Join(l, ","), g.Name)
	}
	if err := leaveSystem(d); err != nil {
		return err
	}
	resetWorkers()
	event("info", "已離開網域 "+d.name())
	return applyServices()
}
