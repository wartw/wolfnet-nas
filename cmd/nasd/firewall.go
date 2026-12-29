package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"nasos/internal/link"
)

// The firewall is one nftables table. It looks at packets before Docker
// rewrites their address, so its rules also hold for the ports of containers.

type FwRule struct {
	Off       bool     `json:"off"`
	Name      string   `json:"name"`
	Allow     bool     `json:"allow"`
	Services  []string `json:"services"`
	Proto     string   `json:"proto"` // tcp, udp, both: for Ports
	Ports     string   `json:"ports"` // 80,443,5000-5010
	Src       []string `json:"src"`
	Countries []string `json:"countries"`
	If        string   `json:"if"`
}

type Firewall struct {
	On    bool     `json:"on"`
	Deny  bool     `json:"deny"` // what no rule names
	Ping  bool     `json:"ping"`
	Rules []FwRule `json:"rules"`
}

type AutoBlock struct {
	On      bool     `json:"on"`
	Tries   int      `json:"tries"`
	Minutes int      `json:"minutes"`
	Hours   int      `json:"hours"` // 0: for ever
	Allow   []string `json:"allow"`
}

type Block struct {
	IP    string    `json:"ip"`
	Until time.Time `json:"until"` // zero: for ever
	Why   string    `json:"why"`
}

type fwService struct {
	ID    string   `json:"id"`
	Name  string   `json:"name"`
	Ports []string `json:"ports"` // tcp:443, udp:5000-5010
}

var (
	fwMu      sync.Mutex
	fwFile    = filepath.Join(stateDir, "firewall.nft")
	geoDir    = filepath.Join(stateDir, "geo")
	reCountry = regexp.MustCompile(`^[A-Z]{2}$`)
	rePortSet = regexp.MustCompile(`^\d{1,5}(-\d{1,5})?$`)
)

const nfsPorts = "# Written by nasd: fixed ports, so that the firewall can name them\n[mountd]\nport=20048\n[statd]\nport=20049\noutgoing-port=20050\n[lockd]\nport=20051\nudp-port=20051\n"

func fwServices(s State) []fwService {
	l := []fwService{
		{"web", "NAS 網頁和 WebDAV", []string{"tcp:5000-5001"}},
		{"smb", "SMB 檔案共享", []string{"tcp:445", "tcp:139", "udp:137-138"}},
		{"nfs", "NFS", []string{"tcp:111", "udp:111", "tcp:2049", "tcp:20048-20051", "udp:20048-20051"}},
		{"ssh", "SSH 和 SFTP", []string{"tcp:22"}},
		{"ftp", "FTP", []string{"tcp:21", "tcp:55536-55663"}},
		{"find", "在網路上找到 NAS", []string{"udp:5353", "udp:3702", "tcp:5357"}},
		{"iscsi", "iSCSI", []string{"tcp:3260"}},
		{"ups", "分享 UPS 狀態", []string{"tcp:3493"}},
	}
	if len(s.PCs) > 0 {
		l = append(l, fwService{"pcs", "備份其他電腦", []string{"tcp:" + link.Port}})
	}
	if s.S3.Enabled {
		l = append(l, fwService{"s3", "S3", []string{fmt.Sprintf("tcp:%d", s.S3.Port)}})
	}
	g := s.Gateway
	if len(g.Rules) > 0 {
		p := []string{fmt.Sprintf("tcp:%d", g.HTTPS)}
		if g.HTTP > 0 {
			p = append(p, fmt.Sprintf("tcp:%d", g.HTTP))
		}
		l = append(l, fwService{"proxy", "HTTPS 代理", p})
	}
	for _, f := range g.Forwards {
		var p []string
		for _, k := range []string{"tcp", "udp"} {
			if f.Proto == k || f.Proto == "both" {
				p = append(p, fmt.Sprintf("%s:%d-%d", k, f.From, f.To))
			}
		}
		l = append(l, fwService{"fw-" + f.ID, "轉發：" + f.Name, p})
	}
	for _, f := range s.Fns {
		l = append(l, fwService{"fn-" + f.ID, "函式：" + f.Name, []string{fmt.Sprintf("tcp:%d", f.Port)}})
	}
	for _, a := range s.Apps {
		if a.Port > 0 {
			l = append(l, fwService{"app-" + a.ID, "Docker：" + a.ID, []string{fmt.Sprintf("tcp:%d", a.Port)}})
		}
	}
	return l
}

// ports lists what a rule names. all: every port.
func (r FwRule) ports(s State) (tcp, udp []string, all bool) {
	if len(r.Services) == 0 && r.Ports == "" {
		return nil, nil, true
	}
	add := func(proto, p string) {
		if proto != "udp" {
			tcp = append(tcp, p)
		}
		if proto != "tcp" {
			udp = append(udp, p)
		}
	}
	for _, x := range fwServices(s) {
		if slices.Contains(r.Services, x.ID) {
			for _, p := range x.Ports {
				k, v, _ := strings.Cut(p, ":")
				add(k, v)
			}
		}
	}
	for _, p := range strings.FieldsFunc(r.Ports, func(c rune) bool { return c == ',' || c == ' ' }) {
		add(r.Proto, p)
	}
	return tcp, udp, false
}

func (f *Firewall) check(s State) error {
	known := map[string]bool{}
	for _, x := range fwServices(s) {
		known[x.ID] = true
	}
	ifs := map[string]bool{"": true}
	if l, err := net.Interfaces(); err == nil {
		for _, i := range l {
			ifs[i.Name] = true
		}
	}
	for i := range f.Rules {
		r := &f.Rules[i]
		if r.Name == "" || len(r.Name) > 100 || oneLine("名稱", r.Name) != nil {
			return errors.New("每條規則都要有名稱")
		}
		// A service that is gone since then would leave a rule without
		// ports, and that means all ports.
		had := len(r.Services) > 0
		r.Services = slices.DeleteFunc(r.Services, func(x string) bool { return !known[x] })
		r.Ports = strings.Join(strings.FieldsFunc(r.Ports, func(c rune) bool { return c == ',' || c == ' ' || c == '，' || c == '、' }), ",")
		if had && len(r.Services) == 0 && r.Ports == "" {
			return fmt.Errorf("規則「%s」的服務已經不在了，請重新選擇", r.Name)
		}
		if r.Ports != "" {
			if !slices.Contains([]string{"tcp", "udp", "both"}, r.Proto) {
				return errors.New("請選擇 TCP 或 UDP")
			}
			for _, p := range strings.Split(r.Ports, ",") {
				a, b, _ := strings.Cut(p, "-")
				x, _ := strconv.Atoi(a)
				y, _ := strconv.Atoi(firstOf(b, a))
				if !rePortSet.MatchString(p) || !okPort(x) || !okPort(y) || y < x {
					return fmt.Errorf("連接埠 %s 不正確", p)
				}
			}
		}
		var err error
		if r.Src, err = checkAllow(r.Src); err != nil {
			return err
		}
		for _, c := range r.Countries {
			if !reCountry.MatchString(c) {
				return errors.New("國家代碼不正確")
			}
		}
		if !ifs[r.If] || r.If != "" && !reIf.MatchString(r.If) {
			return fmt.Errorf("沒有網路介面 %s", r.If)
		}
	}
	return nil
}

// ---- countries ----

type geoRange struct {
	from, to netip.Addr
	cc       string
}

func geoFile(v string) string { return filepath.Join(geoDir, "ip2country-"+v+".tsv.gz") }

func parseGeo(b []byte, want map[string]bool) ([]geoRange, error) {
	z, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	var l []geoRange
	sc := bufio.NewScanner(z)
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		if len(f) < 3 || want != nil && !want[f[2]] {
			continue
		}
		a, e1 := netip.ParseAddr(f[0])
		b, e2 := netip.ParseAddr(f[1])
		if e1 != nil || e2 != nil || b.Less(a) {
			return nil, errors.New("國家資料的格式不正確")
		}
		// Joining neighbours keeps the sets small.
		if n := len(l); n > 0 && l[n-1].cc == f[2] && l[n-1].to.Next() == a {
			l[n-1].to = b
			continue
		}
		l = append(l, geoRange{a, b, f[2]})
	}
	return l, sc.Err()
}

func readGeo(want map[string]bool) ([]geoRange, error) {
	var l []geoRange
	for _, v := range []string{"v4", "v6"} {
		b, err := os.ReadFile(geoFile(v))
		if err != nil {
			return nil, errors.New("還沒有國家資料")
		}
		x, err := parseGeo(b, want)
		if err != nil {
			return nil, err
		}
		l = append(l, x...)
	}
	return l, nil
}

// fetchGeo gets the free list of iptoasn.com, once a week.
func fetchGeo() error {
	os.MkdirAll(geoDir, 0o700)
	for _, v := range []string{"v4", "v6"} {
		f := geoFile(v)
		if fi, err := os.Stat(f); err == nil && time.Since(fi.ModTime()) < 7*24*time.Hour {
			continue
		}
		t := f + ".new"
		if _, err := runOpt(cmdOpt{Timeout: 5 * time.Minute}, "curl", "-fsSL", "--proto", "=https", "--max-filesize", "50000000", "-o", t, "https://iptoasn.com/data/"+filepath.Base(f)); err != nil {
			return errors.New("下載國家資料失敗，請檢查網際網路連線")
		}
		b, err := os.ReadFile(t)
		if err != nil {
			return err
		}
		if l, err := parseGeo(b, nil); err != nil || len(l) < 1000 {
			os.Remove(t)
			return errors.New("下載的國家資料不完整")
		}
		if err := os.Rename(t, f); err != nil {
			return err
		}
	}
	return nil
}

func (f Firewall) countries() map[string]bool {
	m := map[string]bool{}
	for _, r := range f.Rules {
		if !r.Off && f.On {
			for _, c := range r.Countries {
				m[c] = true
			}
		}
	}
	return m
}

// ---- rules ----

func split46(l []netip.Prefix) (a, b []string) {
	for _, p := range l {
		if p.Addr().Is4() {
			a = append(a, p.String())
		} else {
			b = append(b, p.String())
		}
	}
	return
}

// nft writes the table.
func (f Firewall) nft(s State, geo []geoRange, blocks []Block, now time.Time) string {
	var b strings.Builder
	b.WriteString("# Written by nasd. Changes here are lost.\ntable inet nas\ndelete table inet nas\ntable inet nas {\n")
	for _, v := range []string{"4", "6"} {
		var el []string
		for _, x := range blocks {
			a, err := netip.ParseAddr(x.IP)
			if err != nil || a.Is4() != (v == "4") {
				continue
			}
			if x.Until.IsZero() {
				el = append(el, x.IP)
			} else if left := x.Until.Sub(now); left > time.Second {
				el = append(el, fmt.Sprintf("%s timeout %ds", x.IP, int(left.Seconds())))
			}
		}
		fmt.Fprintf(&b, "\tset blocked%s {\n\t\ttype ipv%s_addr\n\t\tflags timeout\n%s\t}\n", v, v, elements(el))
	}
	if f.On {
		by := map[string][]string{}
		for _, g := range geo {
			k := "6"
			if g.from.Is4() {
				k = "4"
			}
			e := g.from.String()
			if g.from != g.to {
				e += "-" + g.to.String()
			}
			by[g.cc+k] = append(by[g.cc+k], e)
		}
		cc := []string{}
		for c := range f.countries() {
			cc = append(cc, c)
		}
		slices.Sort(cc)
		for _, c := range cc {
			for _, v := range []string{"4", "6"} {
				fmt.Fprintf(&b, "\tset c%s%s {\n\t\ttype ipv%s_addr\n\t\tflags interval\n\t\tauto-merge\n%s\t}\n", c, v, v, elements(by[c+v]))
			}
		}
	}
	b.WriteString("\tchain in {\n\t\ttype filter hook prerouting priority -150; policy accept;\n\t\tiifname \"lo\" accept\n\t\tip saddr @blocked4 drop\n\t\tip6 saddr @blocked6 drop\n")
	if f.On {
		b.WriteString("\t\tct state established,related accept\n\t\tfib daddr type != local accept\n\t\tiifname { \"docker0\", \"br-*\", \"virbr*\" } accept\n")
		// Without these the NAS loses its address.
		b.WriteString("\t\tudp dport { 68, 546 } accept\n\t\ticmpv6 type != echo-request accept\n\t\ticmp type != echo-request accept\n")
		if f.Ping {
			b.WriteString("\t\ticmp type echo-request accept\n\t\ticmpv6 type echo-request accept\n")
		} else {
			b.WriteString("\t\ticmp type echo-request drop\n\t\ticmpv6 type echo-request drop\n")
		}
		for _, r := range f.Rules {
			if r.Off {
				continue
			}
			verdict := "drop"
			if r.Allow {
				verdict = "accept"
			}
			pre := ""
			if r.If != "" {
				pre = fmt.Sprintf("iifname %q ", s.ifNow(r.If))
			}
			src := []string{""}
			if len(r.Src)+len(r.Countries) > 0 {
				src = nil
				a, c := split46(prefixes(r.Src))
				if len(a) > 0 {
					src = append(src, "ip saddr { "+strings.Join(a, ", ")+" } ")
				}
				if len(c) > 0 {
					src = append(src, "ip6 saddr { "+strings.Join(c, ", ")+" } ")
				}
				for _, x := range r.Countries {
					src = append(src, "ip saddr @c"+x+"4 ", "ip6 saddr @c"+x+"6 ")
				}
			}
			tcp, udp, all := r.ports(s)
			var dst []string
			if all {
				dst = []string{""}
			}
			if len(tcp) > 0 {
				dst = append(dst, "tcp dport "+portSet(tcp)+" ")
			}
			if len(udp) > 0 {
				dst = append(dst, "udp dport "+portSet(udp)+" ")
			}
			for _, x := range src {
				for _, d := range dst {
					fmt.Fprintf(&b, "\t\t%s%s%scounter %s\n", pre, x, d, verdict)
				}
			}
		}
		if f.Deny {
			// Whoever comes this way has logged in to the network of the owner.
			// Without this, "only my address" would lock them out on the road.
			if s.Tail.On {
				fmt.Fprintf(&b, "\t\tiifname %q counter accept\n", tailIf)
			}
			b.WriteString("\t\tcounter drop\n")
		}
	}
	b.WriteString("\t}\n}\n")
	return b.String()
}

func elements(l []string) string {
	if len(l) == 0 {
		return ""
	}
	return "\t\telements = { " + strings.Join(l, ",\n\t\t\t") + " }\n"
}

// portSet joins overlapping ranges, which nftables would refuse.
func portSet(l []string) string {
	type r struct{ a, b int }
	var x []r
	for _, p := range l {
		s, t, ok := strings.Cut(p, "-")
		a, _ := strconv.Atoi(s)
		b := a
		if ok {
			b, _ = strconv.Atoi(t)
		}
		x = append(x, r{a, b})
	}
	slices.SortFunc(x, func(p, q r) int { return p.a - q.a })
	var out []string
	for i := 0; i < len(x); i++ {
		c := x[i]
		for i+1 < len(x) && x[i+1].a <= c.b+1 {
			i++
			c.b = max(c.b, x[i].b)
		}
		if c.a == c.b {
			out = append(out, strconv.Itoa(c.a))
		} else {
			out = append(out, fmt.Sprintf("%d-%d", c.a, c.b))
		}
	}
	return "{ " + strings.Join(out, ", ") + " }"
}

// verdict works out what happens to a new TCP connection.
func (f Firewall) verdict(s State, geo []geoRange, ip netip.Addr, ifc string, port int) bool {
	if !f.On || ip.IsLoopback() {
		return true
	}
	for _, r := range f.Rules {
		if r.Off || r.If != "" && r.If != ifc {
			continue
		}
		if len(r.Src)+len(r.Countries) > 0 {
			hit := len(r.Src) > 0 && mayPass(prefixes(r.Src), ip)
			for _, g := range geo {
				hit = hit || slices.Contains(r.Countries, g.cc) && g.from.BitLen() == ip.BitLen() && !ip.Less(g.from) && !g.to.Less(ip)
			}
			if !hit {
				continue
			}
		}
		tcp, _, all := r.ports(s)
		if all || slices.ContainsFunc(tcp, func(p string) bool {
			a, b, _ := strings.Cut(p, "-")
			x, _ := strconv.Atoi(a)
			y, _ := strconv.Atoi(firstOf(b, a))
			return port >= x && port <= y
		}) {
			return r.Allow
		}
	}
	return !f.Deny || s.Tail.On && ifc == tailIf
}

func applyFirewall() error {
	fwMu.Lock()
	defer fwMu.Unlock()
	s := view()
	if !s.Firewall.On && !s.AutoBlock.On && len(s.Blocks) == 0 {
		os.Remove(fwFile)
		run("nft", "delete", "table", "inet", "nas")
		return nil
	}
	var geo []geoRange
	if c := s.Firewall.countries(); len(c) > 0 {
		var err error
		if geo, err = readGeo(c); err != nil {
			return err
		}
	}
	t := fwFile + ".new"
	if err := writeFile(t, s.Firewall.nft(s, geo, s.Blocks, time.Now()), 0o600); err != nil {
		return err
	}
	if _, err := runOpt(cmdOpt{Timeout: 2 * time.Minute}, "nft", "-f", t); err != nil {
		os.Remove(t)
		if _, e := exec.LookPath("nft"); e != nil {
			return errors.New("套用防火牆失敗：系統少了 nftables 套件，自動補裝也沒有成功，防火牆沒有作用。請確認 NAS 連得上網路，稍後會再試")
		}
		return fmt.Errorf("套用防火牆失敗：%w", err)
	}
	return os.Rename(t, fwFile)
}

// ifaceOf finds the network interface that a request came in on.
func ifaceOf(r *http.Request) string {
	a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok {
		return ""
	}
	h, _, _ := net.SplitHostPort(a.String())
	h, _, _ = strings.Cut(h, "%")
	ip := net.ParseIP(h)
	l, _ := net.Interfaces()
	for _, i := range l {
		as, _ := i.Addrs()
		for _, x := range as {
			if n, ok := x.(*net.IPNet); ok && n.IP.Equal(ip) {
				return i.Name
			}
		}
	}
	return ""
}

func saveFirewall(f Firewall, r *http.Request) error {
	s := view()
	if err := f.check(s); err != nil {
		return err
	}
	var geo []geoRange
	if c := f.countries(); len(c) > 0 {
		if err := fetchGeo(); err != nil {
			if _, e := readGeo(c); e != nil {
				return err
			}
		}
		var err error
		if geo, err = readGeo(c); err != nil {
			return err
		}
	}
	port, via := 5001, clientIP(r)
	if r.Header.Get(gateHeader) != "" {
		port = s.Gateway.HTTPS
	}
	ip, err := netip.ParseAddr(via)
	if err != nil {
		return err
	}
	ifc := ifaceOf(r)
	if port != 5001 {
		ifc = "" // unknown behind the proxy
	}
	if s.Tail.On && isTail(ip) {
		ifc = tailIf // also when it asked for an address at home
	}
	if !f.verdict(s, geo, ip.Unmap().WithZone(""), ifc, port) {
		return fmt.Errorf("這些規則會擋住你現在用的電腦（%s），所以沒有套用。請先加一條允許它連到 NAS 網頁的規則", via)
	}
	if f.On && s.Services.NFS {
		if old, _ := os.ReadFile("/etc/nfs.conf.d/nas.conf"); string(old) != nfsPorts {
			os.MkdirAll("/etc/nfs.conf.d", 0o755)
			if err := writeFile("/etc/nfs.conf.d/nas.conf", nfsPorts, 0o644); err != nil {
				return err
			}
			run("systemctl", "restart", "nfs-server")
		}
	}
	old := s.Firewall
	if err := update(func(s *State) error { s.Firewall = f; return nil }); err != nil {
		return err
	}
	if err := applyFirewall(); err != nil {
		update(func(s *State) error { s.Firewall = old; return nil })
		applyFirewall()
		return err
	}
	return nil
}

// firewallRescue is the way back in for someone with console access.
func firewallRescue() error {
	if os.Getuid() != 0 {
		return errors.New("必須以 root 執行")
	}
	if err := loadState(); err != nil {
		return err
	}
	run("systemctl", "stop", "nasd")
	err := update(func(s *State) error { s.Firewall.On, s.AutoBlock.On, s.Blocks = false, false, nil; return nil })
	if err == nil {
		err = applyFirewall()
	}
	run("systemctl", "start", "nasd")
	if err == nil {
		fmt.Println("防火牆和自動封鎖已關閉，封鎖的 IP 也清空了")
	}
	return err
}

func firewallInfo(ip string) map[string]any {
	s := view()
	ifs := []string{}
	l, _ := net.Interfaces()
	for _, i := range l {
		if realPort(i.Name) || i.Name == tailIf {
			ifs = append(ifs, i.Name)
		}
	}
	a := s.AutoBlock.norm()
	b := slices.DeleteFunc(s.Blocks, func(b Block) bool { return !b.Until.IsZero() && time.Now().After(b.Until) })
	return map[string]any{"conf": s.Firewall, "services": fwServices(s), "ifs": ifs, "you": ip, "tail": s.Tail.On, "autoBlock": a, "blocks": append([]Block{}, b...)}
}

func firewallLoop() {
	if err := applyFirewall(); err != nil {
		eventIn(catSecurity, "error", err.Error())
	}
	last := ""
	for {
		time.Sleep(time.Minute)
		s := view()
		if slices.ContainsFunc(s.Blocks, func(b Block) bool { return !b.Until.IsZero() && time.Now().After(b.Until) }) {
			update(func(s *State) error {
				s.Blocks = slices.DeleteFunc(s.Blocks, func(b Block) bool { return !b.Until.IsZero() && time.Now().After(b.Until) })
				return nil
			})
		}
		if len(s.Firewall.countries()) > 0 {
			fetchGeo() // the old list stays when this fails
		}
		// Ports move when an app or service gets another one, and the lists
		// of countries change.
		k := ""
		if s.Firewall.On {
			k = fmt.Sprint(fwServices(s))
			for _, v := range []string{"v4", "v6"} {
				if fi, err := os.Stat(geoFile(v)); err == nil {
					k += fi.ModTime().String()
				}
			}
		}
		if last != k && (last != "" || k != "") {
			if err := applyFirewall(); err != nil {
				eventIn(catSecurity, "error", err.Error())
				continue
			}
		}
		last = k
	}
}

// ---- blocked addresses ----

func (a AutoBlock) norm() AutoBlock {
	if a.Tries == 0 {
		a.Tries, a.Minutes, a.Hours = 10, 10, 24
	}
	if a.Allow == nil {
		a.Allow = []string{}
	}
	return a
}

func saveAutoBlock(a AutoBlock) error {
	if a.Tries < 3 || a.Tries > 1000 || a.Minutes < 1 || a.Minutes > 1440 || a.Hours < 0 || a.Hours > 87600 {
		return errors.New("次數要 3 到 1000，時間要 1 到 1440 分鐘")
	}
	var err error
	if a.Allow, err = checkAllow(a.Allow); err != nil {
		return err
	}
	if err := update(func(s *State) error {
		s.AutoBlock = a
		s.Blocks = slices.DeleteFunc(s.Blocks, func(b Block) bool {
			ip, err := netip.ParseAddr(b.IP)
			return err != nil || len(a.Allow) > 0 && mayPass(prefixes(a.Allow), ip)
		})
		return nil
	}); err != nil {
		return err
	}
	return applyFirewall()
}

var addrTries = struct {
	sync.Mutex
	m map[string][]time.Time
}{m: map[string][]time.Time{}}

// guardAddr counts a failed login and blocks the address when there are too many.
func guardAddr(key, what string) {
	s := view()
	a := s.AutoBlock.norm()
	ip, err := netip.ParseAddr(key)
	if !s.AutoBlock.On || err != nil {
		return
	}
	ip = ip.Unmap().WithZone("")
	if ip.IsLoopback() || len(a.Allow) > 0 && mayPass(prefixes(a.Allow), ip) {
		return
	}
	now := time.Now()
	addrTries.Lock()
	if len(addrTries.m) > 20000 {
		addrTries.m = map[string][]time.Time{}
	}
	l := append(slices.DeleteFunc(addrTries.m[ip.String()], func(t time.Time) bool { return now.Sub(t) > time.Duration(a.Minutes)*time.Minute }), now)
	addrTries.m[ip.String()] = l
	hit := len(l) >= a.Tries
	if hit {
		delete(addrTries.m, ip.String())
	}
	addrTries.Unlock()
	if hit {
		if err := block(ip.String(), a.Hours, what+" 登入失敗太多次"); err == nil {
			event("warn", fmt.Sprintf("%s 登入%s失敗 %d 次，已自動封鎖", ip, what, len(l)))
		}
	}
}

func block(ip string, hours int, why string) error {
	b := Block{IP: ip, Why: why}
	if hours > 0 {
		b.Until = time.Now().Add(time.Duration(hours) * time.Hour)
	}
	if err := update(func(s *State) error {
		s.Blocks = append(slices.DeleteFunc(s.Blocks, func(x Block) bool { return x.IP == ip }), b)
		if len(s.Blocks) > 10000 {
			s.Blocks = s.Blocks[1:]
		}
		return nil
	}); err != nil {
		return err
	}
	return applyFirewall()
}

func blockByHand(ip string, hours int, you string) error {
	a, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil || hours < 0 || hours > 87600 {
		return errors.New("IP 或時間不正確")
	}
	a = a.Unmap().WithZone("")
	if a.String() == you || a.IsLoopback() {
		return errors.New("這是你現在使用的 IP，不能封鎖")
	}
	return block(a.String(), hours, "手動封鎖")
}

func unblock(ip string) error {
	if err := update(func(s *State) error {
		n := len(s.Blocks)
		if s.Blocks = slices.DeleteFunc(s.Blocks, func(x Block) bool { return x.IP == ip }); len(s.Blocks) == n {
			return errors.New("這個 IP 沒有被封鎖")
		}
		return nil
	}); err != nil {
		return err
	}
	cleared(ip)
	return applyFirewall()
}

// ---- failed logins of the other services ----

const smbAuthLog = "/var/log/samba/nas-auth.log"

var (
	reSSHFail = regexp.MustCompile(`^Failed \S+ for (?:invalid user )?.* from (\S+) port \d+`)
	reFTPFail = regexp.MustCompile(`^.*FAIL LOGIN: Client "([^"]+)"$`)
)

// Names in these lines come from the visitor. Only the last address of a line,
// and in Samba's case a proper field, is one that the service wrote itself.
func lastMatch(re *regexp.Regexp) func(string) string {
	return func(l string) string {
		if m := re.FindStringSubmatch(l); m != nil {
			return m[1]
		}
		return ""
	}
}

func smbFail(l string) string {
	i := strings.Index(l, "{")
	if i < 0 {
		return ""
	}
	var e struct {
		Authentication struct {
			Status        string `json:"status"`
			RemoteAddress string `json:"remoteAddress"`
		}
	}
	// An unknown name does not count: Windows tries the name of its own
	// user first, before it asks for another one.
	if json.Unmarshal([]byte(l[i:]), &e) != nil || e.Authentication.Status != "NT_STATUS_WRONG_PASSWORD" {
		return ""
	}
	a := strings.TrimPrefix(strings.TrimPrefix(e.Authentication.RemoteAddress, "ipv4:"), "ipv6:")
	if n := strings.LastIndex(a, ":"); n > 0 {
		return a[:n]
	}
	return ""
}

func loginLoop() {
	follow := func(what string, find func(string) string, args ...string) {
		for {
			c := exec.Command(args[0], args[1:]...)
			out, err := c.StdoutPipe()
			if err == nil && c.Start() == nil {
				sc := bufio.NewScanner(out)
				for sc.Scan() {
					if ip := find(sc.Text()); ip != "" {
						guardAddr(ip, what)
					}
				}
				c.Process.Kill()
				c.Wait()
			}
			time.Sleep(5 * time.Second)
		}
	}
	go follow("SSH", lastMatch(reSSHFail), "journalctl", "-f", "-n", "0", "-o", "cat", "-t", "sshd", "-t", "sshd-session")
	go follow("FTP", lastMatch(reFTPFail), "tail", "-n0", "-F", "/var/log/vsftpd.log")
	follow("SMB", smbFail, "tail", "-n0", "-F", smbAuthLog)
}
