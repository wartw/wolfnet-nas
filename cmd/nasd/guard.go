package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"mime"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

/*
Ransomware on somebody's computer works through that person's SMB connection:
it encrypts file after file and gives each one a new extension. Samba reports
renames and deletions to the journal; when one person turns many known files
into unknown ones within a minute, that person's SMB access is closed, the
folders get a protected snapshot, and older snapshots are no longer pruned.
*/

const (
	guardWindow = time.Minute
	guardLimit  = 20
	guardSnap   = 14 // days
)

type Guard struct {
	Off     bool             `json:"off"`
	Blocked map[string]int64 `json:"blocked"` // user -> time
}

// Extensions that mime does not know but that people do use.
var plainExt = map[string]bool{}

func init() {
	for _, e := range strings.Fields(`txt md log csv tsv json xml yml yaml ini conf cfg sh bat ps1 py js ts css html htm c h cpp cs go rs java php rb sql db sqlite mdb accdb
doc docx docm dot dotx xls xlsx xlsm xlsb ppt pptx pptm pps ppsx pdf odt ods odp rtf pages numbers key one pst ost eml msg vsd vsdx epub mobi
jpg jpeg png gif bmp tif tiff webp heic heif avif svg ico raw cr2 cr3 nef arw dng orf rw2 psd psb ai eps indd xcf cdr sketch fig
mp3 flac wav m4a aac ogg opus wma aiff mp4 m4v mov mkv avi wmv webm mpg mpeg ts mts m2ts vob srt ass sub
zip rar 7z gz tgz bz2 xz zst tar iso img dmg vhd vhdx vmdk vdi qcow2 ova exe msi dll apk ipa deb rpm
dwg dxf stl step stp iges skp blend 3mf obj fbx max prproj aep drp torrent
tmp temp bak old orig part partial crdownload download swp lock wbk xlk ~ new save backup`) {
		plainExt["."+e] = true
	}
}

func knownExt(n string) bool {
	e := strings.ToLower(path.Ext(n))
	if plainExt[e] || mime.TypeByExtension(e) != "" {
		return true
	}
	return false
}

// suspicious: report.docx -> report.docx.k8f2, or -> a7f3.locked
func suspicious(from, to string) bool {
	from, to = path.Base(from), path.Base(to)
	return knownExt(from) && path.Ext(to) != "" && !knownExt(to) && !strings.HasPrefix(to, "~") && !strings.HasPrefix(to, ".")
}

type auditEv struct {
	New                       bool // create_file could make a new file
	User, Share, IP, Op, A, B string
	OK                        bool
}

// parseAudit reads "user|share|ip|operation|ok|args…".
func parseAudit(l string) (auditEv, bool) {
	f := strings.Split(l, "|")
	if len(f) < 6 {
		return auditEv{}, false
	}
	e := auditEv{User: f[0], Share: f[1], IP: f[2], Op: f[3], OK: f[4] == "ok", A: f[5]}
	if len(f) > 6 {
		e.B = f[len(f)-1]
	}
	if e.Op == "create_file" {
		// The reason in the message is not reliable here; smbEntry looks at the file.
		e.New = len(f) > 8 && f[7] != "open"
		return e, true
	}
	// Looking for a file that is not there says nothing.
	return e, !strings.Contains(f[4], "No such file")
}

type guardCount struct{ at []time.Time }

// hit adds one suspicious change and reports whether the limit is reached.
func (g *guardCount) hit(now time.Time) bool {
	g.at = append(slices.DeleteFunc(g.at, func(t time.Time) bool { return now.Sub(t) > guardWindow }), now)
	return len(g.at) >= guardLimit
}

func guardLoop() {
	for {
		c := exec.Command("journalctl", "-f", "-n", "0", "-t", "smbd_audit", "-o", "json", "--output-fields=MESSAGE,_PID")
		out, err := c.StdoutPipe()
		if err == nil {
			err = c.Start()
		}
		if err == nil {
			count := map[string]*guardCount{}
			sc := bufio.NewScanner(out)
			sc.Buffer(nil, 1<<20)
			for sc.Scan() {
				var line struct {
					M   any    `json:"MESSAGE"` // not a string when it is not text
					Pid string `json:"_PID"`
				}
				json.Unmarshal(sc.Bytes(), &line)
				msg, _ := line.M.(string)
				e, ok := parseAudit(msg)
				if !ok {
					continue
				}
				if e.Op == "connect" {
					if n, err := strconv.Atoi(line.Pid); err == nil && e.OK {
						smbJoined(n, e.Share, e.User)
					}
					continue
				}
				s := view()
				h := s.share(e.Share)
				if h == nil {
					continue
				}
				if h.Lock.On {
					smbOp(*h, e)
				}
				if !e.OK || s.Guard.Off || s.user(e.User) == nil || s.Guard.Blocked[e.User] != 0 {
					continue
				}
				bad := false
				switch e.Op {
				case "renameat":
					bad = suspicious(e.A, e.B)
				case "unlinkat":
					// The encrypted copy lies next to the deleted original.
					p := e.A
					if !path.IsAbs(p) {
						p = path.Join(h.path(), p)
					}
					if knownExt(p) && strings.HasPrefix(path.Clean(p), h.path()+"/") {
						m, _ := filepath.Glob(globEscape(p) + ".*")
						bad = slices.ContainsFunc(m, func(x string) bool { return suspicious(p, x) })
					}
				}
				if !bad {
					continue
				}
				if count[e.User] == nil {
					count[e.User] = &guardCount{}
				}
				if count[e.User].hit(time.Now()) {
					delete(count, e.User)
					guardBlock(e.User, fmt.Sprintf("在一分鐘內把至少 %d 個檔案改成不明格式", guardLimit))
				}
			}
			c.Process.Kill()
			c.Wait()
		}
		time.Sleep(5 * time.Second)
	}
}

func globEscape(p string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(p)
}

func guardBlock(name, what string) {
	if s := view(); s.user(name) == nil || s.Guard.Blocked[name] != 0 {
		return
	}
	update(func(s *State) error {
		if s.Guard.Blocked == nil {
			s.Guard.Blocked = map[string]int64{}
		}
		s.Guard.Blocked[name] = time.Now().Unix()
		return nil
	})
	run("smbpasswd", "-d", name)
	closeSMB(name)
	run("usermod", "-L", name) // SFTP and FTP
	run("pkill", "-KILL", "-U", name)
	resetWorkers()
	event("error", "疑似勒索軟體："+name+" "+what+"，已切斷這個帳號的 SMB、SFTP、FTP 和 WebDAV。請先檢查這個人的電腦，再到「使用者」解除")
	opMu.Lock()
	applyShares()
	opMu.Unlock()
	s := view()
	u := s.user(name)
	for i := range s.Shares {
		h := &s.Shares[i]
		if u != nil && access(u, h) == "rw" {
			takeSnapFor(h.Name, false, guardSnap)
		}
	}
}

// closeSMB ends the running connections of one person.
func closeSMB(name string) {
	out, _ := run("smbstatus", "-b")
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) > 2 && f[1] == name {
			if pid, err := strconv.Atoi(f[0]); err == nil && pid > 1 {
				run("kill", "-KILL", f[0])
			}
		}
	}
}

func guardRelease(name string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	u := s.user(name)
	if s.Guard.Blocked[name] == 0 {
		return fmt.Errorf("%s 沒有被封鎖", name)
	}
	if err := update(func(s *State) error { delete(s.Guard.Blocked, name); return nil }); err != nil {
		return err
	}
	os.Remove(alarmFile(name))
	if u != nil && !u.off() {
		run("smbpasswd", "-e", name)
		if u.From != fromDomain {
			run("usermod", "-U", name)
		}
	}
	return applyShares()
}
