package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// cmdOpt describes one external command. Arguments are always passed as a
// list; nothing in nasd builds a shell string from user input.
type cmdOpt struct {
	Stdin   string
	Env     []string
	Timeout time.Duration
	Log     func(string)
}

func run(name string, args ...string) (string, error) {
	return runOpt(cmdOpt{}, name, args...)
}

func runOpt(o cmdOpt, name string, args ...string) (string, error) {
	if o.Timeout == 0 {
		o.Timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.Timeout)
	defer cancel()
	c := exec.CommandContext(ctx, name, args...)
	c.Env = append(os.Environ(), "LC_ALL=C.UTF-8")
	c.Env = append(c.Env, o.Env...)
	if o.Stdin != "" {
		c.Stdin = strings.NewReader(o.Stdin)
	}
	var out, all bytes.Buffer
	c.Stdout = &teeWriter{w: []*bytes.Buffer{&out, &all}, log: o.Log}
	c.Stderr = &teeWriter{w: []*bytes.Buffer{&all}, log: o.Log}
	err := c.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return out.String(), fmt.Errorf("%s 執行逾時", name)
	}
	if err != nil {
		msg := strings.TrimSpace(all.String())
		if len(msg) > 1500 {
			msg = "…" + msg[len(msg)-1500:]
		}
		return out.String(), fmt.Errorf("%s 失敗（%v）：%s", name, err, msg)
	}
	return out.String(), nil
}

type teeWriter struct {
	w   []*bytes.Buffer
	log func(string)
}

func (t *teeWriter) Write(p []byte) (int, error) {
	for _, b := range t.w {
		if b.Len() < 8<<20 {
			b.Write(p)
		}
	}
	if t.log != nil {
		t.log(string(p))
	}
	return len(p), nil
}

// steps runs commands in order and stops at the first failure.
func steps(log func(string), cmds ...[]string) error {
	for _, c := range cmds {
		log("$ " + strings.Join(c, " ") + "\n")
		if _, err := runOpt(cmdOpt{Log: log, Timeout: 30 * time.Minute}, c[0], c[1:]...); err != nil {
			return err
		}
	}
	return nil
}

// pipe connects two programs. It has no time limit.
func pipe(log func(string), from, to []string) error {
	a, b := exec.Command(from[0], from[1:]...), exec.Command(to[0], to[1:]...)
	var ea, eb bytes.Buffer
	a.Stderr, b.Stderr = &ea, &eb
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	a.Stdout, b.Stdin = w, r
	if err := a.Start(); err != nil {
		r.Close()
		w.Close()
		return err
	}
	err = b.Start()
	r.Close()
	w.Close()
	if err == nil {
		err = b.Wait()
	}
	if e := a.Wait(); err == nil {
		err = e
	}
	log(ea.String() + eb.String())
	if err != nil {
		return fmt.Errorf("%s 失敗（%v）：%s", from[0], err, strings.TrimSpace(eb.String()+ea.String()))
	}
	return nil
}

// writeFile replaces a file atomically.
func writeFile(path, data string, mode os.FileMode) error {
	tmp := path + ".nasd-tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	if err = f.Chmod(mode); err == nil {
		_, err = f.WriteString(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Job is a long operation the UI can follow.
type Job struct {
	ID    string    `json:"id"`
	Title string    `json:"title"`
	State string    `json:"state"` // running, done, failed
	Error string    `json:"error,omitempty"`
	Log   string    `json:"log"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

var jobs struct {
	sync.Mutex
	list []*Job
}

func startJob(title string, fn func(log func(string)) error) *Job {
	j := &Job{ID: randID(8), Title: title, State: "running", Start: time.Now()}
	jobs.Lock()
	jobs.list = append(jobs.list, j)
	if len(jobs.list) > 60 {
		for i, o := range jobs.list {
			if o.State != "running" {
				jobs.list = append(jobs.list[:i:i], jobs.list[i+1:]...)
				break
			}
		}
	}
	jobs.Unlock()
	go func() {
		log := func(s string) {
			jobs.Lock()
			j.Log += s
			if len(j.Log) > 32<<10 {
				j.Log = j.Log[len(j.Log)-32<<10:]
			}
			jobs.Unlock()
		}
		err := func() (err error) {
			defer func() {
				if p := recover(); p != nil {
					err = fmt.Errorf("內部錯誤：%v", p)
				}
			}()
			return fn(log)
		}()
		jobs.Lock()
		j.End, j.State = time.Now(), "done"
		if err != nil {
			j.State, j.Error = "failed", err.Error()
		}
		jobs.Unlock()
		if err != nil {
			event("error", title+"失敗："+err.Error())
		} else {
			event("info", title+"完成")
		}
	}()
	return j
}

func listJobs() []Job {
	jobs.Lock()
	defer jobs.Unlock()
	out := []Job{}
	for i := len(jobs.list) - 1; i >= 0; i-- {
		out = append(out, *jobs.list[i])
	}
	return out
}

func firstOf(l ...string) string {
	for _, s := range l {
		if s != "" {
			return s
		}
	}
	return ""
}
