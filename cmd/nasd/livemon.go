package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"time"
)

// The live monitor of the home page. The NAS sends a line of JSON four times a
// second for as long as the page listens. Speeds are over the last second,
// because network cards and disks do not count evenly.

const (
	liveStep  = 250 * time.Millisecond
	liveSpan  = 4 // steps in a second
	liveLimit = 50
)

var liveViewers atomic.Int32

type liveSample struct {
	T      int64      `json:"t"` // milliseconds
	CPU    float64    `json:"cpu"`
	Cores  []int      `json:"cores"` // each in percent
	Mem    int64      `json:"mem"`
	Of     int64      `json:"of"`
	Swap   int64      `json:"swap"`
	SwapOf int64      `json:"swapOf"` // 0: there is none
	RX     float64    `json:"rx"`
	TX     float64    `json:"tx"`
	R      float64    `json:"r"` // of all disks together, for pages from before 0.7.10
	W      float64    `json:"w"`
	Units  []liveUnit `json:"units"`
	Temp   int        `json:"temp"`
}

// between works out the numbers from two readings.
func between(p, c counters) liveSample {
	s := liveSample{T: c.at.UnixMilli(), Mem: c.mem.total - c.mem.avail, Of: c.mem.total, Swap: c.mem.swapTotal - c.mem.swapFree, SwapOf: c.mem.swapTotal}
	rate, _ := c.since(p)
	s.Units = liveUnits(c.units, rate)
	if dt := c.at.Sub(p.at).Seconds(); dt > 0 {
		s.RX, s.TX, s.R, s.W = max(0, c.rx-p.rx)/dt, max(0, c.tx-p.tx)/dt, max(0, c.readB-p.readB)/dt, max(0, c.writeB-p.writeB)/dt
	}
	if d := c.total - p.total; d > 0 {
		s.CPU = min(100, max(0, (c.busy-p.busy)/d*100))
	}
	for i, x := range c.cores {
		v := 0
		if i < len(p.cores) && x[1] > p.cores[i][1] {
			v = int(min(100, max(0, (x[0]-p.cores[i][0])/(x[1]-p.cores[i][1])*100)))
		}
		s.Cores = append(s.Cores, v)
	}
	return s
}

func liveMonitor(w http.ResponseWriter, r *http.Request, u *User) {
	if s := view(); !s.mayManage(u, "monitor") {
		fail(w, 403, errors.New("沒有查看系統監控的權限"))
		return
	}
	if liveViewers.Add(1) > liveLimit {
		liveViewers.Add(-1)
		fail(w, 503, errors.New("同時觀看的人太多"))
		return
	}
	defer liveViewers.Add(-1)
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	rc, enc := http.NewResponseController(w), json.NewEncoder(w)
	old := []counters{readCounters()}
	t := time.NewTicker(liveStep)
	defer t.Stop()
	temp := cpuTemp()
	freshInfo()
	for i := 1; ; i++ {
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
		}
		if i%(20*liveSpan) == 0 && sessionUser(r) == nil { // logged out since
			return
		}
		if i%(2*liveSpan) == 0 {
			temp = cpuTemp()
			freshInfo()
		}
		old = append(old, readCounters())
		if len(old) > liveSpan+1 {
			old = old[1:]
		}
		s := between(old[0], old[len(old)-1])
		s.Temp = temp
		rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if enc.Encode(s) != nil || rc.Flush() != nil {
			return
		}
	}
}
