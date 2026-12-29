package main

import (
	"slices"
	"strings"
	"testing"
)

func TestCheckNet(t *testing.T) {
	for _, c := range []struct {
		a, g, d string
		ok      bool
	}{
		{"192.168.1.10/24", "192.168.1.1", "1.1.1.1, 8.8.8.8", true},
		{"192.168.1.10/24", "", "", true},
		{"192.168.1.10", "192.168.1.1", "", false},
		{"192.168.1.0/24", "", "", false},
		{"192.168.1.10/24", "192.168.2.1", "", false},
		{"192.168.1.10/24", "192.168.1.10", "", false},
		{"192.168.1.10/24", "192.168.1.1", "dns", false},
	} {
		if err := checkNet(c.a, c.g, splitList(c.d)); (err == nil) != c.ok {
			t.Errorf("%v: %v", c, err)
		}
	}
}

func TestPortFirst(t *testing.T) {
	p := []string{"a", "b", "c"}
	if l := portFirst(p, "b"); !slices.Equal(l, []string{"b", "a", "c"}) || !slices.Equal(p, []string{"a", "b", "c"}) {
		t.Error(l, p)
	}
	if l := portFirst(p, ""); !slices.Equal(l, p) {
		t.Error(l)
	}
}

func TestInstallPageNet(t *testing.T) {
	page := func(n rescueNet) string {
		var b strings.Builder
		if err := installPage.Execute(&b, map[string]any{"Net": n, "Busy": false, "Done": false}); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if s := page(rescueNet{}); !strings.Contains(s, `value="auto" checked`) || strings.Contains(s, `value="fixed" checked`) {
		t.Error("automatic is not chosen")
	}
	s := page(rescueNet{Port: "eth0", Addr: "10.0.0.5/24", Gate: "10.0.0.1", DNS: []string{"1.1.1.1"}})
	for _, x := range []string{`value="fixed" checked`, `value="10.0.0.5/24"`, `value="10.0.0.1"`, `value="1.1.1.1 "`} {
		if !strings.Contains(s, x) {
			t.Error("missing", x)
		}
	}
}
