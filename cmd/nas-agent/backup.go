package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"nasos/internal/link"
)

// job is one backup with everything restic needs.
type job struct {
	ctx  context.Context
	env  []string
	plan link.Plan
	prog func(part float64, done, total int64)
	warn []string
	run  link.Run
}

func (n *nas) backup(ctx context.Context, o link.Orders, prog func(float64, int64, int64)) link.Run {
	j := &job{ctx: ctx, plan: o.Plan, prog: prog}
	err := func() error {
		if o.Restic == "" {
			return errors.New("the NAS has no backup program for this system")
		}
		if fileSum(resticFile()) != o.Restic {
			if err := n.fetch("restic-"+goos+"-"+goarch+exe(), o.Restic, resticFile()); err != nil {
				return err
			}
		}
		repo, shut, err := n.repo()
		if err != nil {
			return err
		}
		defer shut()
		cache := filepath.Join(stateDir, "cache")
		j.env = append(os.Environ(), "RESTIC_REPOSITORY="+repo, "RESTIC_PASSWORD="+o.Password, "RESTIC_CACHE_DIR="+cache, "RESTIC_PROGRESS_FPS=0.3", "NO_PROXY=127.0.0.1", "no_proxy=127.0.0.1")
		// Exit code 10: there is no repository yet.
		if err := j.restic(nil, nil, "cat", "config"); code(err) == 10 {
			if err := j.restic(nil, nil, "init"); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := hook(ctx, "before"); err != nil {
			return fmt.Errorf("the command before the backup failed: %w", err)
		}
		err = j.work()
		if e := hook(context.WithoutCancel(ctx), "after"); e != nil {
			j.warn = append(j.warn, "the command after the backup failed: "+e.Error())
		}
		return err
	}()
	r := j.run
	r.Part = 1
	switch {
	case ctx.Err() != nil:
		r.State = "stopped"
	case err != nil:
		r.State, r.Message = "failed", err.Error()
	case len(j.warn) > 0:
		r.State = "warning"
		if len(j.warn) > 5 {
			j.warn = append(j.warn[:5], fmt.Sprintf("… %d more", len(j.warn)-5))
		}
		r.Message = strings.Join(j.warn, "; ")
	default:
		r.State = "done"
	}
	return r
}

func code(err error) int {
	var e *exec.ExitError
	if errors.As(err, &e) {
		return e.ExitCode()
	}
	return 0
}

// hook runs a command that the owner of this computer put into the folder of
// the settings, for example to dump a database. The NAS can't set one.
func hook(ctx context.Context, name string) error {
	f := filepath.Join(confDir, name+hookExt)
	if _, err := os.Stat(f); err != nil {
		return nil
	}
	ctx, stop := context.WithTimeout(ctx, 2*time.Hour)
	defer stop()
	out, err := hookCmd(ctx, f).CombinedOutput()
	if err != nil {
		return errors.New(tail(string(out), err))
	}
	return nil
}

func tail(s string, err error) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	if x := l[len(l)-1]; x != "" {
		return x
	}
	return err.Error()
}

// restic runs one command. line gets every line of the output; without it the
// output is dropped.
func (j *job) restic(in io.Reader, line func([]byte), args ...string) error {
	c := exec.CommandContext(j.ctx, resticFile(), append([]string{"--retry-lock", "2h"}, args...)...)
	c.Env, c.Stdin, c.WaitDelay = j.env, in, 30*time.Second
	c.Cancel = func() error { return interrupt(c.Process) }
	low(c)
	var msg strings.Builder
	c.Stderr = &capped{&msg, 64 << 10}
	out, err := c.StdoutPipe()
	if err != nil {
		return err
	}
	if err := c.Start(); err != nil {
		return err
	}
	s := bufio.NewScanner(out)
	s.Buffer(nil, 8<<20)
	for s.Scan() {
		if line != nil {
			line(s.Bytes())
		}
	}
	io.Copy(io.Discard, out)
	if err := c.Wait(); err != nil {
		return &resticError{err, tail(msg.String(), err), msg.String()}
	}
	return nil
}

type resticError struct {
	err  error
	last string
	all  string
}

func (e *resticError) Unwrap() error { return e.err }
func (e *resticError) Error() string {
	var x struct {
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(e.last), &x) == nil && x.Message != "" {
		return x.Message
	}
	return e.last
}

type capped struct {
	w *strings.Builder
	n int
}

func (c *capped) Write(p []byte) (int, error) {
	if c.w.Len() < c.n {
		c.w.Write(p)
	}
	return len(p), nil
}

// save makes one version. from and span place it in the progress of the whole.
func (j *job) save(in io.Reader, from, span float64, args ...string) error {
	a := []string{"backup", "--json", "--host", "pc"}
	if j.plan.Limit > 0 {
		a = append([]string{"--limit-upload", fmt.Sprint(j.plan.Limit)}, a...)
	}
	err := j.restic(in, func(b []byte) {
		var m struct {
			Type  string  `json:"message_type"`
			Part  float64 `json:"percent_done"`
			Done  int64   `json:"bytes_done"`
			Total int64   `json:"total_bytes"`
			Added int64   `json:"data_added"`
			Sum   int64   `json:"total_bytes_processed"`
		}
		if json.Unmarshal(b, &m) != nil {
			return
		}
		switch m.Type {
		case "status":
			j.prog(from+span*m.Part, m.Done, m.Total)
		case "summary":
			j.run.Added += m.Added
			j.run.Bytes += m.Sum
			j.run.Total = j.run.Bytes
		}
	}, append(a, args...)...)
	if code(err) != 3 {
		return err
	}
	// 3: a version was made, without the files that could not be read.
	var e *resticError
	errors.As(err, &e)
	for _, l := range strings.Split(e.all, "\n") {
		var m struct {
			Type  string `json:"message_type"`
			Item  string `json:"item"`
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(l), &m) == nil && m.Type == "error" && m.Item != "" {
			j.warn = append(j.warn, m.Item)
		}
	}
	if len(j.warn) == 0 {
		j.warn = append(j.warn, "some files could not be read")
	}
	return nil
}
