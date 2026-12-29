package main

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// The network of the installer and of the rescue stick. It comes from DHCP, or
// is typed in on the screen when nothing answers, so that the page works.

// rescueNet is the fixed address set on the screen. Port "" means DHCP.
type rescueNet struct {
	Port, Addr, Gate string
	DNS              []string
}

func (r *rescue) fixedNet() rescueNet {
	r.lmu.Lock()
	defer r.lmu.Unlock()
	return r.net
}

// network asks for an address on every port, in the background.
func (r *rescue) network() {
	if r.dhcpStop != nil {
		r.dhcpStop()
		<-r.dhcpDone
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.dhcpStop, r.dhcpDone = stop, done
	var wg sync.WaitGroup
	for _, p := range netPorts() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			exec.CommandContext(ctx, "ipconfig", "-c", "dhcp", "-t", "60", "-d", p).Run()
		}()
	}
	go func() { wg.Wait(); close(done) }()
}

// waitNet gives DHCP some time, because the screen is there before the address.
func (r *rescue) waitNet(max time.Duration) bool {
	end := time.Now().Add(max)
	for said := false; ; time.Sleep(500 * time.Millisecond) {
		if len(addrs()) > 0 {
			return true
		}
		over := time.Now().After(end)
		select {
		case <-r.dhcpDone:
			over = true
		default:
		}
		if over {
			return len(addrs()) > 0
		}
		if !said {
			fmt.Println("  Waiting for an IP address from the network (DHCP), up to 30 seconds ...")
			said = true
		}
	}
}

// showNet prints where the page is. Without an address it asks for a fixed one.
func (r *rescue) showNet(ask func(string) string) {
	for !r.waitNet(30 * time.Second) {
		fmt.Println("\n  No IP address: nothing answered DHCP. Set a fixed one to use a browser.")
		switch a := ask("  IP address like 192.168.1.10/24, D to try DHCP again, Enter to go on without: "); strings.ToLower(a) {
		case "":
			fmt.Println("\n  No network. Only this screen can be used.")
			return
		case "d":
			r.network()
		default:
			r.askNet(ask, a)
		}
	}
	for _, a := range addrs() {
		fmt.Printf("  Open in a browser:  https://%s:5001\n", a)
	}
}

// askNet sets the fixed address a, or asks for it.
func (r *rescue) askNet(ask func(string) string, a string) {
	if a == "" {
		if a = ask("  IP address, like 192.168.1.10/24: "); a == "" {
			return
		}
	}
	n := rescueNet{Addr: a, Gate: ask("  Gateway: ")}
	n.DNS = splitList(ask("  DNS servers: "))
	if checkNet(n.Addr, n.Gate, n.DNS) != nil {
		fmt.Println("  This does not fit together. Check the address, gateway and DNS.")
		return
	}
	ports := netPorts()
	if len(ports) == 0 {
		fmt.Println("  No network port found.")
		return
	}
	n.Port = ports[0]
	if len(ports) > 1 {
		for i, p := range ports {
			cable := "no cable"
			if sysStr("/sys/class/net/"+p+"/carrier") == "1" {
				cable = "cable"
			}
			fmt.Printf("    %d  %-12s %s  %s\n", i+1, p, sysStr("/sys/class/net/"+p+"/address"), cable)
		}
		i := 1
		fmt.Sscan(ask("  Which port? Enter for 1: "), &i)
		if i < 1 || i > len(ports) {
			return
		}
		n.Port = ports[i-1]
	}
	if err := r.setNet(n); err != nil {
		fmt.Println("  FAILED:", consoleErr(err))
		return
	}
	fmt.Println()
}

func (r *rescue) setNet(n rescueNet) error {
	if r.dhcpStop != nil { // a late answer must not replace it
		r.dhcpStop()
		<-r.dhcpDone
	}
	for _, p := range netPorts() {
		run("ip", "addr", "flush", "dev", p)
	}
	run("ip", "route", "del", "default")
	if err := steps(func(string) {}, []string{"ip", "link", "set", n.Port, "up"}, []string{"ip", "addr", "add", n.Addr, "dev", n.Port}); err != nil {
		return err
	}
	if n.Gate != "" {
		if _, err := run("ip", "route", "add", "default", "via", n.Gate, "dev", n.Port); err != nil {
			return err
		}
	}
	r.lmu.Lock()
	r.net = n
	r.lmu.Unlock()
	return nil
}

func splitList(s string) []string {
	return strings.FieldsFunc(s, func(c rune) bool { return c == ' ' || c == ',' })
}

func checkNet(addr, gate string, dns []string) error {
	a, err := netip.ParsePrefix(addr)
	if err != nil || !a.Addr().Is4() || a.Bits() < 8 || a.Bits() > 30 || a.Addr() == a.Masked().Addr() {
		return errors.New("IP 要包含子網路長度，例如 192.168.1.10/24")
	}
	if gate != "" {
		if g, err := netip.ParseAddr(gate); err != nil || !a.Contains(g) || g == a.Addr() {
			return errors.New("閘道不正確，要和 IP 在同一個網段")
		}
	}
	for _, d := range dns {
		if _, err := netip.ParseAddr(d); err != nil {
			return errors.New("DNS 伺服器不正確：" + d)
		}
	}
	return nil
}

// portFirst puts the port chosen on the screen first, where a fixed address goes.
func portFirst(ports []string, p string) []string {
	i := slices.Index(ports, p)
	if i < 0 {
		return ports
	}
	return append([]string{p}, slices.Delete(slices.Clone(ports), i, i+1)...)
}
