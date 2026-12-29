package main

import (
	"errors"
	"regexp"
	"slices"
)

/*
The home page of one account: the icons on it in their order, and the widgets
with their cells and sizes. It is kept beside the accounts and not in them, so
that it also survives a while with an older version, which drops what it does
not know inside an account.
*/

type Widget struct {
	ID string `json:"id"` // live, cpu, …, vol:volume1
	X  int    `json:"x"`
	Y  int    `json:"y"`
	W  int    `json:"w"`
	H  int    `json:"h"`
	P  int    `json:"p"` // the order on a phone
}

type Desk struct {
	Home    []string `json:"home"`    // nil: never chosen
	Widgets []Widget `json:"widgets"` // nil: never chosen
	Told    bool     `json:"told"`    // has closed the hint about the page with all programs
}

// homeIcons are on the home page until somebody chooses.
var homeIcons = []string{"files", "storage", "shares", "apps", "settings"}

var reWidget = regexp.MustCompile(`^[a-z]{2,12}(:[A-Za-z0-9_-]{1,40})?$`)

func checkIcons(l []string) error {
	seen := map[string]bool{}
	for _, id := range l {
		if !reIcon.MatchString(id) || seen[id] || len(seen) == 100 {
			return errors.New("圖示的順序不正確")
		}
		seen[id] = true
	}
	return nil
}

func (d Desk) check() error {
	if err := checkIcons(d.Home); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, w := range d.Widgets {
		if !reWidget.MatchString(w.ID) || seen[w.ID] || len(seen) == 60 || w.X < 0 || w.X > 100 || w.Y < 0 || w.Y > 1000 || w.W < 1 || w.W > 20 || w.H < 1 || w.H > 20 || w.P < 0 || w.P > 1000 {
			return errors.New("小工具的設定不正確")
		}
		seen[w.ID] = true
	}
	return nil
}

// desk is what the page shows. The icons that were sorted in an earlier
// version keep their order among those that are on the home page now.
func (s *State) desk(u *User) Desk {
	d := s.Desks[u.Name]
	if d.Home == nil {
		d.Home = s.firstIcons(u)
	}
	return d
}

// firstIcons are few for an administrator, who has many programs. Others have
// only a handful, and see all of them.
func (s *State) firstIcons(u *User) []string {
	l := slices.Clone(homeIcons)
	if !u.Admin {
		l = []string{"files"}
		if s.mayManage(u, "shares") {
			l = append(l, "shares")
		}
		if s.mayManage(u, "users") {
			l = append(l, "users")
		}
		l = append(l, "vms")
		if s.mayManage(u, "monitor") {
			l = append(l, "monitor", "logs")
		}
	}
	first := slices.Clone(l)
	at := func(id string) int {
		if i := slices.Index(u.Icons, id); i >= 0 {
			return i
		}
		return len(u.Icons) + slices.Index(first, id)
	}
	slices.SortStableFunc(l, func(a, b string) int { return at(a) - at(b) })
	return l
}

// saveDesk changes the parts that were sent.
func saveDesk(name string, q struct {
	Home    []string
	Widgets []Widget
	Told    bool
}) error {
	return update(func(s *State) error {
		if s.user(name) == nil {
			return errors.New("找不到帳號")
		}
		d := s.Desks[name]
		if q.Home != nil {
			d.Home = q.Home
		}
		if q.Widgets != nil {
			d.Widgets = q.Widgets
		}
		d.Told = d.Told || q.Told
		if err := d.check(); err != nil {
			return err
		}
		if s.Desks == nil {
			s.Desks = map[string]Desk{}
		}
		s.Desks[name] = d
		return nil
	})
}

// pinIcon puts a program on the home page of the person who installed it.
func pinIcon(name, id string) error {
	return update(func(s *State) error {
		u := s.user(name)
		if u == nil || !reIcon.MatchString(id) {
			return nil
		}
		d := s.desk(u)
		if !slices.Contains(d.Home, id) {
			d.Home = append(d.Home, id)
		}
		if s.Desks == nil {
			s.Desks = map[string]Desk{}
		}
		s.Desks[name] = d
		return nil
	})
}

// unpinIcon takes a program that is gone off every home page.
func unpinIcon(id string) error {
	return update(func(s *State) error {
		for n, d := range s.Desks {
			if d.Home != nil {
				d.Home = slices.DeleteFunc(d.Home, func(x string) bool { return x == id })
				s.Desks[n] = d
			}
		}
		return nil
	})
}

type deskApp struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Port   int    `json:"port"`
	Scheme string `json:"scheme"`
}

// deskApps are the programs in Docker, which have an icon like any other.
func deskApps(s State) []deskApp {
	l := []deskApp{}
	for _, a := range s.Apps {
		d := deskApp{a.ID, a.ID, a.Port, "http"}
		if b, err := appFS.ReadFile("apps/" + a.ID + ".yml"); err == nil {
			i := parseApp(a.ID, string(b))
			d.Name, d.Scheme = i.Name, i.Scheme
		}
		l = append(l, d)
	}
	return l
}

// modsOn lists the modules that are there, for the page.
func (s *State) modsOn() []string {
	return slices.DeleteFunc(slices.Clone(modIDs), func(id string) bool { return !s.has(id) })
}

func renameDesk(s *State, from, to string) {
	if d, ok := s.Desks[from]; ok {
		delete(s.Desks, from)
		s.Desks[to] = d
	}
}
