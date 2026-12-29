package main

import (
	"bytes"
	"encoding/binary"
	"encoding/xml"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/bpf"
	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/sys/unix"
)

/*
Can this NAS be reached from the internet at all? Asking a web site for "my
address" does not tell: with a provider that shares one address between many
customers (CGNAT) the answer is an address, but nobody can open a port on it.
What decides is the address that the router itself holds, so the router is
asked, with NAT-PMP and UPnP. Both only read; no port is opened.
*/

type Reach struct {
	// V4: port    a port of the NAS holds a public address
	//     router  the router holds one: open a port there
	//     shared  the provider shares an address between customers
	//     likely  the same, but only guessed from the way out
	//     nested  the router holds a private one: another router is above it
	//     none    the router says that it has none; many do so instead of the two before
	//     unsure  nobody could tell
	//     offline no internet
	V4      string    `json:"v4"`
	V6      string    `json:"v6"`      // a public address of the NAS that works
	Outside string    `json:"outside"` // what a web site sees
	Router  string    `json:"router"`  // what the router says it has
	At      time.Time `json:"at"`
}

var reach = struct {
	sync.Mutex
	r Reach
}{}

func judgeReach(own []portIP, router, outside netip.Addr, hops []netip.Addr) string {
	if slices.ContainsFunc(own, func(p portIP) bool { return p.Public && p.IP.Is4() }) {
		return "port"
	}
	cg := netip.MustParsePrefix("100.64.0.0/10")
	switch {
	case router.IsValid() && isPublic(router):
		if outside.IsValid() && outside != router {
			return "unsure" // several lines, or a VPN in the router
		}
		return "router"
	case router.IsValid() && cg.Contains(router):
		return "shared"
	case router.IsValid() && router.IsPrivate():
		return "nested"
	case slices.ContainsFunc(hops, cg.Contains):
		return "likely"
	case router == noneIP && outside.IsValid():
		return "none"
	case !outside.IsValid() && len(hops) == 0:
		return "offline"
	}
	return "unsure"
}

// checkReach takes a few seconds, so the answer is kept for a while.
func checkReach(again bool) Reach {
	reach.Lock()
	defer reach.Unlock()
	if !again && time.Since(reach.r.At) < 10*time.Minute {
		return reach.r
	}
	own := portIPs()
	var router, outside, out6 netip.Addr
	var hops []netip.Addr
	var wg sync.WaitGroup
	for _, f := range []func(){
		func() { router = routerIP(gateway4()) },
		func() { hops = firstHops(3) },
		func() {
			if view().Sys.Proxy == "" { // or it is the address of the proxy
				if s, err := publicIP(false); err == nil {
					outside, _ = netip.ParseAddr(s)
				}
			}
		},
		func() {
			if slices.ContainsFunc(own, func(p portIP) bool { return p.Public && p.IP.Is6() }) && view().Sys.Proxy == "" {
				if s, err := publicIP(true); err == nil {
					out6, _ = netip.ParseAddr(s)
				}
			}
		},
	} {
		wg.Go(f)
	}
	wg.Wait()
	r := Reach{V4: judgeReach(own, router, outside, hops), At: time.Now()}
	if outside.IsValid() {
		r.Outside = outside.String()
	}
	if router.IsValid() && router != noneIP {
		r.Router = router.String()
	}
	if out6.IsValid() { // it can be a temporary one; a lasting one is of use
		for _, p := range own {
			if p.Public && p.IP.Is6() && (r.V6 == "" || p.IP == out6) {
				r.V6 = p.IP.String()
			}
		}
	}
	reach.r = r
	return r
}

// gateway4 reads the router from the table of the kernel.
func gateway4() netip.Addr {
	b, _ := os.ReadFile("/proc/net/route")
	return parseGateway(string(b))
}

func parseGateway(s string) (gw netip.Addr) {
	best := ^uint32(0)
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) < 8 || f[1] != "00000000" || f[7] != "00000000" || len(f[2]) != 8 || !realPort(f[0]) && !strings.HasPrefix(f[0], "vb-") {
			continue
		}
		var g, m uint32
		if !scanHex(f[2], &g) || !scanDec(f[6], &m) || g == 0 || m >= best {
			continue
		}
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], g)
		gw, best = netip.AddrFrom4(b), m
	}
	return
}

func scanHex(s string, v *uint32) bool {
	for _, c := range []byte(strings.ToLower(s)) {
		i := strings.IndexByte("0123456789abcdef", c)
		if i < 0 {
			return false
		}
		*v = *v<<4 | uint32(i)
	}
	return true
}

func scanDec(s string, v *uint32) bool {
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return false
		}
		*v = *v*10 + uint32(c-'0')
	}
	return s != ""
}

// noneIP is the answer of a router that has no address to give away.
var noneIP = netip.IPv4Unspecified()

// routerIP asks the router for the address on its other side.
func routerIP(gw netip.Addr) netip.Addr {
	if !gw.IsValid() || isPublic(gw) {
		return netip.Addr{}
	}
	a := natPMP(netip.AddrPortFrom(gw, 5351))
	if !a.IsValid() || a == noneIP {
		if b, err := upnpIP(gw, 1900); err == nil {
			a = b
		}
	}
	return a
}

func natPMP(to netip.AddrPort) netip.Addr {
	c, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(to))
	if err != nil {
		return netip.Addr{}
	}
	defer c.Close()
	b := make([]byte, 64)
	for _, wait := range []time.Duration{250, 500, 750} {
		c.Write([]byte{0, 0})
		c.SetReadDeadline(time.Now().Add(wait * time.Millisecond))
		if n, err := c.Read(b); err == nil {
			if n >= 12 && b[0] == 0 && b[1] == 128 && b[2] == 0 {
				switch b[3] {
				case 0:
					return netip.AddrFrom4([4]byte(b[8:12]))
				case 3: // "network failure"
					return noneIP
				}
			}
			return netip.Addr{}
		}
	}
	return netip.Addr{}
}

var lanClient = &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// upnpIP finds the description of the router and asks its WAN service. Only
// answers and addresses of the router itself count: anybody at home could
// send one.
func upnpIP(gw netip.Addr, port uint16) (netip.Addr, error) {
	no := netip.Addr{}
	c, err := net.ListenUDP("udp4", nil)
	if err != nil {
		return no, err
	}
	defer c.Close()
	for _, to := range []netip.AddrPort{netip.AddrPortFrom(gw, port), netip.MustParseAddrPort("239.255.255.250:1900")} {
		for _, st := range []string{"urn:schemas-upnp-org:device:InternetGatewayDevice:1", "urn:schemas-upnp-org:device:InternetGatewayDevice:2", "upnp:rootdevice"} {
			c.WriteToUDPAddrPort([]byte("M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\nST: "+st+"\r\n\r\n"), to)
		}
	}
	c.SetReadDeadline(time.Now().Add(2500 * time.Millisecond))
	b, seen := make([]byte, 4096), map[string]bool{}
	for {
		n, from, err := c.ReadFromUDPAddrPort(b)
		if err != nil {
			return no, errors.New("路由器沒有回答")
		}
		if from.Addr().Unmap() != gw {
			continue
		}
		loc := ssdpLocation(string(b[:n]))
		if loc == "" || seen[loc] || len(seen) > 5 {
			continue
		}
		seen[loc] = true
		if a, err := upnpAsk(loc, gw); err == nil {
			return a, nil
		}
	}
}

func ssdpLocation(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "location") {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

type upnpDevice struct {
	Services []struct {
		Type    string `xml:"serviceType"`
		Control string `xml:"controlURL"`
	} `xml:"serviceList>service"`
	Devices []upnpDevice `xml:"deviceList>device"`
}

// wan lists the services that know the address, those of PPPoE too.
func (d upnpDevice) wan() (l [][2]string) {
	for _, s := range d.Services {
		if t := strings.TrimSpace(s.Type); reWAN.MatchString(t) {
			l = append(l, [2]string{t, strings.TrimSpace(s.Control)})
		}
	}
	for _, x := range d.Devices {
		l = append(l, x.wan()...)
	}
	return
}

var (
	reWAN   = regexp.MustCompile(`^urn:schemas-upnp-org:service:WAN(IP|PPP)Connection:[12]$`)
	reExtIP = regexp.MustCompile(`<NewExternalIPAddress[^>]*>\s*([0-9.]*)\s*</NewExternalIPAddress>`)
)

func upnpAsk(loc string, gw netip.Addr) (netip.Addr, error) {
	no := netip.Addr{}
	base, err := url.Parse(loc)
	if err != nil || base.Scheme != "http" || base.Hostname() != gw.String() {
		return no, errors.New("不是路由器的網址")
	}
	r, err := lanClient.Get(loc)
	if err != nil {
		return no, err
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
	r.Body.Close()
	if err != nil {
		return no, err
	}
	var x struct {
		Device upnpDevice `xml:"device"`
	}
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict = false
	d.CharsetReader = func(_ string, r io.Reader) (io.Reader, error) { return r, nil }
	if err := d.Decode(&x); err != nil {
		return no, err
	}
	none := false
	for _, s := range x.Device.wan() {
		u, err := base.Parse(s[1])
		if err != nil || u.Scheme != "http" || u.Hostname() != gw.String() {
			continue
		}
		q, err := http.NewRequest("POST", u.String(), strings.NewReader(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body><u:GetExternalIPAddress xmlns:u="`+s[0]+`"></u:GetExternalIPAddress></s:Body></s:Envelope>`))
		if err != nil {
			continue
		}
		q.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
		q.Header.Set("SOAPAction", `"`+s[0]+`#GetExternalIPAddress"`)
		p, err := lanClient.Do(q)
		if err != nil {
			continue
		}
		b, _ := io.ReadAll(io.LimitReader(p.Body, 64<<10))
		p.Body.Close()
		if m := reExtIP.FindSubmatch(b); m != nil && p.StatusCode == 200 {
			if len(m[1]) == 0 {
				none = true
			} else if a, err := netip.ParseAddr(string(m[1])); err == nil && a != noneIP {
				return a, nil
			} else {
				none = none || a == noneIP
			}
		}
	}
	if none {
		return noneIP, nil
	}
	return no, errors.New("路由器不知道自己的對外 IP")
}

// firstHops names the routers on the way out, like traceroute does. It listens
// in front of the firewall: Tailscale drops what comes from the shared
// addresses of a provider, and those are just the ones to look for.
func firstHops(n int) []netip.Addr {
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, int(ethIP<<8|ethIP>>8))
	if err != nil {
		return nil
	}
	defer unix.Close(fd)
	// Only ICMP, or a busy NAS would drown it.
	if p, err := bpf.Assemble([]bpf.Instruction{bpf.LoadAbsolute{Off: 9, Size: 1}, bpf.JumpIf{Cond: bpf.JumpEqual, Val: 1, SkipFalse: 1}, bpf.RetConstant{Val: 1500}, bpf.RetConstant{Val: 0}}); err == nil {
		l := []unix.SockFilter{}
		for _, x := range p {
			l = append(l, unix.SockFilter{Code: x.Op, Jt: x.Jt, Jf: x.Jf, K: x.K})
		}
		unix.SetsockoptSockFprog(fd, unix.SOL_SOCKET, unix.SO_ATTACH_FILTER, &unix.SockFprog{Len: uint16(len(l)), Filter: &l[0]})
	}
	c, err := icmp.ListenPacket("ip4:icmp", "0.0.0.0")
	if err != nil {
		return nil
	}
	defer c.Close()
	id := os.Getpid() & 0xffff
	for ttl := 1; ttl <= n; ttl++ {
		m := icmp.Message{Type: ipv4.ICMPTypeEcho, Body: &icmp.Echo{ID: id, Seq: ttl, Data: []byte("nasd")}}
		b, _ := m.Marshal(nil)
		c.IPv4PacketConn().SetTTL(ttl)
		c.WriteTo(b, &net.IPAddr{IP: net.IPv4(1, 1, 1, 1)})
	}
	at, b := make([]netip.Addr, n), make([]byte, 1500)
	for end := time.Now().Add(2 * time.Second); time.Until(end) > 0; {
		tv := unix.NsecToTimeval(int64(max(time.Until(end), time.Millisecond)))
		unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv)
		k, _, err := unix.Recvfrom(fd, b, 0)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			break
		}
		if ttl, a := hopOf(b[:k], id); ttl >= 1 && ttl <= n {
			at[ttl-1] = a
		}
	}
	return slices.DeleteFunc(at, func(a netip.Addr) bool { return !a.IsValid() })
}

const ethIP = 0x0800

// hopOf reads which of our packets ran out, and where.
func hopOf(b []byte, id int) (int, netip.Addr) {
	if len(b) < 20 || b[0]>>4 != 4 || b[9] != 1 {
		return 0, netip.Addr{}
	}
	h := int(b[0]&15) * 4
	if len(b) < h+8+20 || b[h] != 11 {
		return 0, netip.Addr{}
	}
	p := b[h+8:] // the start of the packet that ran out: IP header, then ours
	k := int(p[0]&15) * 4
	if len(p) < k+8 || p[9] != 1 || int(binary.BigEndian.Uint16(p[k+4:])) != id {
		return 0, netip.Addr{}
	}
	return int(binary.BigEndian.Uint16(p[k+6:])), netip.AddrFrom4([4]byte(b[12:16]))
}
