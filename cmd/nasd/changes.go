package main

import (
	"net/http"
	"sync"
	"time"
)

// Open windows show changes at once: the page listens here and loads its
// windows again when a setting, a job or the log changed.
var changes struct {
	sync.Mutex
	c chan struct{}
}

func changed() {
	changes.Lock()
	defer changes.Unlock()
	if changes.c != nil {
		close(changes.c)
		changes.c = nil
	}
}

func nextChange() <-chan struct{} {
	changes.Lock()
	defer changes.Unlock()
	if changes.c == nil {
		changes.c = make(chan struct{})
	}
	return changes.c
}

func tellChanges(w http.ResponseWriter, r *http.Request, _ *User) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	beat := time.NewTicker(20 * time.Second)
	defer beat.Stop()
	for t := "ready"; ; {
		next := nextChange() // before the line, so nothing is missed
		rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := w.Write([]byte(t + "\n")); err != nil || rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-next:
			t = "changed"
			time.Sleep(200 * time.Millisecond)
		case <-beat.C:
			if t = ""; sessionUser(r) == nil {
				return
			}
		}
	}
}
