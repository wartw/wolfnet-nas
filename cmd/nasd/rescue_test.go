package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestUSBParts(t *testing.T) {
	var d []blockDev
	json.Unmarshal([]byte(`[
	{"name":"sda","type":"disk","tran":"sata","children":[{"name":"sda1","type":"part","fstype":"ext4","mountpoints":[null]}]},
	{"name":"sdb","type":"disk","tran":"usb","children":[{"name":"sdb1","type":"part","fstype":"vfat","label":"STICK","mountpoints":[null]},{"name":"sdb2","type":"part","fstype":"ext4","mountpoints":["/volume3"]},{"name":"sdb3","type":"part","fstype":"linux_raid_member","mountpoints":[null]}]},
	{"name":"sdc","type":"disk","tran":"usb","fstype":"exfat","mountpoints":[null]},
	{"name":"sdd","type":"disk","tran":"nvme","children":[{"name":"ubuntu--vg-ubuntu--lv","type":"lvm","fstype":"ext4","mountpoints":[null]},{"name":"nas_volume1_ab-data","type":"lvm","fstype":"btrfs","mountpoints":[null]}]}]`), &d)
	n := []string{}
	for _, p := range usbPartsOf(d) {
		n = append(n, p.Name)
	}
	if !slices.Equal(n, []string{"sdb1", "sdc"}) {
		t.Error(n)
	}
	n = n[:0]
	for _, p := range rootCandidates(d) {
		n = append(n, p.Name)
	}
	if !slices.Equal(n, []string{"sda1", "ubuntu--vg-ubuntu--lv"}) {
		t.Error(n)
	}
}

func TestSystemMounts(t *testing.T) {
	l := systemMounts("# x\nUUID=1 / ext4 defaults 0 1\nUUID=3 /boot/efi vfat umask=0077 0 1\nUUID=2 /boot ext4 defaults 0 1\nUUID=9 /volume1 btrfs nofail 0 0\n")
	if len(l) != 2 || l[0].dir != "/boot" || l[1].dir != "/boot/efi" {
		t.Error(l)
	}
	if d := disksIn("/dev/mapper/vg-lv lvm\n/dev/sda3 part\n/dev/sda disk\n/dev/sdb3 part\n/dev/sdb disk\n/dev/sda disk\n"); !slices.Equal(d, []string{"/dev/sda", "/dev/sdb"}) {
		t.Error(d)
	}
	if s := ascii("one\n二\nthree\n"); s != "one\nthree\n" {
		t.Error(s)
	}
}

// Settings of a newer version survive a stay in this one.
func TestUnknownSettings(t *testing.T) {
	stateDir = t.TempDir()
	os.WriteFile(stateDir+"/state.json", []byte(`{"users":[{"name":"amy"}],"firewall":{"on":true}}`), 0o600)
	if err := loadState(); err != nil {
		t.Fatal(err)
	}
	if err := update(func(s *State) error { s.NTP = []string{"a"}; return nil }); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	b, _ := os.ReadFile(stateDir + "/state.json")
	json.Unmarshal(b, &m)
	if m["firewall"] == nil || m["ntp"] == nil || m["users"] == nil {
		t.Error(string(b))
	}
	stMore = nil
}

func TestSwapPrevious(t *testing.T) {
	d := t.TempDir()
	b, p, u := binDir, prevDir, unitDir
	defer func() { binDir, prevDir, unitDir = b, p, u }()
	binDir, prevDir, unitDir = d+"/bin", d+"/prev", d+"/unit"
	os.Mkdir(binDir, 0o755)
	os.Mkdir(unitDir, 0o755)
	put := func(v string) {
		for _, n := range nasBins {
			os.WriteFile(binDir+"/"+n, []byte("#!/bin/sh\necho "+v+"\n"), 0o755)
		}
		os.WriteFile(unitDir+"/nasd.service", []byte(v), 0o644)
	}
	put("0.4.0")
	if canGoBack() == nil {
		t.Error("nothing to go back to")
	}
	if err := keepPrevious("0.4.0"); err != nil {
		t.Fatal(err)
	}
	if canGoBack() == nil {
		t.Error("same version is no way back")
	}
	put("0.5.0")
	for _, want := range []string{"0.4.0", "0.5.0"} {
		if err := canGoBack(); err != nil {
			t.Fatal(err)
		}
		if err := swapPrevious(installedVersion()); err != nil {
			t.Fatal(err)
		}
		s, _ := os.ReadFile(unitDir + "/nasd.service")
		if installedVersion() != want || string(s) != want || prevVersion() == want {
			t.Error(installedVersion(), string(s), prevVersion())
		}
	}
}

func TestRescuePage(t *testing.T) {
	stateDir = t.TempDir()
	r := &rescue{}
	b, _ := json.Marshal(State{Users: []User{{Name: "amy", Admin: true, Hash: hashPass("right-pass")}, {Name: "bob", Hash: hashPass("bob-pass")}}})
	os.WriteFile(stateDir+"/state.json", b, 0o600)
	h := r.handler()
	do := func(m, p, body string, c *http.Cookie) *httptest.ResponseRecorder {
		q := httptest.NewRequest(m, p, strings.NewReader(body))
		q.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if c != nil {
			q.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, q)
		return w
	}
	form := func(k ...string) string {
		v := url.Values{}
		for i := 0; i < len(k); i += 2 {
			v.Set(k[i], k[i+1])
		}
		return v.Encode()
	}
	if s := do("GET", "/", "", nil).Body.String(); !strings.Contains(s, "密碼") || strings.Contains(s, "改回上一版") {
		t.Error("must ask for a login")
	}
	if s := do("POST", "/do", form("t", "net"), nil).Body.String(); !strings.Contains(s, "請先登入") {
		t.Error(s)
	}
	if w := do("POST", "/login", form("u", "bob", "p", "bob-pass"), nil); w.Code == 303 {
		t.Error("only administrators")
	}
	w := do("POST", "/login", form("u", "amy", "p", "right-pass"), nil)
	if w.Code != 303 || len(w.Result().Cookies()) != 1 {
		t.Fatal(w.Code)
	}
	c := w.Result().Cookies()[0]
	s := do("GET", "/", "", c).Body.String()
	if !strings.Contains(s, "改回上一版") || strings.Contains(s, "重設管理員密碼") || strings.Contains(s, "檢查並修復系統硬碟") {
		t.Error(s)
	}
	if s := do("POST", "/do", form("t", "password", "a", "amy"), c).Body.String(); !strings.Contains(s, "不能執行") {
		t.Error("no password change over the network")
	}
	for range 5 {
		do("POST", "/login", form("u", "amy", "p", "x"), nil)
	}
	if do("POST", "/login", form("u", "amy", "p", "right-pass"), nil).Code == 303 {
		t.Error("too many attempts must be stopped")
	}
	st = State{}
}
