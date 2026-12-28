package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// Certificates live in /var/lib/nasd/certs/<id>/{cert,key}.pem. The default one
// is copied to /var/lib/nasd/tls, where the web page, FTP and S3 read it. The
// web page also picks a matching certificate by the name that was asked for.

type Cert struct {
	ID       string            `json:"id"`
	Kind     string            `json:"kind"` // acme, upload
	Domains  []string          `json:"domains"`
	Email    string            `json:"email"`
	Server   string            `json:"server"` // letsencrypt, letsencrypt-staging, zerossl… or a URL
	Method   string            `json:"method"` // http, dns
	Provider string            `json:"provider"`
	Env      map[string]string `json:"env,omitempty"`
	EABKid   string            `json:"eabKid"`
	EABHmac  string            `json:"eabHmac,omitempty"`
	Default  bool              `json:"default"`
	Error    string            `json:"error"`
	Tried    time.Time         `json:"tried"`
	Fails    int               `json:"fails"`
}

type CertInfo struct {
	Cert
	Ready  bool      `json:"ready"`
	Names  []string  `json:"names"`
	Issuer string    `json:"issuer"`
	Until  time.Time `json:"until"`
}

var (
	reFQDN     = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	reCertEnv  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,60}$`)
	reProvider = regexp.MustCompile(`^[a-z0-9]{2,30}$`)
	reMail     = regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]+$`)
	acmeMu     sync.Mutex
)

// Settings that make lego start programs or read other files stay out.
var badProviders = []string{"exec", "manual"}

func certDir(id string) string { return filepath.Join(stateDir, "certs", id) }

func parseCert(dir string) (*x509.Certificate, error) {
	p, err := tls.LoadX509KeyPair(dir+"/cert.pem", dir+"/key.pem")
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(p.Certificate[0])
}

func certList() []CertInfo {
	l := []CertInfo{}
	add := func(c Cert, dir string) {
		c.Env, c.EABHmac = nil, ""
		i := CertInfo{Cert: c, Names: c.Domains}
		if x, err := parseCert(dir); err == nil {
			i.Ready, i.Until, i.Names = true, x.NotAfter, x.DNSNames
			for _, ip := range x.IPAddresses {
				i.Names = append(i.Names, ip.String())
			}
			i.Issuer = x.Issuer.CommonName
			if len(x.Issuer.Organization) > 0 {
				i.Issuer = x.Issuer.Organization[0] + " " + i.Issuer
			}
		}
		l = append(l, i)
	}
	own := true
	for _, c := range view().Certs {
		own = own && !c.Default
		add(c, certDir(c.ID))
	}
	if own {
		add(Cert{Kind: "self", Default: true}, filepath.Join(stateDir, "tls"))
	}
	return l
}

func (c *Cert) check() error {
	if c.Kind != "acme" {
		return errors.New("憑證類型不正確")
	}
	if len(c.Domains) == 0 {
		return errors.New("請填網域名稱")
	}
	for i, d := range c.Domains {
		d = strings.ToLower(strings.TrimSpace(d))
		c.Domains[i] = d
		if !reFQDN.MatchString(strings.TrimPrefix(d, "*.")) {
			return fmt.Errorf("網域名稱 %s 不正確", d)
		}
		if strings.HasPrefix(d, "*.") && c.Method != "dns" {
			return errors.New("萬用網域（*.）只能用 DNS 驗證")
		}
	}
	if !reMail.MatchString(c.Email) || oneLine("信箱", c.Email) != nil {
		return errors.New("請填電子郵件，憑證機構會用來聯絡")
	}
	if !regexp.MustCompile(`^([a-z][a-z0-9-]{2,40}|https://[^\s]+)$`).MatchString(c.Server) {
		return errors.New("憑證機構不正確")
	}
	if oneLine("EAB", c.EABKid+c.EABHmac) != nil {
		return errors.New("EAB 不正確")
	}
	switch c.Method {
	case "http":
		c.Provider, c.Env = "", nil
	case "dns":
		if !reProvider.MatchString(c.Provider) || slices.Contains(badProviders, c.Provider) {
			return errors.New("請選擇 DNS 服務商")
		}
		for k, v := range c.Env {
			if !reCertEnv.MatchString(k) || strings.HasPrefix(k, "LEGO_") || k == "PATH" || strings.HasPrefix(k, "LD_") || strings.HasSuffix(k, "_FILE") || oneLine(k, v) != nil {
				return fmt.Errorf("設定 %s 不正確", k)
			}
		}
	default:
		return errors.New("請選擇驗證方式")
	}
	return nil
}

// issue asks for a certificate, or renews it when it is time.
func (c Cert) issue(log func(string), force bool) error {
	acmeMu.Lock()
	defer acmeMu.Unlock()
	d := certDir(c.ID)
	if err := os.MkdirAll(d+"/lego", 0o700); err != nil {
		return err
	}
	a := []string{"run", "--accept-tos", "--path", d + "/lego", "--email", c.Email, "--server", c.Server, "--key-type", "EC256", "--cert.name", "nas", "--no-random-sleep"}
	for _, x := range c.Domains {
		a = append(a, "--domains", x)
	}
	if c.EABKid != "" {
		a = append(a, "--eab", "--eab.kid", c.EABKid)
	}
	if c.Method == "dns" {
		a = append(a, "--dns", c.Provider)
	} else {
		a = append(a, acmeArgs()...)
	}
	if force {
		a = append(a, "--renew-force")
	}
	env := []string{"LEGO_LOG_FORMAT=text"}
	for k, v := range c.Env {
		env = append(env, k+"="+v)
	}
	if c.EABHmac != "" {
		env = append(env, "LEGO_EAB_HMAC="+c.EABHmac)
	}
	if out, err := runOpt(cmdOpt{Timeout: 15 * time.Minute, Env: env, Log: log}, "/opt/nas/bin/lego", a...); err != nil {
		return errors.New(acmeError(out + "\n" + err.Error()))
	}
	return c.install(d+"/lego/certificates/nas.crt", d+"/lego/certificates/nas.key")
}

// acmeError takes the part that helps out of lego's long messages.
func acmeError(s string) string {
	for k, t := range map[string]string{
		"rateLimited":            "憑證機構限制了申請次數，請過幾小時再試",
		"address already in use": "80 埠被其他服務占用，不能用 HTTP 驗證。請改用 DNS 驗證",
		"Timeout during connect": "憑證機構從外面連不到 NAS 的 80 埠。請在路由器把 80 埠轉到 NAS，或改用 DNS 驗證",
		"acme:error:connection":  "憑證機構從外面連不到 NAS 的 80 埠。請在路由器把 80 埠轉到 NAS，或改用 DNS 驗證",
		"acme:error:dns":         "憑證機構查不到這個網域的 DNS 記錄，請檢查網域設定",
		"no such host":           "找不到憑證機構或網域，請檢查網路和 DNS",
	} {
		if strings.Contains(s, k) {
			return t
		}
	}
	last := ""
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "rror") {
			last = l
		}
	}
	if len(last) > 500 {
		last = last[:500]
	}
	return "申請沒有成功：" + strings.TrimSpace(last)
}

// install checks a new pair and puts it in place.
func (c Cert) install(crt, key string) error {
	a, err := os.ReadFile(crt)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(key)
	if err != nil {
		return err
	}
	d := certDir(c.ID)
	os.MkdirAll(d, 0o700)
	if old, _ := os.ReadFile(d + "/cert.pem"); string(old) == string(a) {
		return nil
	}
	if err := writeFile(d+"/key.pem", string(b), 0o600); err != nil {
		return err
	}
	if err := writeFile(d+"/cert.pem", string(a), 0o644); err != nil {
		return err
	}
	dropCertCache()
	if c.Default {
		return useCert(d)
	}
	return nil
}

// useCert makes a pair the default for every service.
func useCert(dir string) error {
	if _, err := parseCert(dir); err != nil {
		return err
	}
	t := filepath.Join(stateDir, "tls")
	for _, f := range []string{"key.pem", "cert.pem"} {
		b, err := os.ReadFile(dir + "/" + f)
		if err != nil {
			return err
		}
		if err := writeFile(t+"/"+f, string(b), map[string]os.FileMode{"key.pem": 0o600, "cert.pem": 0o644}[f]); err != nil {
			return err
		}
	}
	s := view()
	if s.Services.FTP {
		run("systemctl", "restart", "vsftpd")
	}
	if s.S3.Enabled && s.S3.TLS {
		return startS3()
	}
	return nil
}

func saveCert(c Cert) (*Job, error) {
	c.Kind = "acme"
	if err := c.check(); err != nil {
		return nil, err
	}
	err := update(func(s *State) error {
		c.Error, c.Fails, c.Tried = "", 0, time.Now()
		for i := range s.Certs {
			if o := &s.Certs[i]; o.ID == c.ID && o.Kind == "acme" {
				for k, v := range o.Env { // empty fields keep their value
					if w, ok := c.Env[k]; ok && w == "" && o.Provider == c.Provider {
						c.Env[k] = v
					}
				}
				if c.EABHmac == "" && c.EABKid == o.EABKid {
					c.EABHmac = o.EABHmac
				}
				c.Default = o.Default
				*o = c
				return nil
			}
		}
		if c.ID != "" {
			return errors.New("找不到這張憑證")
		}
		c.ID = randHex(4)
		s.Certs = append(s.Certs, c)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return startJob("申請憑證 "+c.Domains[0], func(log func(string)) error { return finishIssue(c, log, false) }), nil
}

func finishIssue(c Cert, log func(string), force bool) error {
	err := c.issue(log, force)
	update(func(s *State) error {
		for i := range s.Certs {
			if x := &s.Certs[i]; x.ID == c.ID {
				if x.Tried, x.Error, x.Fails = time.Now(), "", 0; err != nil {
					x.Error, x.Fails = err.Error(), c.Fails+1
				}
			}
		}
		return nil
	})
	return err
}

func uploadCert(crt, key, chain string) error {
	pair := strings.TrimSpace(crt) + "\n" + strings.TrimSpace(chain) + "\n"
	p, err := tls.X509KeyPair([]byte(pair), []byte(key))
	if err != nil {
		return errors.New("憑證和私密金鑰不正確，或兩者不是一對")
	}
	x, err := x509.ParseCertificate(p.Certificate[0])
	if err != nil {
		return err
	}
	if time.Now().After(x.NotAfter) {
		return errors.New("這張憑證已經過期")
	}
	if b, _ := pem.Decode([]byte(key)); b == nil {
		return errors.New("私密金鑰不正確")
	}
	c := Cert{ID: randHex(4), Kind: "upload", Domains: append([]string{}, x.DNSNames...), Tried: time.Now()}
	d := certDir(c.ID)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	if err := writeFile(d+"/key.pem", strings.TrimSpace(key)+"\n", 0o600); err != nil {
		return err
	}
	if err := writeFile(d+"/cert.pem", pair, 0o644); err != nil {
		return err
	}
	dropCertCache()
	return update(func(s *State) error { s.Certs = append(s.Certs, c); return nil })
}

// setDefaultCert picks the certificate of all services. Empty: self-signed.
func setDefaultCert(id string) error {
	opMu.Lock()
	defer opMu.Unlock()
	if id == "" {
		t := filepath.Join(stateDir, "tls")
		os.Remove(t + "/cert.pem")
		if err := ensureCert(); err != nil {
			return err
		}
		if err := useCert(t); err != nil {
			return err
		}
	} else if !slices.ContainsFunc(view().Certs, func(c Cert) bool { return c.ID == id }) {
		return errors.New("找不到這張憑證")
	} else if err := useCert(certDir(id)); err != nil {
		return errors.New("這張憑證還不能使用")
	}
	return update(func(s *State) error {
		for i := range s.Certs {
			s.Certs[i].Default = s.Certs[i].ID == id
		}
		return nil
	})
}

func deleteCert(id string) error {
	for _, c := range view().Certs {
		if c.ID == id {
			if c.Default {
				return errors.New("這是目前使用的憑證，請先改用另一張")
			}
			err := update(func(s *State) error {
				s.Certs = slices.DeleteFunc(s.Certs, func(x Cert) bool { return x.ID == id })
				return nil
			})
			if err == nil {
				os.RemoveAll(certDir(id))
				dropCertCache()
			}
			return err
		}
	}
	return errors.New("找不到這張憑證")
}

// certLoop renews. lego itself decides from the lifetime when it is time.
func certLoop() {
	for {
		time.Sleep(10 * time.Minute)
		for _, c := range view().Certs {
			x, err := parseCert(certDir(c.ID))
			if err == nil {
				k, lv := "", "warn"
				left := time.Until(x.NotAfter)
				if left < 7*24*time.Hour {
					k = "soon"
				}
				if left < 0 {
					k, lv = "over", "error"
				}
				alert("cert:"+c.ID, k, lv, "憑證 "+strings.Join(c.Domains, "、")+map[string]string{"soon": " 快要過期", "over": " 已經過期"}[k])
			}
			// Twice a day; after failures only once a day, because the
			// certificate authorities count them.
			wait := 12 * time.Hour
			if c.Fails > 0 {
				wait = 24 * time.Hour
			}
			if c.Kind != "acme" || time.Since(c.Tried) < wait {
				continue
			}
			if err := finishIssue(c, func(string) {}, false); err != nil {
				event("warn", "憑證 "+c.Domains[0]+" 更新失敗："+err.Error())
			}
		}
	}
}

// ---- choice by name ----

var certCache = struct {
	sync.Mutex
	l []*tls.Certificate
	s bool
}{}

func dropCertCache() {
	certCache.Lock()
	certCache.l, certCache.s = nil, false
	certCache.Unlock()
}

// certFor returns a certificate that is valid for the name, or nil.
func certFor(name string) *tls.Certificate {
	if name == "" {
		return nil
	}
	certCache.Lock()
	defer certCache.Unlock()
	if !certCache.s {
		certCache.s = true
		for _, c := range view().Certs {
			d := certDir(c.ID)
			if p, err := tls.LoadX509KeyPair(d+"/cert.pem", d+"/key.pem"); err == nil {
				if p.Leaf == nil {
					p.Leaf, _ = x509.ParseCertificate(p.Certificate[0])
				}
				certCache.l = append(certCache.l, &p)
			}
		}
	}
	for _, p := range certCache.l {
		if p.Leaf != nil && p.Leaf.VerifyHostname(name) == nil && time.Now().Before(p.Leaf.NotAfter) {
			return p
		}
	}
	return nil
}

// dnsHelp lists what a DNS service needs, from lego's own documentation.
func dnsHelp(code string) ([]map[string]string, error) {
	if !reProvider.MatchString(code) || slices.Contains(badProviders, code) {
		return nil, errors.New("沒有這個 DNS 服務商")
	}
	out, err := run("/opt/nas/bin/lego", "dnshelp", "--code", code)
	if err != nil {
		return nil, errors.New("沒有這個 DNS 服務商")
	}
	return parseDNSHelp(out), nil
}

var reHelp = regexp.MustCompile(`^\s+- "([A-Z0-9_]+)":\s*(.*)$`)

func parseDNSHelp(s string) []map[string]string {
	l := []map[string]string{}
	for _, x := range strings.Split(s, "\n") {
		if strings.HasPrefix(x, "Additional") {
			break
		}
		if m := reHelp.FindStringSubmatch(x); m != nil && !strings.HasPrefix(m[2], "Alias to") && !strings.HasSuffix(m[1], "_FILE") {
			l = append(l, map[string]string{"key": m[1], "text": m[2]})
		}
	}
	return l
}

func dnsProviders() []string {
	out, _ := run("/opt/nas/bin/lego", "dnshelp")
	_, s, _ := strings.Cut(out, "Supported DNS providers:")
	s, _, _ = strings.Cut(s, "\nMore")
	l := []string{}
	for _, x := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' }) {
		if !slices.Contains(badProviders, x) {
			l = append(l, x)
		}
	}
	return l
}
