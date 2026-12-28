package main

import "testing"

func TestFollow(t *testing.T) {
	port := func(name, mac, addr string) NetIf {
		n := NetIf{Name: name, Kind: "port", Mode: "dhcp", MAC: mac}
		if addr != "" {
			n.Mode, n.Addr = "static", addr
		}
		return n
	}
	c := NetConf{On: true, Ifs: []NetIf{port("a", "1", "10.0.0.1/24"), port("b", "2", ""), {Name: "v", Kind: "vlan", Parent: "a"}, {Name: "bond0", Kind: "bond", Members: []string{"b"}}}}
	if _, ch := c.follow(map[string]string{"a": "1", "b": "2"}); ch {
		t.Error("nothing changed")
	}
	n, ch := c.follow(map[string]string{"x": "1", "b": "2"})
	if !ch || n.Ifs[0].Name != "x" || n.Ifs[2].Parent != "x" || c.Ifs[0].Name != "a" {
		t.Error("moved", n)
	}
	n, _ = c.follow(map[string]string{"b": "1", "a": "2"})
	if n.Ifs[0].Name != "b" || n.Ifs[1].Name != "a" || n.Ifs[3].Members[0] != "a" || c.Ifs[3].Members[0] != "b" {
		t.Error("swapped", n)
	}
	n, _ = c.follow(map[string]string{"z": "9", "b": "2"})
	if n.Ifs[0].Name != "z" || n.Ifs[0].Addr == "" || n.Ifs[0].MAC != "9" {
		t.Error("replaced", n)
	}
	n, _ = c.follow(map[string]string{"a": "1", "b": "2", "c": "3"})
	if len(n.Ifs) != 5 || n.Ifs[4].Name != "c" || n.Ifs[4].Mode != "dhcp" {
		t.Error("new port", n)
	}
	if n, ch = c.follow(map[string]string{"b": "2"}); ch {
		t.Error("a missing port keeps its settings", n)
	}
	// Port a is gone and b has taken over its name.
	n, _ = c.follow(map[string]string{"a": "2"})
	if n.Ifs[1].Name != "a" || n.Ifs[0].Name == "a" {
		t.Error("name taken over", n)
	}
	c.Ifs[0].MAC, c.Ifs[1].MAC = "", ""
	if n, ch = c.follow(map[string]string{"a": "1", "b": "2"}); !ch || n.Ifs[0].Name != "a" || n.Ifs[0].MAC != "1" {
		t.Error("old settings", n)
	}
}
