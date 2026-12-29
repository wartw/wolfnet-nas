package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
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
	if errors.Is(err, exec.ErrNotFound) && fetchCmd(name, o.Log) {
		return runOpt(o, name, args...)
	}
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
	Pct   int       `json:"pct"` // 0: not known
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

var jobs struct {
	sync.Mutex
	list []*Job
}

// runningJob finds a job that is not done yet.
func runningJob(title string) *Job {
	jobs.Lock()
	defer jobs.Unlock()
	for _, j := range jobs.list {
		if j.Title == title && j.State == "running" {
			c := *j
			return &c
		}
	}
	return nil
}

var onceMu sync.Mutex

// startOnce is startJob, but a second click gets the job that already runs.
func startOnce(title string, fn func(log func(string)) error) *Job {
	onceMu.Lock()
	defer onceMu.Unlock()
	if j := runningJob(title); j != nil {
		return j
	}
	return startJob(title, fn)
}

// aptProgress guesses from the lines of apt how far an installation is.
type aptProgress struct {
	rest        string
	total, done int
}

var reAptNew = regexp.MustCompile(`^(\d+) upgraded, (\d+) newly installed`)

func (a *aptProgress) add(s string) int {
	l := strings.Split(a.rest+s, "\n")
	a.rest = l[len(l)-1]
	for _, x := range l[:len(l)-1] {
		if n, ok := strings.CutPrefix(x, "進度 "); ok {
			n, _ := strconv.Atoi(strings.TrimSuffix(n, "%"))
			a.total, a.done = 98, n
			continue
		}
		if m := reAptNew.FindStringSubmatch(x); m != nil {
			u, _ := strconv.Atoi(m[1])
			n, _ := strconv.Atoi(m[2])
			a.total, a.done = 3*(u+n), 0
		} else if strings.HasPrefix(x, "Get:") || strings.HasPrefix(x, "Unpacking ") || strings.HasPrefix(x, "Setting up ") {
			a.done++
		}
	}
	if a.total == 0 {
		return 0
	}
	return min(99, 1+98*a.done/a.total)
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
		var apt aptProgress
		log := func(s string) {
			jobs.Lock()
			j.Log += s
			j.Pct = apt.add(s)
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
