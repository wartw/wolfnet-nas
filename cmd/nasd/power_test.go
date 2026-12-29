package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func zone(t *testing.T, n string) *time.Location {
	l, err := time.LoadLocation(n)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestPowerDate(t *testing.T) {
	tp := zone(t, "Asia/Taipei")
	once := func(d string, h, m int) []PowerRule { return []PowerRule{{Act: "off", Date: d, Hour: h, Min: m}} }
	for _, x := range []struct {
		l         []PowerRule
		now, want string // want "" is never
	}{
		{once("2027-02-01", 0, 5), "2027-01-31 23:50", "2027-02-01 00:05"}, // next month
		{once("2027-01-01", 0, 0), "2026-12-31 23:59", "2027-01-01 00:00"}, // next year
		{once("2028-02-29", 8, 0), "2027-03-01 00:00", "2028-02-29 08:00"}, // the day that is only there every 4 years
		{once("2026-12-29", 22, 0), "2026-12-29 21:59", "2026-12-29 22:00"},
		{once("2026-12-29", 22, 0), "2026-12-29 22:00", ""}, // not again in the same minute
		{once("2026-12-29", 22, 0), "2027-12-29 21:00", ""}, // nor a year later
		{once("no date", 22, 0), "2026-12-29 21:00", ""},
		{[]PowerRule{{Act: "off", Date: "2026-12-30", Hour: 1, Done: true}}, "2026-12-29 21:00", ""},
		// together with every week (29 December 2026 is a Tuesday)
		{append(once("2026-12-31", 9, 0), PowerRule{Act: "off", Days: []int{2, 5}, Hour: 23}), "2026-12-29 22:00", "2026-12-29 23:00"},
		{append(once("2026-12-31", 9, 0), PowerRule{Act: "off", Days: []int{2, 5}, Hour: 23}), "2026-12-29 23:00", "2026-12-31 09:00"},
		{append(once("2026-12-31", 9, 0), PowerRule{Act: "off", Days: []int{2, 5}, Hour: 23}), "2026-12-31 09:00", "2027-01-01 23:00"},
	} {
		now, err := time.ParseInLocation("2006-01-02 15:04", x.now, tp)
		if err != nil {
			t.Fatal(err)
		}
		g := ""
		if n := nextPower(x.l, "off", now); !n.IsZero() {
			g = n.Format("2006-01-02 15:04")
		}
		if g != x.want {
			t.Errorf("%+v at %s: %q, want %q", x.l, x.now, g, x.want)
		}
		if n := nextPower(x.l, "on", now); !n.IsZero() {
			t.Error("a shutdown is no start", n)
		}
	}
	// The same day is another moment in another time zone.
	l := once("2027-01-02", 8, 0)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for z, want := range map[string]string{"Asia/Taipei": "2027-01-02T00:00:00Z", "UTC": "2027-01-02T08:00:00Z", "America/Los_Angeles": "2027-01-02T16:00:00Z"} {
		if g := nextPower(l, "off", now.In(zone(t, z))).UTC().Format(time.RFC3339); g != want {
			t.Error(z, g, want)
		}
	}
	// Clocks that go forward skip half past two, the rule still happens that day.
	if g := nextPower(once("2027-03-14", 2, 30), "off", time.Date(2027, 3, 14, 0, 0, 0, 0, zone(t, "America/New_York"))); g.Day() != 14 {
		t.Error(g)
	}
}

func TestPowerNew(t *testing.T) {
	now := time.Date(2026, 12, 29, 22, 0, 30, 0, time.UTC)
	past, soon := PowerRule{Act: "off", Date: "2026-12-29", Hour: 22}, PowerRule{Act: "off", Date: "2026-12-29", Hour: 22, Min: 1}
	if newPower([]PowerRule{past}, nil, now) == nil {
		t.Error("a moment that has passed was accepted")
	}
	if err := newPower([]PowerRule{soon, {Act: "on", Days: []int{1}}}, nil, now); err != nil {
		t.Error(err)
	}
	// What is over may stay while something else changes, but not as something new.
	if err := newPower([]PowerRule{past, soon}, []PowerRule{past}, now); err != nil {
		t.Error(err)
	}
	on := past
	on.Act = "on"
	if newPower([]PowerRule{on}, []PowerRule{past}, now) == nil {
		t.Error("changed into another rule that has passed")
	}
	// An older page does not bring back what was used, and cannot claim it either.
	used := past
	used.Done = true
	l := []PowerRule{past, {Act: "off", Date: "2027-01-01", Done: true}}
	keepDone(l, []PowerRule{used})
	if !l[0].Done || l[1].Done {
		t.Error(l)
	}
}

// fakeTools stands in for the programs of the system and writes down the calls.
func fakeTools(t *testing.T, rtcwake string) (calls func() string) {
	d := t.TempDir()
	stateDir, alarmClock = filepath.Join(d, "state"), filepath.Join(d, "wakealarm")
	os.MkdirAll(stateDir, 0o700)
	os.WriteFile(filepath.Join(d, "rtcwake"), []byte("#!/bin/sh\necho \"$@\" >> "+d+"/calls\n"+rtcwake+"\n"), 0o755)
	t.Setenv("PATH", d+":"+os.Getenv("PATH"))
	os.WriteFile(alarmClock, []byte("111"), 0o600)
	st, stMore = State{}, nil
	if err := loadState(); err != nil {
		t.Fatal(err)
	}
	was := alarmClock
	t.Cleanup(func() { alarmClock = "/sys/class/rtc/rtc0/wakealarm"; os.Remove(was); alarmErr.text = "" })
	return func() string { b, _ := os.ReadFile(d + "/calls"); os.Remove(d + "/calls"); return string(b) }
}

func TestPowerStep(t *testing.T) {
	fakeTools(t, "")
	tp := zone(t, "Asia/Taipei")
	at := func(h, m, s int) time.Time { return time.Date(2026, 12, 31, h, m, s, 0, tp) }
	date, week := PowerRule{Act: "reboot", Days: []int{}, Date: "2026-12-31", Hour: 23, Min: 30}, PowerRule{Act: "reboot", Days: []int{4}, Hour: 23, Min: 30}
	put := func(l ...PowerRule) { update(func(s *State) error { s.Sys.Power = l; return nil }) }
	rules := func() []PowerRule { return view().Sys.Power }

	put(date, week)
	w := &powerPlan{}
	for _, x := range []struct {
		now  time.Time
		want string
	}{{at(23, 29, 30), ""}, {at(23, 29, 50), ""}, {at(23, 30, 10), "reboot"}, {at(23, 30, 30), "reboot"}} { // waits for a job until done
		if g := w.step(rules(), x.now); g != x.want {
			t.Fatal(x.now, g)
		}
	}
	if len(w.due) != 2 {
		t.Fatal("both at the same time, once each", w.due)
	}
	w.finish("reboot")
	if l := rules(); !l[0].Done || l[1].Done {
		t.Fatal(l)
	}
	// After the restart, even with a clock that is a minute behind.
	w = &powerPlan{}
	put(rules()[0])
	for s := range 10 {
		if g := w.step(rules(), at(23, 29, 0).Add(time.Duration(s)*20*time.Second)); g != "" {
			t.Fatal("restarts again", g)
		}
	}
	// A time zone further west makes the moment lie ahead once more.
	if g := nextPower(rules(), "reboot", at(23, 40, 0).In(time.UTC)); !g.IsZero() {
		t.Error(g)
	}

	// Switched off at that time: not made up for at the next start.
	put(PowerRule{Act: "off", Date: "2026-12-31", Hour: 12, Days: []int{}})
	w = &powerPlan{}
	for _, m := range []int{0, 1, 2} {
		if g := w.step(rules(), at(12, m, 5)); g != "" {
			t.Fatal(g)
		}
	}
	// Nor when the clock is put right by hours.
	w = &powerPlan{}
	w.step(rules(), at(3, 0, 0))
	if g := w.step(rules(), at(12, 0, 5)); g != "" {
		t.Error("a jump of the clock", g)
	}
	// time.Now has a second clock inside that would hide such a jump.
	w.step(nil, time.Now())
	if strings.Contains(w.last.String(), "m=") {
		t.Error("monotonic clock kept")
	}

	// Off wins, and taking the rule away while a job runs calls it off.
	off := PowerRule{Act: "off", Days: []int{}, Date: "2026-12-31", Hour: 23, Min: 30}
	w = &powerPlan{}
	put(off, date)
	w.step(rules(), at(23, 29, 55))
	if g := w.step(rules(), at(23, 30, 15)); g != "off" {
		t.Error(g)
	}
	put(date)
	if g := w.step(rules(), at(23, 30, 35)); g != "reboot" {
		t.Error(g)
	}
	later := date
	later.Date = "2027-01-01"
	put(later)
	if g := w.step(rules(), at(23, 30, 55)); g != "" {
		t.Error("moved to another day, but still done", g)
	}

	// The time zone changes between two looks: what counts is the new one.
	put(PowerRule{Act: "off", Days: []int{}, Date: "2026-12-31", Hour: 15, Min: 30})
	w = &powerPlan{}
	w.step(rules(), at(23, 29, 55))
	if g := w.step(rules(), at(23, 30, 15).UTC()); g != "off" {
		t.Error(g)
	}
}

func TestPowerInfo(t *testing.T) {
	fakeTools(t, "")
	now := time.Date(2026, 12, 31, 23, 45, 0, 0, zone(t, "Asia/Taipei"))
	l := []PowerRule{{Act: "off", Date: "2027-01-01", Hour: 0, Min: 10}, {Act: "off", Date: "2026-12-31", Hour: 12}, {Act: "off", Date: "2026-12-30", Hour: 12, Done: true}, {Act: "on", Days: []int{5}, Hour: 7}}
	b, _ := json.Marshal(powerInfo(l, now))
	var r struct {
		State []string
		Now   string
		Next  []struct{ Act, Local string }
	}
	json.Unmarshal(b, &r)
	if !slices.Equal(r.State, []string{"", "past", "done", ""}) || r.Now != "2026-12-31T23:45" || len(r.Next) != 2 || r.Next[0].Local != "2027-01-01T00:10" || r.Next[1].Local != "2027-01-01T07:00" {
		t.Error(string(b))
	}
}

func TestPowerAlarm(t *testing.T) {
	far := time.Now().AddDate(0, 3, 0)
	rule := PowerRule{Act: "on", Date: far.Format(time.DateOnly), Hour: 8}
	want := strconv.FormatInt(rule.at(time.Local).Unix(), 10)
	clock := func() string { b, _ := os.ReadFile(alarmClock); return string(b) }

	calls := fakeTools(t, "")
	setAlarm([]PowerRule{{Act: "on", Date: "2020-01-01", Hour: 8}, rule})
	if c := calls(); c != "-m no -t "+want+"\n" || clock() != "111" || alarmProblem() != "" {
		t.Error(c, clock(), alarmProblem())
	}
	// Only what has passed: no start is left behind.
	setAlarm([]PowerRule{{Act: "on", Date: "2020-01-01", Hour: 8}})
	if c := calls(); c != "" || clock() != "0" {
		t.Error(c, clock())
	}

	calls = fakeTools(t, "echo 'rtcwake: set rtc wake alarm failed: Numerical result out of range' >&2; exit 1")
	setAlarm([]PowerRule{rule})
	if p := alarmProblem(); calls() == "" || clock() != "0" || !strings.Contains(p, far.Format("2006/01/02")+" 08:00") {
		t.Error(p, clock())
	}
	if b, _ := json.Marshal(powerInfo([]PowerRule{rule}, time.Now())); !strings.Contains(string(b), "主機板沒有接受") {
		t.Error("the page does not say so", string(b))
	}
	os.Remove(alarmClock) // a machine without such a clock
	setAlarm([]PowerRule{rule})
	if p := alarmProblem(); !strings.Contains(p, "主機板不支援定時開機") || !strings.Contains(p, "out of range") {
		t.Error(p)
	}
	setAlarm(nil)
	if alarmProblem() != "" {
		t.Error("old trouble stays")
	}
}

// The way of the page: save, read, and the settings page that knows less.
func TestPowerAPI(t *testing.T) {
	fakeTools(t, "")
	if err := update(func(s *State) error { s.Users = append(s.Users, User{Name: "boss", Admin: true}); return nil }); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s := view()
	newSession(w, s.user("boss"))
	sid, h := w.Result().Cookies()[0], routes()
	do := func(method, path, body string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(sid)
		r.Header.Set("X-NAS", "1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	day := time.Now().AddDate(0, 0, 2).Format(time.DateOnly)
	if c, b := do("POST", "/api/system/power", `{"rules":[{"act":"off","date":"`+day+`","hour":8,"min":0},{"act":"on","days":[1],"hour":7,"min":0}]}`); c != 200 {
		t.Fatal(c, b)
	}
	c, b := do("GET", "/api/system/power", "")
	if c != 200 || !strings.Contains(b, `{"act":"off","days":[],"hour":8,"min":0,"date":"`+day+`"}`) || !strings.Contains(b, `{"act":"on","days":[1],"hour":7,"min":0}`) || !strings.Contains(b, `"local":"`+day+`T08:00"`) {
		t.Fatal(c, b)
	}
	if c, b := do("POST", "/api/system/power", `{"rules":[{"act":"off","date":"2020-01-01","hour":8,"min":0}]}`); c != 400 || !strings.Contains(b, "已經過了") {
		t.Error(c, b)
	}
	// A state file of an older version has no dates.
	var old SysConf
	json.Unmarshal([]byte(`{"power":[{"act":"off","days":[0,6],"hour":23,"min":30}]}`), &old)
	if err := old.check(); err != nil || nextPower(old.Power, "off", time.Now()).IsZero() {
		t.Error(err, old.Power)
	}
}
