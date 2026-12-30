package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"time"
)

// The page on the installation stick that brings a backed-up computer back,
// see pcrestore.go.

var pcPageMu sync.Mutex

const fullRoot = "/nas-full"

// full opens the complete system of the stick, which stays read-only.
func (r *rescue) full() error {
	if exists(fullRoot + "/proc/1") {
		return nil
	}
	if err := r.openMedium(); err != nil {
		return err
	}
	os.MkdirAll(fullRoot, 0o755)
	run("umount", "-R", "-l", fullRoot)
	l := [][]string{{"mount", "-t", "squashfs", "-o", "loop,ro", medium + "/nas/system.squashfs", fullRoot}, {"mount", "-t", "tmpfs", "tmpfs", fullRoot + "/tmp"}}
	for _, d := range []string{"/dev", "/sys", "/proc", "/run"} {
		l = append(l, []string{"mount", "--rbind", d, fullRoot + d})
	}
	// The small system has not started its own loopback, which restic is served on.
	l = append(l, []string{"chroot", fullRoot, "ip", "link", "set", "lo", "up"})
	return steps(func(string) {}, l...)
}

// pcTool runs the restore program. Its messages go to log.
func (r *rescue) pcTool(q pcRestore, log func(string), args ...string) (string, error) {
	if err := r.full(); err != nil {
		return "", err
	}
	b, _ := json.Marshal(q)
	c := exec.Command("chroot", append([]string{fullRoot, "/opt/nas/bin/nasd", "pc-restore"}, args...)...)
	// udev of the small system has no rules for LVM, so LVM makes its devices itself.
	c.Env = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C.UTF-8", "HOME=/tmp", "DM_DISABLE_UDEV=1"}
	c.Stdin = bytes.NewReader(b)
	var e, all strings.Builder
	c.Stderr = &e
	out, err := c.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := c.Start(); err != nil {
		return "", err
	}
	s := bufio.NewScanner(out)
	s.Buffer(nil, 64<<20)
	for s.Scan() {
		if log != nil {
			if s.Text() != "" {
				log(s.Text() + "\n")
			}
		} else {
			all.WriteString(s.Text() + "\n")
		}
	}
	if err := c.Wait(); err != nil {
		if m := strings.TrimSpace(e.String()); m != "" {
			if len(m) > 1500 {
				m = "…" + strings.ToValidUTF8(m[len(m)-1500:], "")
			}
			return "", errors.New(strings.TrimPrefix(m, "nasd: "))
		}
		return "", err
	}
	return all.String(), nil
}

func (r *rescue) pcLook(q pcRestore) error {
	s, err := r.pcTool(q, nil, "look")
	if err != nil {
		return err
	}
	var o pcOffer
	if err := json.Unmarshal([]byte(s), &o); err != nil {
		return errors.New("看不懂 NAS 的回應")
	}
	r.pc, r.look = &q, &o
	return nil
}

var pcRestorePage = template.Must(template.New("").Funcs(template.FuncMap{
	"gb":   func(n int64) string { return fmt.Sprintf("%.1f GB", float64(n)/1e9) },
	"when": func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04") + " UTC" },
}).Parse(`<!DOCTYPE html><html lang="zh-Hant"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>還原備份的電腦</title>
<style>` + rescueCSS + `</style><h1>還原備份的電腦</h1>
{{if .Msg}}<div class="c w" role="alert">{{.Msg}}</div>{{end}}
{{if not .Look}}<form method="post" action="/pc/code"><div class="c"><b>1. 代碼</b><p>在 NAS 網頁的「備份與排程」，按這台電腦的「更多」，再按「還原整台電腦」，把代碼貼到這裡。</p><label>代碼<input name="code" required autocomplete="off"></label><button>連接 NAS</button></div></form>
{{else if not .Look.Need}}<form method="post" action="/pc/version"><div class="c"><b>2. 選擇「{{.Look.Name}}」的版本</b>
{{range $i, $v := .Look.Versions}}<label class="k"><input type="radio" name="v" value="{{$v.ID}}"{{if eq $i 0}} checked{{end}}><span>{{when $v.Time}}　{{gb $v.Size}}</span></label>{{else}}<p>沒有整台電腦的備份。只備份資料夾的電腦，請先安裝系統，再到 NAS 還原檔案。</p>{{end}}
{{if .Look.Versions}}<button>下一步</button>{{end}}</div></form>
{{else}}<form method="post" action="/pc/go">{{range .Look.Notes}}<div class="c w">{{.}}</div>{{end}}
<div class="c"><b>3. 選擇硬碟</b><p>原本的每顆硬碟，都要選一顆這台主機的硬碟。</p>
{{range $i, $n := .Look.Need}}<label>原本的 {{$n.Name}}（{{gb $n.Old}}），至少要 {{gb $n.Size}}<select name="d{{$i}}"><option value="">請選擇</option>{{range $.Disks}}{{if ge .Size $n.Size}}<option value="{{.Path}}">{{.Path}}　{{.GB}}　{{.Model}}{{if .Full}}（裡面有資料）{{end}}</option>{{end}}{{end}}</select></label>{{end}}</div>
<div class="c"><b>4. 開始還原</b><label class="k"><input type="checkbox" name="ok" value="1" required><span>我知道選擇的硬碟會全部清空，無法復原</span></label><button>清空並還原</button></div></form>{{end}}
<form method="post" action="/pc/leave"><button class="s">回到上一頁</button></form></html>`))

func (r *rescue) pcPage(w http.ResponseWriter, q *http.Request) {
	q.Body = http.MaxBytesReader(w, q.Body, 64<<10)
	msg := ""
	fail := func(err error) {
		if err != nil {
			msg = err.Error()
		}
	}
	// Two tabs must not work on it at the same time.
	pcPageMu.Lock()
	defer pcPageMu.Unlock()
	disks := func() []installDisk {
		devs, err := lsblk()
		if err != nil {
			return nil
		}
		return slices.DeleteFunc(installDisks(devs, pvGroups()), func(d installDisk) bool { return d.Why == "volume" || d.Keep != "" })
	}
	if q.Method == "POST" {
		switch q.URL.Path {
		case "/pc/leave":
			if r.look != nil && r.look.Need != nil {
				r.look.Need = nil
				http.Redirect(w, q, "/pc", http.StatusSeeOther)
				return
			}
			r.pc, r.look = nil, nil
			http.Redirect(w, q, "/", http.StatusSeeOther)
			return
		case "/pc/code":
			fail(r.pcLook(pcRestore{Code: strings.TrimSpace(q.FormValue("code"))}))
		case "/pc/version":
			if r.pc != nil {
				fail(r.pcLook(pcRestore{Code: r.pc.Code, Version: q.FormValue("v")}))
			}
		case "/pc/go":
			if r.pc == nil || r.look == nil || len(r.look.Need) == 0 {
				break
			}
			x, ds := *r.pc, disks()
			x.Disks = map[string]string{}
			seen := map[string]bool{}
			for i, n := range r.look.Need {
				t := q.FormValue(fmt.Sprint("d", i))
				if t == "" || seen[t] || !slices.ContainsFunc(ds, func(d installDisk) bool { return d.Path == t && d.Size >= n.Size }) {
					msg = "每顆舊硬碟都要選一顆不同、而且夠大的硬碟"
				}
				seen[t], x.Disks[n.Name] = true, t
			}
			if q.FormValue("ok") != "1" {
				msg = "請先勾選確認"
			}
			if msg == "" {
				r.pc = &x
				go r.job("還原", func(string) {}, func(log func(string)) error {
					_, err := r.pcTool(x, log)
					r.done = err == nil
					return err
				})
				time.Sleep(300 * time.Millisecond)
				http.Redirect(w, q, "/", http.StatusSeeOther)
				return
			}
		}
	}
	rescueHeaders(w)
	pcRestorePage.Execute(w, map[string]any{"Msg": msg, "Look": r.look, "Disks": disks()})
}
