package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestPickIPs(t *testing.T) {
	var l []portIP
	for _, x := range [][2]string{{"eno1", "192.168.1.10"}, {"eno2", "1.0.0.3"}, {"eno2", "1.0.0.2"}, {"eno3", "100.70.1.1"}, {"eno4", "8.8.4.4"}, {"eno1", "fd00::1"}, {"eno2", "2404:6800::5"}} {
		a := netip.MustParseAddr(x[1])
		l = append(l, portIP{x[0], a, isPublic(a)})
	}
	for _, c := range []struct {
		from, want string
		v6, bad    bool
	}{
		{want: "1.0.0.2,1.0.0.3,8.8.4.4"},
		{v6: true, want: "2404:6800::5"},
		{from: "if:eno2", want: "1.0.0.2,1.0.0.3"},
		{from: "if:eno1", bad: true},
		{from: "if:eno3", bad: true},
		{from: "ip:1.0.0.3", want: "1.0.0.3"},
		{from: "ip:1.0.0.3", v6: true, want: "2404:6800::5"},
		{from: "ip:9.9.9.9", bad: true},
	} {
		if got, err := pickIPs(l, c.from, c.v6); strings.Join(got, ",") != c.want || (err != nil) != c.bad {
			t.Errorf("%+v: %q %v", c, got, err)
		}
	}
	if got, err := pickIPs(l[:1], "", false); len(got) > 0 || err != nil {
		t.Error("only private addresses: ask outside", got, err)
	}
}

// Both services with a server that keeps records like the real ones.
func TestDDNSMulti(t *testing.T) {
	recs, n := map[string]string{}, 0
	list := func() string {
		l := []string{}
		for _, v := range recs {
			l = append(l, v)
		}
		slices.Sort(l)
		return strings.Join(l, ",")
	}
	m := http.NewServeMux()
	ok := func(w http.ResponseWriter, x any) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "result": x})
	}
	m.HandleFunc("GET /z", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("name") == "example.com" {
			ok(w, []any{map[string]any{"id": "zone"}})
			return
		}
		ok(w, []any{})
	})
	m.HandleFunc("GET /z/zone/dns_records", func(w http.ResponseWriter, r *http.Request) {
		l := []any{}
		for k, v := range recs {
			l = append(l, map[string]any{"id": k, "content": v})
		}
		ok(w, l)
	})
	m.HandleFunc("POST /z/zone/dns_records", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Type, Name, Content string }
		json.NewDecoder(r.Body).Decode(&q)
		if q.Type != "A" || q.Name != "nas.example.com" {
			t.Error(q)
		}
		n++
		recs[fmt.Sprint("r", n)] = q.Content
		ok(w, nil)
	})
	m.HandleFunc("PATCH /z/zone/dns_records/{id}", func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Content string }
		json.NewDecoder(r.Body).Decode(&q)
		recs[r.PathValue("id")] = q.Content
		ok(w, nil)
	})
	m.HandleFunc("DELETE /z/zone/dns_records/{id}", func(w http.ResponseWriter, r *http.Request) {
		delete(recs, r.PathValue("id"))
		ok(w, nil)
	})
	m.HandleFunc("POST /d/{act}", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		code, l := "1", []any{}
		if r.FormValue("domain") != "example.com" {
			code = "6"
		} else {
			switch r.PathValue("act") {
			case "Record.List":
				for k, v := range recs {
					l = append(l, map[string]any{"id": k, "value": v, "line_id": "0"})
				}
			case "Record.Create":
				n++
				recs[fmt.Sprint("r", n)] = r.FormValue("value")
			case "Record.Modify":
				recs[r.FormValue("record_id")] = r.FormValue("value")
			case "Record.Remove":
				delete(recs, r.FormValue("record_id"))
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"status": map[string]string{"code": code, "message": "m"}, "records": l})
	})
	s := httptest.NewServer(m)
	defer s.Close()
	a, b := cfAPI, dpAPI
	cfAPI, dpAPI = s.URL+"/z", s.URL+"/d/"
	defer func() { cfAPI, dpAPI = a, b }()
	for _, p := range ddnsMulti {
		clear(recs)
		recs["old"] = "1.1.1.1" // the single record from before
		d := DDNS{Provider: p, Host: "nas.example.com", V4: true}
		for _, c := range []struct{ add, want, all string }{
			{"", "8.8.8.8,9.9.9.9", "8.8.8.8,9.9.9.9"},
			{"5.5.5.5", "8.8.8.8,9.9.9.9", "5.5.5.5,8.8.8.8,9.9.9.9"}, // made by hand
			{"", "9.9.9.9", "5.5.5.5,9.9.9.9"},
			{"", "7.7.7.7", "5.5.5.5,7.7.7.7"},
			{"", "6.6.6.6,7.7.7.7", "5.5.5.5,6.6.6.6,7.7.7.7"},
		} {
			if c.add != "" {
				recs["hand"] = c.add
			}
			if err := d.push(strings.Split(c.want, ","), nil); err != nil {
				t.Fatal(p, err)
			}
			d.Last4, d.Own = c.want, strings.Split(c.want, ",")
			if list() != c.all {
				t.Error(p, c, list())
			}
		}
	}
}

func TestIsPublic(t *testing.T) {
	for s, want := range map[string]bool{"8.8.8.8": true, "10.1.1.1": false, "172.20.0.1": false, "100.64.0.1": false, "100.128.0.1": true, "169.254.1.1": false, "203.0.113.5": false, "::ffff:192.168.1.1": false, "2001:b011::1": true, "fe80::1": false, "fd12::1": false, "2001:db8::1": false} {
		if isPublic(netip.MustParseAddr(s)) != want {
			t.Error(s)
		}
	}
}

func TestShortLived(t *testing.T) {
	m := shortLived("240468000000000000000000000000aa 02 40 00 01     eth0\n240468000000000000000000000000bb 02 40 00 80     eth0\n240468000000000000000000000000cc 02 40 00 20     eth0\n")
	if !m[netip.MustParseAddr("2404:6800::aa")] || m[netip.MustParseAddr("2404:6800::bb")] || !m[netip.MustParseAddr("2404:6800::cc")] || len(m) != 2 {
		t.Error(m)
	}
}

func TestCheckFrom(t *testing.T) {
	for s, ok := range map[string]bool{"": true, "web": true, "if:eno1": true, "if:": false, "ip:8.8.8.8": true, "ip:192.168.1.1": false, "x": false, "web:x": false} {
		if (checkFrom(s) == nil) != ok {
			t.Error(s)
		}
	}
}
