package main

import (
	"errors"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// watch tells an open file manager that something in its folder changed, no
// matter who did it: SMB, S3, another person or a program on the NAS.
func (w *worker) watch(rw http.ResponseWriter, r *http.Request) {
	s, rel, err := w.resolve(r.FormValue("path"), false)
	var dir *os.File
	if err == nil {
		if dir, err = s.root.Open(rel); err == nil {
			defer dir.Close()
			if i, e := dir.Stat(); e != nil || !i.IsDir() {
				err = fs.ErrNotExist
			}
		}
	}
	if err != nil {
		wfail(rw, err)
		return
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		wfail(rw, errors.New("現在不能即時更新"))
		return
	}
	f := os.NewFile(uintptr(fd), "inotify")
	defer f.Close()
	here := "/proc/self/fd/" + strconv.Itoa(int(dir.Fd()))
	if _, err := unix.InotifyAddWatch(fd, here, unix.IN_CREATE|unix.IN_DELETE|unix.IN_MOVED_FROM|unix.IN_MOVED_TO|unix.IN_CLOSE_WRITE|unix.IN_MODIFY|unix.IN_ATTRIB|unix.IN_DELETE_SELF|unix.IN_MOVE_SELF|unix.IN_ONLYDIR); err != nil {
		wfail(rw, errors.New("現在不能即時更新"))
		return
	}
	ev := make(chan bool, 1)
	go func() {
		defer close(ev)
		b := make([]byte, 64<<10)
		for {
			n, err := f.Read(b)
			if err != nil {
				return
			}
			if !worthTelling(b[:n]) {
				continue
			}
			select {
			case ev <- true:
			default:
			}
		}
	}()
	rw.Header().Set("Content-Type", "application/x-ndjson")
	rw.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(rw)
	say := func(t string) bool {
		_, err := rw.Write([]byte(t + "\n"))
		return err == nil && rc.Flush() == nil
	}
	if !say("ready") {
		return
	}
	beat := time.NewTicker(20 * time.Second)
	defer beat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-beat.C:
			if !say("") {
				return
			}
		case _, ok := <-ev:
			if !ok || !say("changed") {
				return
			}
			time.Sleep(300 * time.Millisecond) // many at once are one
		}
	}
}

// worthTelling leaves out hidden files, like the pieces of an upload.
func worthTelling(b []byte) bool {
	for len(b) >= syscall.SizeofInotifyEvent {
		n := int(b[12]) | int(b[13])<<8 | int(b[14])<<16 | int(b[15])<<24
		end := syscall.SizeofInotifyEvent + n
		if n < 0 || end > len(b) {
			return true
		}
		name := unix.ByteSliceToString(b[syscall.SizeofInotifyEvent:end])
		mask := uint32(b[4]) | uint32(b[5])<<8 | uint32(b[6])<<16 | uint32(b[7])<<24
		if !hidden(name) || mask&unix.IN_MOVED_TO != 0 {
			return true
		}
		b = b[end:]
	}
	return false
}
