package main

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
)

// Which address a DDNS name gets. A NAS can have several network ports, and one
// of them can hold a public address while the others are on a private network.

type portIP struct {
	If     string     `json:"if"`
	IP     netip.Addr `json:"ip"`
	Public bool       `json:"public"`
}

// notPublic are ranges that the netip functions count as global.
var notPublic = prefixes([]string{"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001:db8::/32", "2002::/16", "3fff::/20"})

func isPublic(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsGlobalUnicast() && !a.IsPrivate() && (a.Is4() || a.As16()[0]>>5 == 1) && !slices.ContainsFunc(notPublic, func(p netip.Prefix) bool { return p.Contains(a) })
}

// realPort is false for the ports that Docker, the virtual machines and Tailscale make.
func realPort(n string) bool {
	return n != "lo" && n != "docker0" && !slices.ContainsFunc([]string{"veth", "br-", "vnet", "virbr", "vb-", "macvtap", "tailscale"}, func(p string) bool { return strings.HasPrefix(n, p) })
}

// portIPs lists the addresses of the network ports.
func portIPs() []portIP {
	b, _ := os.ReadFile("/proc/net/if_inet6")
	short := shortLived(string(b))
	l := []portIP{}
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || !realPort(i.Name) {
			continue
		}
		as, _ := i.Addrs()
		for _, x := range as {
			n, ok := x.(*net.IPNet)
			if !ok {
				continue
			}
			a, ok := netip.AddrFromSlice(n.IP)
			if a = a.Unmap(); ok && a.IsGlobalUnicast() && !short[a] {
				l = append(l, portIP{i.Name, a, isPublic(a)})
			}
		}
	}
	return l
}

// shortLived reads the IPv6 addresses that go away by themselves (temporary,
// deprecated) or do not work (tentative, duplicate).
func shortLived(s string) map[netip.Addr]bool {
	m := map[netip.Addr]bool{}
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) < 6 || len(f[0]) != 32 || len(f[4]) != 2 {
			continue
		}
		p := []string{}
		for i := 0; i < 32; i += 4 {
			p = append(p, f[0][i:i+4])
		}
		var flags byte
		for _, c := range []byte(f[4]) {
			flags = flags<<4 | byte(strings.IndexByte("0123456789abcdef", c))
		}
		if a, err := netip.ParseAddr(strings.Join(p, ":")); err == nil && flags&(0x01|0x08|0x20|0x40) != 0 {
			m[a] = true
		}
	}
	return m
}

// pickIPs lists the addresses for from:
//
//	""        every public address of all ports; none: then the web is asked
//	"if:eno1" every public address of this port
//	"ip:..."  this address, while a port has it
func pickIPs(l []portIP, from string, v6 bool) ([]string, error) {
	kind, v, _ := strings.Cut(from, ":")
	if a, err := netip.ParseAddr(v); kind == "ip" && err == nil && a.Is6() != v6 {
		kind = "" // the other kind of address is found by itself
	}
	out := []string{}
	for _, x := range l {
		if x.Public && x.IP.Is6() == v6 && (kind != "if" || x.If == v) && (kind != "ip" || x.IP.String() == v) && !slices.Contains(out, x.IP.String()) {
			out = append(out, x.IP.String())
		}
	}
	slices.Sort(out)
	if len(out) == 0 {
		switch kind {
		case "if":
			return nil, errors.New("網卡 " + v + " 沒有公開的 " + map[bool]string{false: "IPv4", true: "IPv6"}[v6] + " 位址")
		case "ip":
			return nil, errors.New("網卡上已經沒有 " + v + " 這個位址")
		}
	}
	return out, nil
}

// ours lists the addresses in records that this entry made.
func (d DDNS) ours() []string {
	l := slices.Clone(d.Own)
	for _, x := range strings.Split(d.Last4+","+d.Last6, ",") {
		if x != "" && !slices.Contains(l, x) {
			l = append(l, x)
		}
	}
	return l
}

// planRecords compares the records of a name with the addresses it should have.
// change and drop hold positions in have. Records with an address that is not
// ours belong to someone else and stay, except a single one at the first run:
// that is the name that the user wants to keep up to date.
func planRecords(have, want, ours []string) (change map[int]string, add []string, drop []int) {
	change = map[int]string{}
	for _, ip := range want {
		if !slices.Contains(have, ip) {
			add = append(add, ip)
		}
	}
	for i, ip := range have {
		if slices.Contains(want, ip) || !slices.Contains(ours, ip) && (len(ours) > 0 || len(have) > 1) {
			continue
		}
		if len(add) > 0 {
			change[i], add = add[0], add[1:]
		} else {
			drop = append(drop, i)
		}
	}
	return
}

func checkFrom(from string) error {
	kind, v, _ := strings.Cut(from, ":")
	switch kind {
	case "", "web":
		if v == "" {
			return nil
		}
	case "if":
		if v != "" && len(v) < 16 && !strings.ContainsAny(v, " /\t\n") {
			return nil
		}
	case "ip":
		if a, err := netip.ParseAddr(v); err == nil && isPublic(a) {
			return nil
		}
		return errors.New("這是內網 IP，網際網路連不到，不能用在 DDNS")
	}
	return errors.New("IP 來源不正確")
}
