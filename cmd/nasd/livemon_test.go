package main

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBetween(t *testing.T) {
	now := time.Now()
	p := counters{at: now, busy: 100, total: 1000, rx: 1000, tx: 5000, readB: 0, writeB: 0, mem: memory{100, 40, 50, 50}}
	c := counters{at: now.Add(500 * time.Millisecond), busy: 150, total: 1200, rx: 2000, tx: 10, readB: 512, writeB: 1024, mem: memory{100, 30, 50, 20}}
	s := between(p, c)
	if s.CPU != 25 || s.RX != 2000 || s.TX != 0 || s.R != 1024 || s.W != 2048 || s.Mem != 70 || s.Of != 100 || s.Swap != 30 || s.SwapOf != 50 {
		t.Errorf("%+v", s)
	}
	if s := between(p, p); s.CPU != 0 || s.RX != 0 {
		t.Errorf("no time in between: %+v", s)
	}
}

func TestAptProgress(t *testing.T) {
	var a aptProgress
	if a.add("Reading package lists...\n") != 0 {
		t.Error("starts early")
	}
	a.add("0 upgraded, 2 newly installed, 0 to remove and 3 not upgraded.\n")
	last := 0
	for _, l := range []string{"Get:1 http://x a\nGet:", "2 http://x b\n", "Unpacking a (1) ...\n", "Unpacking b (1) ...\n", "Setting up a (1) ...\n", "Setting up b (1) ...\n"} {
		n := a.add(l)
		if n < last || n > 99 {
			t.Error(l, n)
		}
		last = n
	}
	if last != 99 {
		t.Error("end", last)
	}
}

func TestStartOnce(t *testing.T) {
	stop := make(chan bool)
	n := 0
	fn := func(func(string)) error { n++; <-stop; return nil }
	a, b := startOnce("安裝 X", fn), startOnce("安裝 X", fn)
	if a.ID != b.ID {
		t.Error("runs twice")
	}
	stop <- true
	for range 100 {
		if runningJob("安裝 X") == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n != 1 || runningJob("安裝 X") != nil {
		t.Error(n)
	}
}

func TestNasPkgs(t *testing.T) {
	b, err := os.ReadFile("../../install/packages")
	if err != nil {
		t.Fatal(err)
	}
	a, c := strings.Fields(string(b)), slices.Clone(nasPkgs)
	slices.Sort(a)
	slices.Sort(c)
	if !slices.Equal(a, c) {
		t.Error("nasPkgs and install/packages differ")
	}
}

func TestCores(t *testing.T) {
	a, b := "cpu  10 0 10 80 0 0 0 0 0 0\ncpu0 5 0 5 40 0 0 0 0 0 0\ncpu1 5 0 5 40 0 0 0 0 0 0\nintr 5\n", "cpu  30 0 10 160 0 0 0 0 0 0\ncpu0 25 0 5 60 0 0 0 0 0 0\ncpu1 5 0 5 100 0 0 0 0 0 0\nintr 5\n"
	var p, c counters
	p.busy, p.total, p.cores = cpuTimes(a)
	c.busy, c.total, c.cores = cpuTimes(b)
	if s := between(p, c); s.CPU != 20 || len(s.Cores) != 2 || s.Cores[0] != 50 || s.Cores[1] != 0 {
		t.Errorf("%+v", s)
	}
	if s := between(counters{}, c); len(s.Cores) != 2 || s.Cores[0] != 0 {
		t.Errorf("the first reading: %+v", s)
	}
}
