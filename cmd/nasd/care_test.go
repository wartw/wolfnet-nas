package main

import (
	"testing"
	"time"
)

func TestCareDue(t *testing.T) {
	at := func(s string) time.Time { x, _ := time.Parse("2006-01-02 15:04", s); return x }
	c := CareConf{}.orDefault()
	for _, x := range []struct {
		now, last string
		want      bool
	}{
		{"2027-01-03 01:00", "", true},                  // first Sunday
		{"2027-01-03 02:00", "", false},                 // other hour
		{"2027-01-10 01:00", "", false},                 // second Sunday, never checked
		{"2027-01-10 01:00", "2026-11-01 01:00", true},  // the NAS was off on the 3rd
		{"2027-01-10 01:00", "2027-01-03 01:00", false}, // done last week
		{"2027-01-03 01:30", "2027-01-03 01:00", false}, // running already
	} {
		var last time.Time
		if x.last != "" {
			last = at(x.last)
		}
		if got := c.checkDue(at(x.now), last); got != x.want {
			t.Error(x, got)
		}
	}
	c.Every = 3
	if c.checkDue(at("2027-02-07 01:00"), time.Time{}) || !c.checkDue(at("2027-04-04 01:00"), time.Time{}) {
		t.Error("quarter")
	}
	if c.NoCheck = true; c.checkDue(at("2027-04-04 01:00"), time.Time{}) {
		t.Error("off")
	}
	if !c.tidyDue(at("2027-01-06 03:10"), time.Time{}) || c.tidyDue(at("2027-01-06 03:10"), at("2027-01-06 03:00")) {
		t.Error("tidy")
	}
}

func TestCareResults(t *testing.T) {
	for in, want := range map[string]string{
		"  scan: scrub repaired 0B in 00:00:01 with 0 errors on Sun Jan  3\nerrors: No known data errors\n":                                                                                    "ok 0",
		"  scan: scrub repaired 1.5M in 00:00:01 with 0 errors on Sun Jan  3\nerrors: No known data errors\n":                                                                                  "fixed 0",
		"  scan: scrub repaired 0B in 1 days 00:00:01 with 2 errors on Sun Jan  3\nerrors: Permanent errors have been detected in the following files:\n\n        /v/a b\n        v/x:<0x1>\n": "bad 2",
	} {
		c, ok := zfsResult(in)
		if got := c.State + " " + string(rune('0'+len(c.Files))); !ok || got != want {
			t.Error(got, want)
		}
	}
	if _, ok := zfsResult("  scan: scrub canceled on Sun Jan  3\n"); ok {
		t.Error("canceled")
	}
	if f, b := btrfsResult("Status: finished\n\tcsum_errors: 5\n\tuncorrectable_errors: 2\n\tcorrected_errors: 3\n"); f != 3 || b != 2 {
		t.Error(f, b)
	}
	s := parseSlack("Overall:\n    Device size:\t\t 100000000000\n    Device unallocated:\t\t 1000000000\n\nData,single: Size:90000000000, Used:20000000000 (22%)\nMetadata,DUP: Size:1, Used:1\n")
	if s != (slack{100000000000, 1000000000, 70000000000}) || !s.need() || (slack{100e9, 60e9, 3e9}).need() {
		t.Error(s)
	}
	if stripeCache(16<<30, 4) != 8192 || stripeCache(2<<30, 6) != 1024 {
		t.Error(stripeCache(16<<30, 4), stripeCache(2<<30, 6))
	}
}
