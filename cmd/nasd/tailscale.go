package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

/*
Tailscale is the way home without a public address: the NAS calls out, and no
port of the router has to be open. nas-tailscale is the program of Tailscale,
built without the parts that would give other rights on the NAS (its own SSH
and web server, receiving files, updating itself) and without sending logs, see
build.sh. It runs as a service of its own, so that it stays up when nasd is not.
*/

const tailIf = "tailscale0"

var (
	tailMu   sync.Mutex
	tailUnit = "nas-tailscale.service"
	tailSock = "/run/nas-tailscale/tailscaled.sock"
	tailNets = prefixes([]string{"100.64.0.0/10", "fd7a:115c:a1e0::/48"})
)

type TailConf struct {
	On     bool     `json:"on"`
	Server string   `json:"server,omitempty"` // empty: Tailscale's own; or a Headscale
	Routes []string `json:"routes"`           // networks at home that the other devices may reach
	Joined bool     `json:"joined"`           // was logged in, so a missing login is news
}

func tailDir() string { return filepath.Join(stateDir, "tailscale") }
func tailBin() string { return binDir + "/nas-tailscale" }

// isTail tells whether an address is one of a device in the Tailscale network.
// Tailscale drops packets with such a sender that come in anywhere else.
func isTail(a netip.Addr) bool {
	a = a.Unmap().WithZone("")
	return slices.ContainsFunc(tailNets, func(p netip.Prefix) bool { return p.Contains(a) })
}

// The version is in the text, so that an update of the NAS restarts it.
const tailUnitText = `# Written by nasd, for %[1]s
[Unit]
Description=NAS Tailscale
Wants=network-online.target
After=network-online.target systemd-resolved.service docker.service
StartLimitIntervalSec=0

[Service]
Type=notify
ExecStart=%[2]s --no-logs-no-support --tun=%[3]s --statedir=%[4]s --socket=%[5]s
ExecStopPost=-%[2]s --cleanup
Restart=on-failure
RestartSec=5
RuntimeDirectory=nas-tailscale
RuntimeDirectoryMode=0700
NoNewPrivileges=yes
ProtectSystem=full
LogFilterPatterns=~\[v[0-9]\]
ProtectHome=yes
PrivateTmp=yes
CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW
%[6]s
[Install]
WantedBy=multi-user.target
`

func tailUnitFor(s State, ver string) string {
	env := ""
	if c := s.Sys; c.Proxy != "" {
		for _, x := range [][2]string{{"HTTP_PROXY", c.Proxy}, {"HTTPS_PROXY", c.Proxy}, {"NO_PROXY", c.direct()}} {
			env += "Environment=" + unitWord(x[0]+"="+x[1]) + "\n"
		}
	}
	return fmt.Sprintf(tailUnitText, ver, tailBin(), tailIf, tailDir(), tailSock, env)
}

// tailCLI runs the command line part of the same program.
func tailCLI(limit time.Duration, args ...string) (string, error) {
	return runOpt(cmdOpt{Timeout: limit, Env: []string{"TS_BE_CLI=1"}}, tailBin(), append([]string{"--socket=" + tailSock}, args...)...)
}

type tailPeer struct {
	HostName, DNSName, OS string
	TailscaleIPs          []string
	AllowedIPs            []string
	Online, Active        bool
	CurAddr, Relay        string
	LastSeen              time.Time
	KeyExpiry             *time.Time
}

type tailStatus struct {
	BackendState, AuthURL string
	Self                  *tailPeer
	Health                []string
	CurrentTailnet        *struct{ Name string }
	Peer                  map[string]*tailPeer
}

func tailState() (t tailStatus, err error) {
	out, err := tailCLI(10*time.Second, "status", "--json")
	if err != nil {
		return t, err
	}
	return t, json.Unmarshal([]byte(out), &t)
}

// loginURL only lets through a page of the server that was chosen.
func (c TailConf) loginURL(s string) string {
	want := "login.tailscale.com"
	if c.Server != "" {
		w, err := url.Parse(c.Server)
		if err != nil {
			return ""
		}
		want = w.Host
	}
	if u, err := url.Parse(s); err != nil || u.Scheme != "https" || u.Host != want || u.User != nil {
		return ""
	}
	return s
}

type homeNet struct {
	Net  string `json:"net"`
	If   string `json:"if"`
	Main bool   `json:"main"` // the one with the way to the internet
}

// homeNets lists the private IPv4 networks at the ports of the NAS.
func homeNets() []homeNet {
	l, main := []homeNet{}, mainIP()
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || !realPort(i.Name) && !strings.HasPrefix(i.Name, "vb-") {
			continue
		}
		as, _ := i.Addrs()
		for _, a := range as {
			p, err := netip.ParsePrefix(a.String())
			if err != nil || !p.Addr().Is4() || !p.Addr().IsPrivate() || p.Bits() > 30 {
				continue
			}
			n := homeNet{p.Masked().String(), strings.TrimPrefix(i.Name, "vb-"), p.Addr().String() == main}
			if k := slices.IndexFunc(l, func(x homeNet) bool { return x.Net == n.Net }); k < 0 {
				l = append(l, n)
			} else {
				l[k].Main = l[k].Main || n.Main
			}
		}
	}
	return l
}

func (c *TailConf) check(old TailConf, nets []homeNet) error {
	c.Server = strings.TrimRight(strings.TrimSpace(c.Server), "/")
	if c.Server != "" {
		u, err := url.Parse(c.Server)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Path != "" || u.User != nil || u.RawQuery != "" || oneLine("網址", c.Server) != nil {
			return errors.New("控制伺服器的網址要像 https://headscale.example.com")
		}
		if u.Host == "login.tailscale.com" || u.Host == "controlplane.tailscale.com" {
			c.Server = ""
		}
	}
	out := []string{}
	for _, r := range c.Routes {
		p, err := netip.ParsePrefix(r)
		if err != nil || !p.Addr().Is4() || p != p.Masked() || !slices.Contains(old.Routes, r) && !slices.ContainsFunc(nets, func(n homeNet) bool { return n.Net == r }) {
			return fmt.Errorf("NAS 沒有接在 %s 這個網段", r)
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	slices.Sort(out)
	c.Routes = out
	return nil
}

// tailForeign finds a Tailscale that somebody installed by hand. Two of them
// cannot share the network of one machine.
func tailForeign() bool {
	_, err := run("systemctl", "is-active", "--quiet", "tailscaled.service")
	return err == nil
}

var errTailForeign = errors.New("這台主機已經另外安裝了 Tailscale，請先移除它（sudo apt remove tailscale），再從這裡開啟")

func saveTail(c TailConf) error {
	tailMu.Lock()
	defer tailMu.Unlock()
	old := view().Tail
	if err := c.check(old, homeNets()); err != nil {
		return err
	}
	if c.On && tailForeign() {
		return errTailForeign
	}
	c.Joined = old.Joined
	if c.Server != old.Server {
		forgetTail()
		c.Joined = false
	}
	if err := update(func(s *State) error { s.Tail = c; return nil }); err != nil {
		return err
	}
	err := applyTail()
	return errors.Join(err, applyFirewall())
}

// applyTail starts or stops the service and gives it the settings. When a
// login is needed, the address for it is in the status afterwards.
func applyTail() error {
	s := view()
	c := s.Tail
	path := unitDir + "/" + tailUnit
	old, _ := os.ReadFile(path)
	if !c.On {
		if len(old) > 0 {
			run("systemctl", "disable", "--now", tailUnit)
			os.Remove(path)
			run("systemctl", "daemon-reload")
		}
		return nil
	}
	if err := os.MkdirAll(tailDir(), 0o700); err != nil {
		return err
	}
	if text := tailUnitFor(s, toolVersion(tailBin())); string(old) != text {
		if err := writeFile(path, text, 0o600); err != nil {
			return err
		}
		if _, err := run("systemctl", "daemon-reload"); err != nil {
			return err
		}
		if _, err := run("systemctl", "enable", tailUnit); err != nil {
			return err
		}
		if len(old) > 0 {
			run("systemctl", "stop", tailUnit)
		}
	}
	if _, err := run("systemctl", "start", tailUnit); err != nil {
		return fmt.Errorf("Tailscale 沒有啟動：%w", err)
	}
	if len(c.Routes) > 0 {
		forwardIP()
	}
	return tailUp(c, false)
}

// forwardIP lets the NAS pass packets on. Docker switches this on as well, and
// its rules only let through what somebody asked for.
func forwardIP() {
	const f = "/proc/sys/net/ipv4/ip_forward"
	if b, _ := os.ReadFile(f); strings.TrimSpace(string(b)) == "0" {
		os.WriteFile(f, []byte("1\n"), 0o644)
	}
}

func tailUp(c TailConf, again bool) error {
	host, _ := os.Hostname()
	args := []string{"up", "--reset", "--timeout=30s", "--hostname=" + host, "--advertise-routes=" + strings.Join(c.Routes, ",")}
	if c.Server != "" {
		args = append(args, "--login-server="+c.Server)
	}
	if again {
		args = append(args, "--force-reauth", "--accept-risk=lose-ssh")
	}
	end := make(chan error, 1)
	go func() { _, err := tailCLI(40*time.Second, args...); end <- err }()
	// It waits for the login, which takes the person longer than this. Once
	// the address for it is there, the service goes on by itself.
	for limit := time.After(35 * time.Second); ; {
		select {
		case err := <-end:
			if err == nil {
				return nil
			}
		case <-limit:
		case <-time.After(700 * time.Millisecond):
			if t, err := tailState(); err != nil || t.AuthURL == "" && t.BackendState != "NeedsMachineAuth" {
				continue
			}
			return nil
		}
		break
	}
	return errors.New("連不上 Tailscale 的控制伺服器，請確認 NAS 能上網" + map[bool]string{true: "，以及控制伺服器的網址"}[c.Server != ""])
}

// tailLogin asks for a new login while the old one may still work.
func tailLogin() error {
	tailMu.Lock()
	defer tailMu.Unlock()
	c := view().Tail
	if !c.On {
		return errors.New("Tailscale 還沒有開啟")
	}
	return tailUp(c, true)
}

// forgetTail logs out and removes the key of this NAS.
func forgetTail() {
	if _, err := os.Stat(tailSock); err == nil {
		tailCLI(20*time.Second, "logout")
	}
	run("systemctl", "stop", tailUnit)
	os.RemoveAll(tailDir())
}

func tailLogout() error {
	tailMu.Lock()
	defer tailMu.Unlock()
	forgetTail()
	if err := update(func(s *State) error { s.Tail = TailConf{Server: s.Tail.Server}; return nil }); err != nil {
		return err
	}
	return errors.Join(applyTail(), applyFirewall())
}

type tailDevice struct {
	Name   string    `json:"name"`
	IP     string    `json:"ip"`
	OS     string    `json:"os"`
	Online bool      `json:"online"`
	Way    string    `json:"way"` // direct, relay; empty: not in use now
	Seen   time.Time `json:"seen"`
}

type tailInfo struct {
	TailConf
	State    string       `json:"state"` // off, starting, login, approve, stopped, up, foreign
	Online   bool         `json:"online"`
	URL      string       `json:"url"`
	Name     string       `json:"name"`
	IPs      []string     `json:"ips"`
	Net      string       `json:"net"`
	Expiry   *time.Time   `json:"expiry"`
	Approved []string     `json:"approved"` // of the routes
	Nets     []homeNet    `json:"nets"`
	Devices  []tailDevice `json:"devices"`
	Health   []string     `json:"health"`
	Version  string       `json:"version"`
}

func tailShown() tailInfo {
	c := view().Tail
	i := tailInfo{TailConf: c, State: "off", Nets: homeNets(), IPs: []string{}, Approved: []string{}, Devices: []tailDevice{}, Health: []string{}}
	if i.Routes == nil {
		i.Routes = []string{}
	}
	if !c.On {
		if tailForeign() {
			i.State = "foreign"
		}
		return i
	}
	i.State = "starting"
	if t, err := tailState(); err == nil {
		i.fill(t)
	}
	i.Version = toolVersion(tailBin())
	return i
}

func (i *tailInfo) fill(t tailStatus) {
	switch t.BackendState {
	case "Running":
		i.State = "up"
	case "NeedsLogin":
		i.State = "login"
	case "NeedsMachineAuth":
		i.State = "approve"
	case "Stopped":
		i.State = "stopped"
	}
	i.URL = i.loginURL(t.AuthURL)
	if t.Health != nil {
		i.Health = t.Health
	}
	if t.CurrentTailnet != nil {
		i.Net = t.CurrentTailnet.Name
	}
	if p := t.Self; p != nil && (i.State == "up" || i.State == "approve") {
		i.Online, i.Name, i.Expiry = p.Online, strings.TrimSuffix(p.DNSName, "."), p.KeyExpiry
		i.IPs = append(i.IPs, p.TailscaleIPs...)
		for _, r := range i.Routes {
			if slices.Contains(p.AllowedIPs, r) {
				i.Approved = append(i.Approved, r)
			}
		}
	}
	for _, p := range t.Peer {
		d := tailDevice{Name: p.HostName, OS: p.OS, Online: p.Online, Seen: p.LastSeen}
		if n, _, ok := strings.Cut(p.DNSName, "."); ok && n != "" {
			d.Name = n // phones say "localhost"
		}
		if len(p.TailscaleIPs) > 0 {
			d.IP = p.TailscaleIPs[0]
		}
		if p.Active && p.CurAddr != "" {
			d.Way = "direct"
		} else if p.Active && p.Relay != "" {
			d.Way = "relay"
		}
		i.Devices = append(i.Devices, d)
	}
	slices.SortFunc(i.Devices, func(a, b tailDevice) int {
		if a.Online != b.Online {
			return map[bool]int{true: -1, false: 1}[a.Online]
		}
		return strings.Compare(a.Name, b.Name)
	})
}

// tailWatch says what has to be known before the way home is gone.
func tailWatch(i tailInfo, now time.Time) (key, msg string) {
	switch {
	case i.State == "login" && i.Joined:
		return "login", "Tailscale 的登入已失效，現在不能從外面連回來。請到「設定」的「從外面連線」重新登入"
	case i.State == "up" && i.Expiry != nil && i.Expiry.Sub(now) < 14*24*time.Hour:
		return "expiry", "Tailscale 的登入會在 " + i.Expiry.Local().Format("1 月 2 日") + " 到期，之後不能從外面連回來。請到「設定」的「從外面連線」重新登入，或在 Tailscale 的管理網頁關閉這台 NAS 的金鑰到期"
	}
	return "", ""
}

func tailLoop() {
	if s := view(); s.Tail.On {
		tailMu.Lock()
		err := applyTail()
		tailMu.Unlock()
		if err != nil {
			alert("tail", "start", "warn", err.Error()+"。會繼續嘗試")
		}
	}
	down := 0
	for {
		time.Sleep(time.Minute)
		if !view().Tail.On || !tailMu.TryLock() {
			continue
		}
		i := tailShown()
		host, _ := os.Hostname()
		switch i.State {
		case "up":
			down = 0
			if len(i.Routes) > 0 {
				forwardIP()
			}
			if !i.Joined {
				update(func(s *State) error { s.Tail.Joined = true; return nil })
				event("info", "NAS 已連上 Tailscale")
			}
			if n, _, _ := strings.Cut(i.Name, "."); n != "" && !strings.HasPrefix(n, strings.ToLower(host)) {
				tailCLI(20*time.Second, "set", "--hostname="+host)
			}
		case "starting", "stopped":
			// Also when somebody stopped the service, or it was not there yet.
			if down++; down%5 == 1 {
				applyTail()
			}
		}
		if k, m := tailWatch(i, time.Now()); k != "" {
			alert("tail", k, "warn", m)
		} else if i.State == "up" && wasAlerted("tail") {
			event("info", "Tailscale 已恢復正常")
		}
		tailMu.Unlock()
	}
}
