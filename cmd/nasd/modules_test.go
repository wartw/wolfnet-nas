package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestModulesAreFoundOnce(t *testing.T) {
	dockerDir = t.TempDir()
	no := func(string) bool { return false }
	empty := State{}
	empty.decide(func(id string) bool { return id != "vms" && empty.inUse(id) }, no)
	if l := empty.modsOn(); len(l) != 0 {
		t.Fatal("a new NAS has modules: ", l)
	}
	used := State{S3: S3Conf{Share: "a"}, SAN: SAN{LUNs: []LUN{{Name: "x"}}}, VMs: []VM{{ID: "1"}}, Apps: []App{{ID: "jellyfin"}}, Fns: []Fn{{ID: "f"}}, Tail: TailConf{Joined: true}}
	if !used.decide(used.inUse, no) || !slices.Equal(used.modsOn(), modIDs) {
		t.Fatal("a module in use was not found: ", used.modsOn())
	}
	if used.decide(used.inUse, no) {
		t.Fatal("decided twice")
	}
	// Removed with its data kept: it stays away, unless it ran again meanwhile.
	used.Modules["s3"] = Module{Was: []string{"on"}}
	if used.decide(used.inUse, no); used.has("s3") {
		t.Fatal("a removed module came back because of its data")
	}
	used.S3.Enabled = true
	if used.decide(used.inUse, func(id string) bool { return id == "s3" && used.revived(id) }); !used.has("s3") {
		t.Fatal("a module that an older version started again is missing")
	}
	if (&State{}).has("s3") != true {
		t.Fatal("undecided must not take anything away")
	}
}

func TestDockerInUse(t *testing.T) {
	dockerDir = t.TempDir()
	s := State{}
	os.MkdirAll(dockerDir+"/containers", 0o700)
	os.MkdirAll(dockerDir+"/volumes", 0o700)
	os.WriteFile(dockerDir+"/volumes/metadata.db", nil, 0o600)
	if s.inUse("docker") {
		t.Fatal("the folders of an unused Docker count as use")
	}
	os.MkdirAll(dockerDir+"/containers/abc", 0o700)
	if !s.inUse("docker") {
		t.Fatal("a container made without the NAS was missed")
	}
}

func TestModuleAddresses(t *testing.T) {
	for p, want := range map[string]string{"GET /api/s3": "s3", "POST /api/s3/keys/x": "s3", "GET /api/san/hosts/a/secret": "san", "GET /api/vms/1/screen": "vms", "GET /api/isos": "vms", "GET /api/pci": "", "POST /api/pci/iommu": "vms",
		"GET /api/apps": "", "POST /api/apps": "", "POST /api/apps/jellyfin/stop": "docker", "PUT /api/apps/x/compose": "docker", "GET /api/containers": "docker", "GET /api/images": "docker",
		"GET /api/fns": "fns", "GET /api/tailscale": "tail", "GET /api/reach": "", "GET /api/store": "", "GET /api/clouds": "", "GET /api/shares": ""} {
		m, path, _ := strings.Cut(p, " ")
		if got := moduleOf(m, path); got != want {
			t.Errorf("%s: %q, not %q", p, got, want)
		}
	}
	s := State{Modules: map[string]Module{"vms": {}}}
	if s.refuse("GET", "/api/vms") == nil || s.refuse("GET", "/api/s3") != nil {
		t.Fatal("wrong refusal")
	}
	if s.hint("vms") == "" || s.hint("s3") != "" {
		t.Fatal("wrong hint")
	}
}

func TestOldSecret(t *testing.T) {
	b, _ := appFS.ReadFile("apps/immich.yml")
	old, err := renderApp(string(b), AppReq{ID: "immich", Port: 1, Shares: map[string]string{"photos": "p", "media": "p"}}, State{Shares: []Share{{Name: "p", Volume: "v"}}}, "1", "1", "")
	if err != nil {
		t.Fatal(err)
	}
	s := oldSecret(string(b), old)
	if s == "" || strings.Count(old, s) != strings.Count(string(b), "{{secret}}") {
		t.Fatalf("secret %q not found in\n%s", s, old)
	}
	if oldSecret(string(b), "") != "" {
		t.Fatal("a secret out of nothing")
	}
	entries, _ := appFS.ReadDir("apps")
	for _, e := range entries { // whoever adds a template with a secret gets this for free
		b, _ := appFS.ReadFile("apps/" + e.Name())
		if strings.Contains(string(b), "{{secret}}") && oldSecret(string(b), strings.ReplaceAll(string(b), "{{secret}}", "ABCDEFGH12345678")) != "ABCDEFGH12345678" {
			t.Error(e.Name(), "loses its password when it is installed again")
		}
	}
}

func TestDesk(t *testing.T) {
	s := State{Users: []User{{Name: "amy", Admin: true, Icons: []string{"settings", "vms", "files"}}}}
	if l := s.desk(&s.Users[0]).Home; !slices.Equal(l, []string{"settings", "files", "storage", "shares", "apps"}) {
		t.Fatal("the order of before is lost: ", l)
	}
	s.Users = append(s.Users, User{Name: "bob", Groups: []string{"g"}})
	s.Groups = []Group{{Name: "g", Manage: []string{"monitor"}}}
	if l := s.desk(&s.Users[1]).Home; !slices.Equal(l, []string{"files", "vms", "monitor", "logs"}) {
		t.Fatal("somebody without a store must find everything on the home page: ", l)
	}
	for _, d := range []Desk{{Home: []string{"a", "a"}}, {Home: []string{"../x"}}, {Widgets: []Widget{{ID: "live", W: 0, H: 1}}}, {Widgets: []Widget{{ID: "vol:<b>", W: 1, H: 1}}}, {Widgets: []Widget{{ID: "cpu", W: 1, H: 1}, {ID: "cpu", W: 1, H: 1}}}} {
		if d.check() == nil {
			t.Errorf("accepted %+v", d)
		}
	}
	if err := (Desk{Home: []string{"files", "s3"}, Widgets: []Widget{{ID: "vol:volume1", W: 2, H: 1}}}).check(); err != nil {
		t.Fatal(err)
	}
}

func TestDesksSurviveAndFollowTheAccount(t *testing.T) {
	stateDir = t.TempDir()
	old := st
	defer func() { st = old }()
	st = State{Users: []User{{Name: "amy", Admin: true}, {Name: "bob", Admin: true}}}
	if err := pinIcon("amy", "s3"); err != nil {
		t.Fatal(err)
	}
	if err := unpinIcon("s3"); err != nil || slices.Contains(view().Desks["amy"].Home, "s3") {
		t.Fatal("still there", err)
	}
	if err := saveDesk("bob", struct {
		Home    []string
		Widgets []Widget
		Told    bool
	}{Widgets: []Widget{}}); err != nil {
		t.Fatal(err)
	}
	s := view()
	if d := s.desk(s.user("bob")); d.Widgets == nil || len(d.Home) != len(homeIcons) {
		t.Fatalf("an empty choice is a choice: %+v", d)
	}
	s.renameUser("bob", "rob")
	if _, ok := s.Desks["rob"]; !ok || len(s.Desks) != 2 {
		t.Fatal("rename lost the desk")
	}
	if _, err := os.Stat(filepath.Join(stateDir, "state.json")); err != nil {
		t.Fatal(err)
	}
}
