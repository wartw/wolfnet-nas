package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The HTTPS reverse proxy and the TCP/UDP forwards. This file holds their
// settings; proxyd.go is the process that does the work.

type ProxyHeader struct {
	Name  string `json:"name"`
	Value string `json:"value"` // empty: take the header away
}

type ProxyRule struct {
	ID      string        `json:"id"`
	Off     bool          `json:"off"`
	Host    string        `json:"host"` // app.example.com or *.example.com
	Scheme  string        `json:"scheme"`
	To      string        `json:"to"` // address, name, or container:<name>
	Port    int           `json:"port"`
	Self    bool          `json:"self"`   // the web page of the NAS
	Plain   bool          `json:"plain"`  // also without HTTPS
	Verify  bool          `json:"verify"` // check the certificate of the target
	HSTS    bool          `json:"hsts"`
	OwnHost bool          `json:"ownHost"` // send the target's name instead of the visitor's
	Allow   []string      `json:"allow"`
	Headers []ProxyHeader `json:"headers"`
	Timeout int           `json:"timeout"`      // seconds
	IP      string        `json:"ip,omitempty"` // of the container, looked up
}

type Forward struct {
	ID    string   `json:"id"`
	Off   bool     `json:"off"`
	Name  string   `json:"name"`
	Proto string   `json:"proto"` // tcp, udp, both
	From  int      `json:"from"`
	To    int      `json:"to"`
	Host  string   `json:"host"`
	Port  int      `json:"port"` // the target of From
	Allow []string `json:"allow"`
	Tell  bool     `json:"tell"` // PROXY protocol
	IP    string   `json:"ip,omitempty"`
}

type Gateway struct {
	HTTP     int         `json:"http"` // 0: closed
	HTTPS    int         `json:"https"`
	Rules    []ProxyRule `json:"rules"`
	Forwards []Forward   `json:"forwards"`
}

const (
	gateHeader = "X-Nas-Gate"
	gateUser   = "nas-proxy"
	container  = "container:"
	maxFwPorts = 1000
)

var (
	reProxyHost  = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	reContainer  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	reHeaderName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
	// gateSecret proves to nasd that a visitor's address comes from the proxy.
	gateSecret = randHex(24)
	gateMu     sync.Mutex
)

const gateUnit = `# Written by nasd
[Unit]
Description=NAS reverse proxy and port forwarding
After=network-online.target

[Service]
ExecStart=/opt/nas/bin/nasd proxy
ExecReload=/bin/kill -HUP $MAINPID
User=nas-proxy
Group=nas-proxy
RuntimeDirectory=nas-proxy
Restart=always
RestartSec=2
LimitNOFILE=262144
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
InaccessiblePaths=-/var/lib/nasd -/run/nasd -/srv/nas -/run/docker.sock
SystemCallFilter=@system-service
`

func (r ProxyRule) addr() string { return firstOf(r.IP, r.To) }
func (f Forward) addr() string   { return firstOf(f.IP, f.Host) }

func firstOf(l ...string) string {
	for _, x := range l {
		if x != "" {
			return x
		}
	}
	return ""
}

func okPort(p int) bool { return p > 0 && p < 65536 }

func checkTarget(to string) error {
	if c, ok := strings.CutPrefix(to, container); ok {
		if !reContainer.MatchString(c) {
			return errors.New("容器名稱不正確")
		}
		return nil
	}
	if net.ParseIP(to) == nil && !reProxyHost.MatchString(strings.ToLower(to)) {
		return errors.New("目標位址不正確，請填 IP、主機名稱或選擇容器")
	}
	return nil
}

func checkAllow(l []string) ([]string, error) {
	out := []string{}
	for _, x := range l {
		p, err := parseNet(strings.TrimSpace(x))
		if err != nil {
			return nil, err
		}
		out = append(out, p.String())
	}
	return out, nil
}

func (r *ProxyRule) check() error {
	r.IP = ""
	r.Host = strings.ToLower(strings.TrimSpace(r.Host))
	if !reProxyHost.MatchString(r.Host) || net.ParseIP(r.Host) != nil {
		return errors.New("請填網域名稱，例如 photos.example.com")
	}
	if r.Self {
		r.Scheme, r.To, r.Port, r.Verify, r.OwnHost = "https", "127.0.0.1", 5001, false, false
	}
	if r.Scheme != "http" && r.Scheme != "https" {
		return errors.New("請選擇 HTTP 或 HTTPS")
	}
	if err := checkTarget(r.To); err != nil {
		return err
	}
	if !okPort(r.Port) {
		return errors.New("目標連接埠不正確")
	}
	if r.Timeout < 0 || r.Timeout > 86400 {
		return errors.New("逾時要在 1 秒到 1 天之間")
	}
	for i, x := range r.Headers {
		if !reHeaderName.MatchString(x.Name) || oneLine("標頭", x.Value) != nil || len(x.Value) > 2000 || slices.Contains([]string{"host", "connection", "upgrade", "transfer-encoding", "content-length", "x-nas-gate"}, strings.ToLower(x.Name)) {
			return fmt.Errorf("標頭 %s 不能使用", x.Name)
		}
		r.Headers[i].Name = http.CanonicalHeaderKey(x.Name)
	}
	var err error
	r.Allow, err = checkAllow(r.Allow)
	return err
}

func (f *Forward) check() error {
	f.IP = ""
	if f.Name == "" || len(f.Name) > 100 || oneLine("名稱", f.Name) != nil {
		return errors.New("請填名稱")
	}
	if !slices.Contains([]string{"tcp", "udp", "both"}, f.Proto) {
		return errors.New("請選擇 TCP 或 UDP")
	}
	if f.To == 0 {
		f.To = f.From
	}
	if !okPort(f.From) || !okPort(f.To) || f.To < f.From {
		return errors.New("連接埠不正確")
	}
	if f.To-f.From >= maxFwPorts {
		return fmt.Errorf("一次最多 %d 個連接埠", maxFwPorts)
	}
	if !okPort(f.Port) || !okPort(f.Port+f.To-f.From) {
		return errors.New("目標連接埠不正確")
	}
	if f.Proto != "tcp" {
		f.Tell = false
	}
	if err := checkTarget(f.Host); err != nil {
		return err
	}
	var err error
	f.Allow, err = checkAllow(f.Allow)
	return err
}

// gatePorts lists what the gateway opens, as "tcp:443".
func (g Gateway) ports() map[string]string {
	m := map[string]string{}
	if slices.ContainsFunc(g.Rules, func(r ProxyRule) bool { return !r.Off }) {
		m["tcp:"+strconv.Itoa(g.HTTPS)] = "HTTPS 代理"
		if g.HTTP > 0 {
			m["tcp:"+strconv.Itoa(g.HTTP)] = "HTTP 代理"
		}
	}
	for _, f := range g.Forwards {
		if f.Off {
			continue
		}
		for p := f.From; p <= f.To; p++ {
			for _, k := range []string{"tcp", "udp"} {
				if f.Proto == k || f.Proto == "both" {
					m[k+":"+strconv.Itoa(p)] = f.Name
				}
			}
		}
	}
	return m
}

func (g *Gateway) check(old Gateway) error {
	if g.HTTPS == 0 {
		g.HTTPS = 443
	}
	if !okPort(g.HTTPS) || g.HTTP != 0 && !okPort(g.HTTP) || g.HTTP == g.HTTPS {
		return errors.New("代理的連接埠不正確")
	}
	hosts, used := map[string]bool{}, map[string]string{}
	for i := range g.Rules {
		r := &g.Rules[i]
		if err := r.check(); err != nil {
			return err
		}
		if hosts[r.Host] {
			return fmt.Errorf("%s 已經有規則了", r.Host)
		}
		hosts[r.Host] = true
	}
	mark := func(k, name string) error {
		if o := used[k]; o != "" {
			return fmt.Errorf("連接埠 %s 已經給「%s」使用", k[4:], o)
		}
		used[k] = name
		return nil
	}
	if len(g.Rules) > 0 {
		mark("tcp:"+strconv.Itoa(g.HTTPS), "HTTPS 代理")
		if g.HTTP > 0 {
			mark("tcp:"+strconv.Itoa(g.HTTP), "HTTP 代理")
		}
	}
	for i := range g.Forwards {
		f := &g.Forwards[i]
		if err := f.check(); err != nil {
			return err
		}
		if f.Off {
			continue
		}
		for p := f.From; p <= f.To; p++ {
			for _, k := range []string{"tcp", "udp"} {
				if f.Proto == k || f.Proto == "both" {
					if err := mark(k+":"+strconv.Itoa(p), f.Name); err != nil {
						return err
					}
				}
			}
		}
	}
	have := old.ports()
	for k := range g.ports() {
		if _, ok := have[k]; ok {
			continue
		}
		if err := freePort(k); err != nil {
			return err
		}
	}
	return nil
}

func freePort(k string) error {
	proto, p, _ := strings.Cut(k, ":")
	if proto == "udp" {
		c, err := net.ListenPacket("udp", ":"+p)
		if err != nil {
			return fmt.Errorf("連接埠 %s 已經被 NAS 上的其他服務使用", p)
		}
		return c.Close()
	}
	l, err := net.Listen("tcp", ":"+p)
	if err != nil {
		return fmt.Errorf("連接埠 %s 已經被 NAS 上的其他服務使用", p)
	}
	return l.Close()
}

// changeGateway applies one change to the settings and starts them.
func changeGateway(fn func(*Gateway) error) error {
	gateMu.Lock()
	defer gateMu.Unlock()
	err := update(func(s *State) error {
		old := s.Gateway
		b, _ := json.Marshal(old)
		var g Gateway
		json.Unmarshal(b, &g)
		if err := fn(&g); err != nil {
			return err
		}
		if err := g.check(old); err != nil {
			return err
		}
		s.Gateway = g
		return nil
	})
	if err != nil {
		return err
	}
	return applyGateway()
}

// containerIP finds the address of a running container.
func containerIP(name string) string {
	out, err := runOpt(cmdOpt{Timeout: 10 * time.Second}, "docker", "inspect", "-f", "{{.HostConfig.NetworkMode}}{{range .NetworkSettings.Networks}} {{.IPAddress}}{{end}}", name)
	if err != nil {
		return ""
	}
	f := strings.Fields(out)
	if len(f) > 0 && f[0] == "host" {
		return "127.0.0.1"
	}
	for _, x := range f {
		if net.ParseIP(x) != nil {
			return x
		}
	}
	return ""
}

var gateLast string

// applyGateway writes the settings of the proxy process and lets it read them.
// Call it with gateMu held.
func applyGateway() error {
	s := view()
	c := gateConf{Version: version, Secret: gateSecret, HTTP: s.Gateway.HTTP, HTTPS: s.Gateway.HTTPS}
	ip := func(to string) (string, bool) {
		n, ok := strings.CutPrefix(to, container)
		if !ok {
			return "", true
		}
		// A container that is stopped keeps its rule, with a name that never
		// leads anywhere. An empty one would mean this machine.
		return firstOf(containerIP(n), "stopped.invalid"), true
	}
	for _, r := range s.Gateway.Rules {
		if !r.Off {
			r.IP, _ = ip(r.To)
			c.Rules = append(c.Rules, r)
		}
	}
	for _, f := range s.Gateway.Forwards {
		if !f.Off {
			f.IP, _ = ip(f.Host)
			c.Forwards = append(c.Forwards, f)
		}
	}
	if len(c.Rules)+len(c.Forwards) == 0 {
		gateLast = ""
		os.Remove(gateFile)
		if _, err := os.Stat("/etc/systemd/system/nas-proxy.service"); err == nil {
			run("systemctl", "disable", "--now", "nas-proxy")
		}
		return nil
	}
	pair := func(dir string) (p pemPair) {
		a, _ := os.ReadFile(dir + "/cert.pem")
		b, _ := os.ReadFile(dir + "/key.pem")
		return pemPair{string(a), string(b)}
	}
	c.Default = pair(filepath.Join(stateDir, "tls"))
	for _, x := range s.Certs {
		if p := pair(certDir(x.ID)); p.Cert != "" && p.Key != "" {
			c.Certs = append(c.Certs, p)
		}
	}
	b, _ := json.Marshal(c)
	if string(b) == gateLast {
		return nil
	}
	u, err := user.Lookup(gateUser)
	if err != nil {
		if _, err := run("useradd", "--system", "--no-create-home", "--shell", "/usr/sbin/nologin", "--user-group", gateUser); err != nil {
			return err
		}
		if u, err = user.Lookup(gateUser); err != nil {
			return err
		}
	}
	gid, _ := strconv.Atoi(u.Gid)
	t := gateFile + ".new"
	os.Remove(t)
	f, err := os.OpenFile(t, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	err = errors.Join(err, f.Chown(0, gid), f.Chmod(0o640), f.Close())
	if err == nil {
		err = os.Rename(t, gateFile)
	}
	if err != nil {
		return err
	}
	unit := "/etc/systemd/system/nas-proxy.service"
	if old, _ := os.ReadFile(unit); string(old) != gateUnit {
		if err := writeFile(unit, gateUnit, 0o644); err != nil {
			return err
		}
		run("systemctl", "daemon-reload")
	}
	// nasd starts it, so it is not enabled: it needs the settings in /run.
	if _, err := run("systemctl", "reload-or-restart", "nas-proxy"); err != nil {
		return fmt.Errorf("代理服務沒有啟動：%w", err)
	}
	gateLast = string(b)
	return nil
}

// gatewayLoop follows containers that get a new address, and new certificates.
func gatewayLoop() {
	for {
		gateMu.Lock()
		if err := applyGateway(); err != nil {
			alert("gateway", "bad", "error", err.Error())
		} else {
			alert("gateway", "", "", "")
		}
		gateMu.Unlock()
		time.Sleep(15 * time.Second)
	}
}

func gatewayInfo() map[string]any {
	g := view().Gateway
	if g.HTTPS == 0 {
		g.HTTP, g.HTTPS = 80, 443
	}
	st := struct {
		Errors map[string]string `json:"errors"`
	}{}
	if fi, err := os.Lstat(gateStatus); err == nil && fi.Mode().IsRegular() && fi.Size() < 1<<20 {
		b, _ := os.ReadFile(gateStatus)
		json.Unmarshal(b, &st)
	}
	for i := range g.Rules {
		g.Rules[i].Headers = append([]ProxyHeader{}, g.Rules[i].Headers...)
	}
	names := map[string]bool{}
	for _, r := range g.Rules {
		names[r.Host] = certFor(strings.Replace(r.Host, "*.", "x.", 1)) != nil
	}
	return map[string]any{"conf": g, "errors": st.Errors, "certs": names, "targets": gateTargets()}
}

type gateTarget struct {
	Name   string `json:"name"`
	To     string `json:"to"`
	Port   int    `json:"port"`
	Scheme string `json:"scheme"`
	Proto  string `json:"proto"`
}

var rePorts = regexp.MustCompile(`(\d+)(?:-(\d+))?/(tcp|udp)`)

// gateTargets offers the containers and the services of the NAS.
func gateTargets() []gateTarget {
	l := []gateTarget{}
	s := view()
	if s.S3.Enabled {
		sc := "http"
		if s.S3.TLS {
			sc = "https"
		}
		l = append(l, gateTarget{"S3", "127.0.0.1", s.S3.Port, sc, "tcp"})
	}
	ps, _ := dockerPS()
	for _, c := range ps {
		n, _ := c["name"].(string)
		p, _ := c["ports"].(string)
		seen := map[string]bool{}
		for _, m := range rePorts.FindAllStringSubmatch(p, -1) {
			k := m[1] + m[3]
			if seen[k] {
				continue
			}
			seen[k] = true
			port, _ := strconv.Atoi(m[1])
			sc := "http"
			if port == 443 || port == 8443 || port == 9443 {
				sc = "https"
			}
			l = append(l, gateTarget{n, container + n, port, sc, m[3]})
		}
		if len(seen) == 0 {
			l = append(l, gateTarget{n, container + n, 0, "http", ""})
		}
	}
	return l
}

// acmeArgs tells the certificate tool where to wait for the visit of the
// certificate authority. When the proxy holds port 80, it passes the visit on.
func acmeArgs() []string {
	for k := range view().Gateway.ports() {
		if k == "tcp:80" {
			return []string{"--http", "--http.address", "127.0.0.1:" + strconv.Itoa(acmePort)}
		}
	}
	return []string{"--http"}
}

// testTarget tries to reach a target before a rule is saved.
func testTarget(to string, port int) error {
	if err := checkTarget(to); err != nil {
		return err
	}
	if !okPort(port) {
		return errors.New("目標連接埠不正確")
	}
	if n, ok := strings.CutPrefix(to, container); ok {
		if to = containerIP(n); to == "" {
			return errors.New("容器沒有在執行")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(to, strconv.Itoa(port)))
	if err != nil {
		return errors.New("連不上這個位址和連接埠")
	}
	return c.Close()
}
