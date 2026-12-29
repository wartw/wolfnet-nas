package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// The network is written as one netplan file. New settings are on trial: when
// nobody confirms them from a browser within two minutes, or the NAS restarts
// before that, the old files come back.

type NetIf struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`    // port, bond, vlan
	Mode    string   `json:"mode"`    // dhcp, static, off
	Addr    string   `json:"addr"`    // 192.168.1.10/24
	Gateway string   `json:"gateway"` // only one interface has one
	Mode6   string   `json:"mode6"`   // auto, static, off
	Addr6   string   `json:"addr6"`
	Gate6   string   `json:"gate6"`
	MTU     int      `json:"mtu"`
	Members []string `json:"members"` // of a bond
	Bond    string   `json:"bond"`    // active-backup, 802.3ad, balance-alb
	Parent  string   `json:"parent"`  // of a VLAN
	VLAN    int      `json:"vlan"`
	Share   bool     `json:"share"` // virtual machines join this network
	WOL     bool     `json:"wol"`   // a magic packet starts the NAS; ports only
	Routes  []Route  `json:"routes"`
	MAC     string   `json:"mac"` // of a port, kept to find it under another name
}

// Route is a way to a network that the gateway does not know.
type Route struct {
	To  string `json:"to"`
	Via string `json:"via"`
}

type NetConf struct {
	On  bool     `json:"on"` // false: Ubuntu's own files are in charge
	Ifs []NetIf  `json:"ifs"`
	DNS []string `json:"dns"`
}

const (
	netplanDir  = "/etc/netplan"
	netplanFile = "/etc/netplan/90-nas.yaml"
	cloudOff    = "/etc/cloud/cloud.cfg.d/99-nas-network.cfg"
	trialTime   = 2 * time.Minute
)

func trialDir() string { return filepath.Join(stateDir, "net-trial") }

var netTrial = struct {
	sync.Mutex
	until time.Time
	timer *time.Timer
}{}

var reIf = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,14}$`)

func (c *NetConf) check(ports []string) error {
	names, used := map[string]string{}, map[string]bool{}
	gate, gate6, work := 0, 0, false
	for i := range c.Ifs {
		n := &c.Ifs[i]
		if !reIf.MatchString(n.Name) || names[n.Name] != "" || n.Name == "lo" {
			return fmt.Errorf("網路介面名稱 %s 不正確或重複", n.Name)
		}
		names[n.Name] = n.Kind
		if n.Kind == "bond" {
			if len(n.Members) < 2 {
				return fmt.Errorf("%s 至少要選兩個網路埠", n.Name)
			}
			if !slices.Contains([]string{"active-backup", "802.3ad", "balance-alb"}, n.Bond) {
				return errors.New("網路埠合併的模式不正確")
			}
			for _, m := range n.Members {
				if !slices.Contains(ports, m) || used[m] {
					return fmt.Errorf("網路埠 %s 不存在或已經合併", m)
				}
				used[m] = true
			}
		}
	}
	for i := range c.Ifs {
		n := &c.Ifs[i]
		switch n.Kind {
		case "port":
			if !slices.Contains(ports, n.Name) {
				return fmt.Errorf("找不到網路埠 %s", n.Name)
			}
		case "bond":
			if slices.Contains(ports, n.Name) {
				return fmt.Errorf("%s 是實體網路埠的名稱", n.Name)
			}
		case "vlan":
			if k := names[n.Parent]; k != "port" && k != "bond" || used[n.Parent] {
				return fmt.Errorf("%s 要接在網路埠或合併的網路埠上", n.Name)
			}
			if n.VLAN < 1 || n.VLAN > 4094 {
				return errors.New("VLAN 編號要在 1 到 4094 之間")
			}
		default:
			return errors.New("網路介面類型不正確")
		}
		if n.MTU != 0 && (n.MTU < 1280 || n.MTU > 9216) {
			return errors.New("MTU 要在 1280 到 9216 之間")
		}
		if used[n.Name] {
			n.Mode, n.Mode6, n.Share = "off", "off", false
		}
		addr := func(a, g string, v6 bool) error {
			p, err := netip.ParsePrefix(a)
			if err != nil || p.Addr().Is6() != v6 || p.Addr().Is4In6() || p.Bits() == 0 {
				return fmt.Errorf("%s 的 IP 要寫成 %s", n.Name, map[bool]string{false: "192.168.1.10/24", true: "2001:db8::10/64"}[v6])
			}
			if !v6 && p.Bits() < 31 && (p.Addr() == p.Masked().Addr() || !p.Contains(p.Addr().Next())) {
				return fmt.Errorf("%s 不能用這個 IP，它代表整個網段或廣播", n.Name)
			}
			if g != "" {
				x, err := netip.ParseAddr(g)
				if err != nil || x.Is6() != v6 || !p.Contains(x) && !x.IsLinkLocalUnicast() || x == p.Addr() {
					return fmt.Errorf("%s 的閘道要和 IP 在同一個網段", n.Name)
				}
			}
			return nil
		}
		for _, r := range n.Routes {
			p, err := netip.ParsePrefix(r.To)
			v, e := netip.ParseAddr(r.Via)
			if err != nil || e != nil || p != p.Masked() || p.Bits() == 0 || p.Addr().Is6() != v.Is6() || v.Zone() != "" {
				return fmt.Errorf("%s 的靜態路由要寫成 10.8.0.0/16 和下一站的 IP", n.Name)
			}
		}
		if n.Kind != "port" {
			n.WOL = false
		}
		switch n.Mode {
		case "static":
			if err := addr(n.Addr, n.Gateway, false); err != nil {
				return err
			}
			if n.Gateway != "" {
				gate++
			}
			work = true
		case "dhcp":
			work = true
		case "off":
		default:
			return errors.New("IPv4 模式不正確")
		}
		switch n.Mode6 {
		case "static":
			if err := addr(n.Addr6, n.Gate6, true); err != nil {
				return err
			}
			if n.Gate6 != "" {
				gate6++
			}
			work = true
		case "auto", "off":
		default:
			return errors.New("IPv6 模式不正確")
		}
	}
	if !work {
		return errors.New("至少要有一個網路介面有 IP，否則會連不上 NAS")
	}
	if gate > 1 || gate6 > 1 {
		return errors.New("只能有一個網路介面設定閘道。多條線路的 iSCSI 不需要閘道")
	}
	for _, d := range c.DNS {
		if _, err := netip.ParseAddr(d); err != nil {
			return fmt.Errorf("DNS 伺服器 %s 要填 IP", d)
		}
	}
	return nil
}

// plan writes netplan's file. JSON is valid YAML, so nothing needs quoting.
func (c NetConf) plan() string {
	eth, bonds, vlans, bridges := map[string]any{}, map[string]any{}, map[string]any{}, map[string]any{}
	member := map[string]bool{}
	for _, n := range c.Ifs {
		for _, m := range n.Members {
			member[m] = true
		}
	}
	for _, n := range c.Ifs {
		o := map[string]any{"optional": true}
		if n.MTU > 0 {
			o["mtu"] = n.MTU
		}
		if !member[n.Name] {
			var addrs, routes []any
			o["dhcp4"] = n.Mode == "dhcp"
			if n.Mode == "static" {
				addrs = append(addrs, n.Addr)
				if n.Gateway != "" {
					routes = append(routes, map[string]any{"to": "default", "via": n.Gateway})
				}
			}
			o["accept-ra"], o["dhcp6"] = n.Mode6 == "auto", n.Mode6 == "auto"
			if n.Mode6 == "off" {
				o["link-local"] = []string{}
			}
			if n.Mode6 == "static" {
				addrs = append(addrs, n.Addr6)
				if n.Gate6 != "" {
					routes = append(routes, map[string]any{"to": "default", "via": n.Gate6})
				}
			}
			for _, r := range n.Routes {
				routes = append(routes, map[string]any{"to": r.To, "via": r.Via})
			}
			if addrs != nil {
				o["addresses"] = addrs
			}
			if routes != nil {
				o["routes"] = routes
			}
			if len(c.DNS) > 0 && (n.Mode != "off" || n.Mode6 != "off") {
				o["nameservers"] = map[string]any{"addresses": c.DNS}
				no := map[string]any{"use-dns": false}
				if n.Mode == "dhcp" {
					o["dhcp4-overrides"] = no
				}
				if n.Mode6 == "auto" {
					o["dhcp6-overrides"] = no
				}
			}
		} else {
			o["dhcp4"], o["dhcp6"], o["accept-ra"], o["link-local"] = false, false, false, []string{}
		}
		if n.Share && !member[n.Name] {
			// The bridge takes over the address, and the hardware address
			// too, so that the router keeps giving the same IP.
			b := o
			b["interfaces"], b["parameters"] = []string{n.Name}, map[string]any{"stp": false, "forward-delay": 0}
			if i, err := net.InterfaceByName(n.Name); err == nil && len(i.HardwareAddr) == 6 {
				b["macaddress"] = i.HardwareAddr.String()
			}
			bridges[bridgeName(n.Name)] = b
			o = map[string]any{"optional": true, "dhcp4": false, "dhcp6": false, "accept-ra": false, "link-local": []string{}}
			if n.MTU > 0 {
				o["mtu"] = n.MTU
			}
		}
		switch n.Kind {
		case "port":
			if n.WOL {
				o["wakeonlan"] = true
			}
			eth[n.Name] = o
		case "bond":
			p := map[string]any{"mode": n.Bond, "mii-monitor-interval": 100}
			if n.Bond == "802.3ad" {
				p["lacp-rate"], p["transmit-hash-policy"] = "fast", "layer3+4"
			}
			o["interfaces"], o["parameters"] = n.Members, p
			bonds[n.Name] = o
		case "vlan":
			o["id"], o["link"] = n.VLAN, n.Parent
			vlans[n.Name] = o
		}
	}
	nw := map[string]any{"version": 2, "renderer": "networkd"}
	for k, m := range map[string]map[string]any{"ethernets": eth, "bonds": bonds, "vlans": vlans, "bridges": bridges} {
		if len(m) > 0 {
			nw[k] = m
		}
	}
	b, _ := json.MarshalIndent(map[string]any{"network": nw}, "", " ")
	return "# Written by nasd. Change the network in the web page.\n" + string(b) + "\n"
}

// bridgeName fits the 15 characters that Linux allows.
func bridgeName(n string) string {
	if len(n) > 12 {
		h := sha1.Sum([]byte(n))
		n = n[:5] + "-" + hex.EncodeToString(h[:3])
	}
	return "vb-" + n
}

// ifNow is the interface that carries the traffic of n: its bridge, when
// virtual machines share it.
func (s State) ifNow(n string) string {
	for _, i := range s.Net.Ifs {
		if i.Name == n && i.Share {
			return bridgeName(n)
		}
	}
	return n
}

// sharedBy names a virtual machine that would lose its network with c.
func (s State) sharedBy(c NetConf) string {
	shared := func(c NetConf, n string) bool {
		return slices.ContainsFunc(c.Ifs, func(i NetIf) bool { return i.Name == n && i.Share })
	}
	for _, v := range s.VMs {
		for _, n := range v.Nics {
			if p, ok := strings.CutPrefix(n.Net, "bridge:"); ok && shared(s.Net, p) && !shared(c, p) {
				return v.Name
			}
		}
	}
	return ""
}

func ports() []string {
	l := []string{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if physicalNIC(i.Name) {
			l = append(l, i.Name)
		}
	}
	slices.Sort(l)
	return l
}

// currentNet guesses the settings in use, as a start for the first change.
func currentNet() NetConf {
	c := NetConf{Ifs: []NetIf{}, DNS: []string{}}
	type route struct{ Dst, Gateway, Dev, Protocol string }
	gw := map[string]route{}
	for _, f := range []string{"-4", "-6"} {
		out, _ := run("ip", "-j", f, "route", "show", "default")
		var l []route
		json.Unmarshal([]byte(out), &l)
		for _, r := range l {
			gw[f+r.Dev] = r
		}
	}
	for _, p := range ports() {
		n := NetIf{Name: p, Kind: "port", Mode: "off", Mode6: "auto"}
		var l []struct {
			AddrInfo []struct {
				Family, Local, Scope string
				Prefixlen            int
				Dynamic              bool
			} `json:"addr_info"`
		}
		out, _ := run("ip", "-j", "addr", "show", "dev", p)
		json.Unmarshal([]byte(out), &l)
		for _, x := range l {
			for _, a := range x.AddrInfo {
				if a.Family != "inet" || a.Scope != "global" || n.Mode != "off" {
					continue
				}
				if n.Mode = "static"; a.Dynamic {
					n.Mode = "dhcp"
				}
				n.Addr, n.Gateway = fmt.Sprintf("%s/%d", a.Local, a.Prefixlen), gw["-4"+p].Gateway
			}
		}
		if n.Mode == "off" {
			n.Mode = "dhcp" // an empty port works as soon as a cable is in
		}
		c.Ifs = append(c.Ifs, n)
	}
	return c
}

// saveNet puts new settings on trial.
func saveNet(c NetConf) error {
	opMu.Lock()
	defer opMu.Unlock()
	netTrial.Lock()
	defer netTrial.Unlock()
	if !netTrial.until.IsZero() {
		return errors.New("上一次的網路設定還沒確認")
	}
	if err := c.check(ports()); err != nil {
		return err
	}
	old := view().Net
	d := trialDir()
	os.RemoveAll(d)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	files, _ := filepath.Glob(netplanDir + "/*.yaml")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if err := writeFile(filepath.Join(d, filepath.Base(f)), string(b), 0o600); err != nil {
			return err
		}
	}
	b, _ := json.Marshal(old)
	if err := writeFile(d+"/state.json", string(b), 0o600); err != nil {
		return err
	}
	fail := func(err error) error { restoreNet(); return err }
	c.On = true
	c.addMACs(macs())
	os.MkdirAll(netplanDir, 0o755)
	for _, f := range files {
		os.Remove(f)
	}
	if err := writeFile(netplanFile, c.plan(), 0o600); err != nil {
		return fail(err)
	}
	if _, err := run("netplan", "generate"); err != nil {
		return fail(fmt.Errorf("系統不接受這個設定，沒有變更：%w", err))
	}
	if err := update(func(s *State) error { s.Net = c; return nil }); err != nil {
		return fail(err)
	}
	netTrial.until = time.Now().Add(trialTime)
	// The answer has to leave before the address changes.
	netTrial.timer = time.AfterFunc(time.Second, func() {
		if _, err := runOpt(cmdOpt{Timeout: time.Minute}, "netplan", "apply"); err != nil {
			event("error", "套用網路設定失敗："+err.Error())
		}
		time.Sleep(trialTime)
		netTrial.Lock()
		defer netTrial.Unlock()
		if !netTrial.until.IsZero() {
			event("warn", "新的網路設定沒有人確認，已改回原本的設定")
			restoreNet()
		}
	})
	return nil
}

// restoreNet goes back to the files from before the trial.
func restoreNet() {
	d := trialDir()
	b, err := os.ReadFile(d + "/state.json")
	if err != nil {
		return
	}
	var old NetConf
	json.Unmarshal(b, &old)
	now, _ := filepath.Glob(netplanDir + "/*.yaml")
	for _, f := range now {
		os.Remove(f)
	}
	saved, _ := filepath.Glob(d + "/*.yaml")
	for _, f := range saved {
		if b, err := os.ReadFile(f); err == nil {
			writeFile(filepath.Join(netplanDir, filepath.Base(f)), string(b), 0o600)
		}
	}
	update(func(s *State) error { s.Net = old; return nil })
	run("netplan", "generate")
	runOpt(cmdOpt{Timeout: time.Minute}, "netplan", "apply")
	os.RemoveAll(d)
	netTrial.until = time.Time{}
}

// keepNet ends the trial.
func keepNet() error {
	netTrial.Lock()
	defer netTrial.Unlock()
	if netTrial.until.IsZero() {
		return errors.New("沒有等待確認的網路設定，可能已經改回原本的設定")
	}
	netTrial.until = time.Time{}
	os.RemoveAll(trialDir())
	if _, err := os.Stat("/etc/cloud/cloud.cfg.d"); err == nil {
		return writeFile(cloudOff, "# Written by nasd\nnetwork: {config: disabled}\n", 0o644)
	}
	return nil
}

func netTrialLeft() int {
	netTrial.Lock()
	defer netTrial.Unlock()
	if netTrial.until.IsZero() {
		return 0
	}
	return max(1, int(time.Until(netTrial.until).Seconds()))
}

// wakeNet runs at start. A trial that a restart interrupted has failed.
func wakeNet() {
	if _, err := os.Stat(trialDir() + "/state.json"); err == nil {
		netTrial.Lock()
		restoreNet()
		netTrial.Unlock()
		event("warn", "新的網路設定在確認前重新開機，已改回原本的設定")
	}
}

// macs gives the address that each port was made with.
func macs() map[string]string {
	m := map[string]string{}
	for _, p := range ports() {
		d := "/sys/class/net/" + p
		if m[p] = sysStr(d + "/bonding_slave/perm_hwaddr"); m[p] == "" { // a bond gives all its ports one address
			m[p] = sysStr(d + "/address")
		}
	}
	return m
}

func (c *NetConf) addMACs(now map[string]string) {
	for i, n := range c.Ifs {
		if c.Ifs[i].MAC = ""; n.Kind == "port" {
			c.Ifs[i].MAC = now[n.Name]
		}
	}
}

// follow finds the ports again after the hardware has changed. Their names
// come from the slot, and a card more in the machine can move the slots.
// Without this the NAS would be out of reach, and nobody can log in to fix it.
func (c NetConf) follow(now map[string]string) (NetConf, bool) {
	c.Ifs = slices.Clone(c.Ifs)
	names, taken := map[string]string{}, map[string]bool{}
	for _, byMAC := range []bool{true, false} {
		for _, n := range c.Ifs {
			if n.Kind != "port" || names[n.Name] != "" {
				continue
			}
			for p, mac := range now {
				if !taken[p] && (byMAC && n.MAC != "" && mac == n.MAC || !byMAC && p == n.Name) {
					names[n.Name], taken[p] = p, true
					break
				}
			}
		}
	}
	lost, fresh := []string{}, []string{}
	for _, n := range c.Ifs {
		if n.Kind == "port" && names[n.Name] == "" {
			lost = append(lost, n.Name)
		}
	}
	for p := range now {
		if !taken[p] {
			fresh = append(fresh, p)
		}
	}
	slices.Sort(fresh)
	if len(lost) == 1 && len(fresh) == 1 { // the card was replaced
		names[lost[0]], fresh = fresh[0], nil
	}
	for _, p := range lost { // its name may belong to another port now
		if names[p] == "" && taken[p] {
			names[p] = p + "-gone"
		}
	}
	changed := len(fresh) > 0
	to := func(p string) string {
		if q := names[p]; q != "" && q != p {
			changed = true
			return q
		}
		return p
	}
	for i := range c.Ifs {
		n := &c.Ifs[i]
		if n.Kind == "port" {
			n.Name = to(n.Name)
			if m := now[n.Name]; m != "" && m != n.MAC {
				n.MAC, changed = m, true
			}
		}
		n.Members = slices.Clone(n.Members)
		for j := range n.Members {
			n.Members[j] = to(n.Members[j])
		}
		if n.Parent != "" {
			n.Parent = to(n.Parent)
		}
	}
	for _, p := range fresh {
		c.Ifs = append(c.Ifs, NetIf{Name: p, Kind: "port", Mode: "dhcp", Mode6: "auto", MAC: now[p]})
	}
	return c, changed
}

func followNet() {
	old := view().Net
	if !old.On {
		return
	}
	c, changed := old.follow(macs())
	if !changed {
		return
	}
	var err error
	if c.plan() != old.plan() {
		if err = writeFile(netplanFile, c.plan(), 0o600); err == nil {
			_, err = runOpt(cmdOpt{Timeout: time.Minute}, "netplan", "apply")
		}
		event("warn", "網路埠的名稱或數量變了，已自動調整網路設定")
	}
	if err == nil {
		err = update(func(s *State) error { s.Net = c; return nil })
	}
	if err != nil {
		event("error", "調整網路設定失敗："+err.Error())
	}
}

func netReset() string { return filepath.Join(stateDir, "net-reset") }

// resetNet does what someone asked for at the screen of the NAS.
func resetNet() {
	if _, err := os.Stat(netReset()); err != nil {
		return
	}
	os.Remove(netReset())
	c := NetConf{On: true}
	for _, p := range ports() {
		c.Ifs = append(c.Ifs, NetIf{Name: p, Kind: "port", Mode: "dhcp", Mode6: "auto"})
	}
	if len(c.Ifs) == 0 {
		return
	}
	old, _ := filepath.Glob(netplanDir + "/*.yaml")
	for _, f := range old {
		os.Remove(f)
	}
	err := writeFile(netplanFile, c.plan(), 0o600)
	if err == nil {
		err = update(func(s *State) error { s.Net = c; return nil })
	}
	if err == nil {
		_, err = runOpt(cmdOpt{Timeout: time.Minute}, "netplan", "apply")
	}
	if err != nil {
		event("error", "把網路改回自動取得失敗："+err.Error())
	}
}

// ---- time ----

type TimeConf struct {
	Zone string   `json:"zone"`
	NTP  bool     `json:"ntp"`
	Srv  []string `json:"servers"`
}

var reServer = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.:-]{0,251}[A-Za-z0-9])?$`)

func timeInfo() map[string]any {
	// The time service restarts itself now and then and does not answer meanwhile.
	m := map[string]string{}
	for range 4 {
		out, err := run("timedatectl", "show")
		if err == nil {
			for _, l := range strings.Split(out, "\n") {
				k, v, _ := strings.Cut(l, "=")
				m[k] = strings.TrimSpace(v)
			}
			break
		}
		time.Sleep(time.Second)
	}
	return map[string]any{"zone": m["Timezone"], "ntp": m["NTP"] == "yes", "synced": m["NTPSynchronized"] == "yes",
		"servers": append([]string{}, view().NTP...), "now": time.Now().Format("2006-01-02T15:04:05")}
}

func zones() []string {
	out, _ := run("timedatectl", "list-timezones")
	return strings.Fields(out)
}

func saveTime(c TimeConf, set string) error {
	opMu.Lock()
	defer opMu.Unlock()
	if !slices.Contains(zones(), c.Zone) {
		return errors.New("沒有這個時區")
	}
	loc, err := time.LoadLocation(c.Zone)
	if err != nil {
		return err
	}
	for _, h := range c.Srv {
		if !reServer.MatchString(h) {
			return fmt.Errorf("時間伺服器 %s 不正確", h)
		}
	}
	if set != "" && !c.NTP {
		if _, err := time.ParseInLocation("2006-01-02T15:04", set, loc); err != nil {
			return errors.New("日期或時間不正確")
		}
	}
	if err := steps(func(string) {}, []string{"timedatectl", "set-timezone", c.Zone}); err != nil {
		return err
	}
	time.Local = loc // schedules follow at once
	if err := writeNTP(c.Srv); err != nil {
		return err
	}
	if err := steps(func(string) {}, []string{"timedatectl", "set-ntp", map[bool]string{true: "true", false: "false"}[c.NTP]}); err != nil {
		return err
	}
	if set != "" && !c.NTP {
		if err := steps(func(string) {}, []string{"timedatectl", "set-time", strings.Replace(set, "T", " ", 1) + ":00"}); err != nil {
			return err
		}
	}
	setAlarm(view().Sys.Power) // the next start is at another moment now
	return update(func(s *State) error { s.NTP = c.Srv; return nil })
}

// writeNTP serves systemd-timesyncd (24.04) and chrony (new in 26.04).
func writeNTP(srv []string) error {
	if _, err := os.Stat("/etc/chrony/sources.d"); err == nil {
		b := ""
		for _, h := range srv {
			b += "server " + h + " iburst\n"
		}
		if err := writeFile("/etc/chrony/sources.d/nas.sources", b, 0o644); err != nil {
			return err
		}
		run("chronyc", "reload", "sources")
		return nil
	}
	os.MkdirAll("/etc/systemd/timesyncd.conf.d", 0o755)
	b := "# Written by nasd\n[Time]\n"
	if len(srv) > 0 {
		b += "NTP=" + strings.Join(srv, " ") + "\n"
	}
	if err := writeFile("/etc/systemd/timesyncd.conf.d/nas.conf", b, 0o644); err != nil {
		return err
	}
	run("systemctl", "try-restart", "systemd-timesyncd")
	return nil
}
