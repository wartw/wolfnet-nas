package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNetCheckAndPlan(t *testing.T) {
	ports := []string{"eth0", "eth1", "eth2"}
	ok := NetConf{DNS: []string{"1.1.1.1"}, Ifs: []NetIf{
		{Name: "eth0", Kind: "port", Mode: "dhcp", Mode6: "auto"}, {Name: "eth1", Kind: "port", Mode: "static", Addr: "10.0.0.2/24", Mode6: "auto"}, {Name: "eth2", Kind: "port", Mode: "off", Mode6: "off"},
		{Name: "bond0", Kind: "bond", Members: []string{"eth0", "eth2"}, Bond: "802.3ad", Mode: "static", Addr: "192.168.1.5/24", Gateway: "192.168.1.1", Mode6: "auto"},
		{Name: "bond0.20", Kind: "vlan", Parent: "bond0", VLAN: 20, Mode: "dhcp", Mode6: "off"}}}
	if err := ok.check(ports); err != nil {
		t.Fatal(err)
	}
	if ok.Ifs[0].Mode != "off" {
		t.Error("a member of a bond kept its address")
	}
	_, js, _ := strings.Cut(ok.plan(), "\n")
	var p struct {
		Network struct {
			Ethernets, Bonds, Vlans map[string]map[string]any
		}
	}
	if err := json.Unmarshal([]byte(js), &p); err != nil {
		t.Fatal(err)
	}
	if p.Network.Bonds["bond0"]["addresses"].([]any)[0] != "192.168.1.5/24" || p.Network.Ethernets["eth0"]["dhcp4"] != false || p.Network.Vlans["bond0.20"]["id"].(float64) != 20 {
		t.Error(js)
	}
	for name, c := range map[string]NetConf{
		"nothing works":     {Ifs: []NetIf{{Name: "eth0", Kind: "port", Mode: "off", Mode6: "auto"}}},
		"gateway elsewhere": {Ifs: []NetIf{{Name: "eth0", Kind: "port", Mode: "static", Addr: "10.0.0.2/24", Gateway: "10.0.1.1", Mode6: "off"}}},
		"network address":   {Ifs: []NetIf{{Name: "eth0", Kind: "port", Mode: "static", Addr: "10.0.0.0/24", Mode6: "off"}}},
		"broadcast address": {Ifs: []NetIf{{Name: "eth0", Kind: "port", Mode: "static", Addr: "10.0.0.255/24", Mode6: "off"}}},
		"no length":         {Ifs: []NetIf{{Name: "eth0", Kind: "port", Mode: "static", Addr: "10.0.0.2", Mode6: "off"}}},
		"strange port":      {Ifs: []NetIf{{Name: "eth9", Kind: "port", Mode: "dhcp", Mode6: "off"}}},
		"two gateways":      {Ifs: []NetIf{{Name: "eth0", Kind: "port", Mode: "static", Addr: "10.0.0.2/24", Gateway: "10.0.0.1", Mode6: "off"}, {Name: "eth1", Kind: "port", Mode: "static", Addr: "10.0.1.2/24", Gateway: "10.0.1.1", Mode6: "off"}}},
		"vlan on a member":  {Ifs: []NetIf{{Name: "eth0", Kind: "port", Mode: "off", Mode6: "off"}, {Name: "bond0", Kind: "bond", Members: []string{"eth0", "eth1"}, Bond: "active-backup", Mode: "dhcp", Mode6: "off"}, {Name: "v", Kind: "vlan", Parent: "eth0", VLAN: 3, Mode: "dhcp", Mode6: "off"}}},
	} {
		if c.check(ports) == nil {
			t.Error("accepted:", name)
		}
	}
}

func TestRights(t *testing.T) {
	s := State{Everyone: map[string]string{"ftp": "deny"}, Groups: []Group{{Name: "a", Access: map[string]string{"smb": "deny", "ftp": "allow"}}, {Name: "b", Access: map[string]string{"smb": "allow"}, Manage: []string{"users"}}}}
	for _, c := range []struct {
		u    User
		what string
		ok   bool
	}{
		{User{}, "smb", true}, {User{}, "ftp", false},
		{User{Groups: []string{"a"}}, "ftp", true}, {User{Groups: []string{"a", "b"}}, "smb", false},
		{User{Groups: []string{"a"}, Access: map[string]string{"smb": "allow"}}, "smb", true},
		{User{Admin: true, Groups: []string{"a"}}, "smb", true},
	} {
		if s.mayUse(&c.u, c.what) != c.ok {
			t.Errorf("%+v %s", c.u, c.what)
		}
	}
	m := User{Groups: []string{"b"}}
	for p, ok := range map[string]bool{"GET /api/users": true, "POST /api/users": true, "DELETE /api/users/x": true, "POST /api/groups": false, "POST /api/shares": false,
		"GET /api/shares": false, "POST /api/tasks": false, "POST /api/apps": false, "GET /api/journal": false, "POST /api/everyone": false, "GET /api/users/x/y": false} {
		method, path, _ := strings.Cut(p, " ")
		if s.allowed(&m, method, path) != ok {
			t.Error(p)
		}
	}
}

func TestRenameUserEverywhere(t *testing.T) {
	s := State{Users: []User{{Name: "bob"}}, Shares: []Share{{Perms: map[string]string{"u:bob": "rw", "u:bobby": "ro"}, NFS: []NFSRule{{MapUser: "bob"}}, Lock: LockPolicy{Readers: []string{"u:bob", "g:bob"}}}},
		Links: []Link{{User: "bob"}}, S3: S3Conf{Keys: []S3Key{{User: "bob"}}}, Guard: Guard{Blocked: map[string]int64{"bob": 1}}}
	s.renameUser("bob", "rob")
	b, _ := json.Marshal(s)
	if n := strings.Count(string(b), `bob"`); n != 1 { // only the group of the same name
		t.Errorf("%d left: %s", n, b)
	}
}

func TestCertCheck(t *testing.T) {
	good := func() Cert {
		return Cert{Kind: "acme", Domains: []string{"*.Example.com"}, Email: "a@b.cc", Server: "letsencrypt", Method: "dns", Provider: "cloudflare", Env: map[string]string{"CF_DNS_API_TOKEN": "x"}}
	}
	c := good()
	if err := c.check(); err != nil || c.Domains[0] != "*.example.com" {
		t.Error(err, c.Domains)
	}
	for name, f := range map[string]func(*Cert){
		"wildcard over HTTP": func(c *Cert) { c.Method = "http" }, "runs programs": func(c *Cert) { c.Provider = "exec" }, "option as a domain": func(c *Cert) { c.Domains = []string{"--x.com"} },
		"loader variable": func(c *Cert) { c.Env = map[string]string{"LD_PRELOAD": "x"} }, "lego option": func(c *Cert) { c.Env = map[string]string{"LEGO_DEPLOY_HOOK": "x"} }, "file": func(c *Cert) { c.Env = map[string]string{"CF_API_KEY_FILE": "x"} },
		"server": func(c *Cert) { c.Server = "--x" },
	} {
		c := good()
		f(&c)
		if c.check() == nil {
			t.Error("accepted:", name)
		}
	}
	h := parseDNSHelp("Credentials:\n  - \"A_KEY\":   The key\n  - \"B_KEY\":  Alias to A_KEY\n\nAdditional Configuration:\n  - \"A_TTL\": x\n")
	if len(h) != 1 || h[0]["key"] != "A_KEY" || h[0]["text"] != "The key" {
		t.Error(h)
	}
}

func TestNextRelease(t *testing.T) {
	l := "Dist: noble\nVersion: 24.04.5 LTS\nSupported: 1\n\nDist: resolute\nVersion: 26.04.1 LTS\nSupported: 1\n\nDist: x\nVersion: 28.04 LTS\nSupported: 0\n"
	for now, want := range map[string]string{"24.04": "26.04", "22.04": "24.04", "26.04": ""} {
		if n, _ := nextRelease(l, now); n != want {
			t.Errorf("%s: %q", now, n)
		}
	}
}
