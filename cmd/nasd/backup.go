package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Cloud sync uses rclone. Versioned backup uses restic with rclone as its
// transport, so both reach the same list of destinations.

type field struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Hint   string `json:"hint"`
	Secret bool   `json:"secret"`
	Need   bool   `json:"need"`
}

type remoteType struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Fields []field `json:"fields"`
}

var oauthHint = "在有瀏覽器的電腦上執行 rclone authorize，再把得到的整段 JSON 貼上"

var remoteTypes = []remoteType{
	{"s3", "S3 相容儲存", []field{
		{"provider", "服務商", "", false, true}, {"endpoint", "端點網址", "AWS 可留空", false, false}, {"region", "區域", "例如 ap-northeast-1", false, false},
		{"access_key_id", "Access Key", "", false, true}, {"secret_access_key", "Secret Key", "", true, true}}},
	{"webdav", "WebDAV", []field{{"url", "網址", "https://…", false, true}, {"user", "帳號", "", false, false}, {"pass", "密碼", "", true, false}}},
	{"sftp", "SFTP", []field{{"host", "主機", "", false, true}, {"port", "連接埠", "22", false, false}, {"user", "帳號", "", false, true}, {"pass", "密碼", "", true, true}}},
	{"smb", "SMB（另一台 NAS 或 Windows）", []field{{"host", "主機", "", false, true}, {"user", "帳號", "", false, true}, {"pass", "密碼", "", true, true}}},
	{"ftp", "FTP", []field{{"host", "主機", "", false, true}, {"user", "帳號", "", false, true}, {"pass", "密碼", "", true, true}}},
	{"b2", "Backblaze B2（原生）", []field{{"account", "Key ID", "", false, true}, {"key", "Application Key", "", true, true}}},
	{"azureblob", "Azure Blob", []field{{"account", "帳戶名稱", "", false, true}, {"key", "金鑰", "", true, true}}},
	{"drive", "Google 雲端硬碟", []field{{"token", "授權碼", oauthHint + "（rclone authorize drive）", true, true}}},
	{"onedrive", "OneDrive", []field{{"token", "授權碼", oauthHint + "（rclone authorize onedrive）", true, true}, {"drive_id", "Drive ID", "", false, true}, {"drive_type", "Drive 類型", "personal 或 business", false, true}}},
	{"dropbox", "Dropbox", []field{{"token", "授權碼", oauthHint + "（rclone authorize dropbox）", true, true}}},
}

func findRemoteType(id string) *remoteType {
	for i := range remoteTypes {
		if remoteTypes[i].ID == id {
			return &remoteTypes[i]
		}
	}
	return nil
}

var s3Providers []map[string]string

// providers asks rclone itself, so the list always matches the shipped version.
func providers() []map[string]string {
	if s3Providers != nil {
		return s3Providers
	}
	out, err := run("rclone", "config", "providers")
	var ps []struct {
		Name    string
		Options []struct {
			Name     string
			Examples []struct{ Value, Help string }
		}
	}
	if err != nil || json.Unmarshal([]byte(out), &ps) != nil {
		return []map[string]string{{"id": "AWS", "name": "AWS"}, {"id": "Other", "name": "其他 S3 相容服務"}}
	}
	var r []map[string]string
	for _, p := range ps {
		if p.Name != "s3" {
			continue
		}
		for _, o := range p.Options {
			if o.Name == "provider" {
				for _, e := range o.Examples {
					r = append(r, map[string]string{"id": e.Value, "name": e.Help})
				}
				break
			}
		}
	}
	s3Providers = r
	return r
}

const rcloneConf = "/var/lib/nasd/rclone.conf"

func saveRemote(r Remote) error {
	t := findRemoteType(r.Type)
	if t == nil {
		return errors.New("不支援的類型")
	}
	if strings.TrimSpace(r.Name) == "" {
		return errors.New("請輸入名稱")
	}
	if err := oneLine("名稱", r.Name); err != nil {
		return err
	}
	s := view()
	old := s.remote(r.ID)
	p, err := remoteParams(r, old)
	if err != nil {
		return err
	}
	r.Params = p
	if old == nil {
		r.ID = "r" + randID(6)
	}
	err = update(func(s *State) error {
		if o := s.remote(r.ID); o != nil {
			*o = r
		} else {
			s.Remotes = append(s.Remotes, r)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return writeRclone()
}

// remoteParams checks what was filled in and gives the values for rclone. A
// secret that is left empty stays as it was.
func remoteParams(r Remote, old *Remote) (map[string]string, error) {
	t := findRemoteType(r.Type)
	if t == nil {
		return nil, errors.New("不支援的類型")
	}
	in, was := r.Params, map[string]string{}
	if old != nil && old.Type == r.Type {
		was = old.Params
	}
	p := map[string]string{}
	if r.Type == "s3" {
		var err error
		if in, err = s3Params(in, was); err != nil {
			return nil, err
		}
		if in["no_check_bucket"] != "" { // not a field, only templates have it
			p["no_check_bucket"] = in["no_check_bucket"]
		}
	}
	for _, f := range t.Fields {
		v := strings.TrimSpace(in[f.Key])
		if err := oneLine(f.Label, v); err != nil {
			return nil, err
		}
		if v == "" && f.Secret {
			v = was[f.Key]
		} else if v != "" && f.Key == "pass" {
			o, err := runOpt(cmdOpt{Stdin: v}, "rclone", "obscure", "-")
			if err != nil {
				return nil, err
			}
			v = strings.TrimSpace(o)
		}
		if v == "" && f.Need {
			return nil, errors.New("請填寫" + f.Label)
		}
		if v != "" {
			p[f.Key] = v
		}
	}
	return p, nil
}

func writeRclone() error {
	return writeFile(rcloneConf, rcloneText(view().Remotes, readTokens()), 0o600)
}

// readTokens keeps OAuth tokens that rclone has refreshed in its own file.
func readTokens() map[string]string {
	out := map[string]string{}
	b, _ := os.ReadFile(rcloneConf)
	sec := ""
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "[") {
			sec = strings.Trim(l, "[]")
		} else if v, ok := strings.CutPrefix(l, "token = "); ok {
			out[sec] = v
		}
	}
	return out
}

func rcloneText(rs []Remote, tokens map[string]string) string {
	var b strings.Builder
	for _, r := range rs {
		fmt.Fprintf(&b, "[%s]\ntype = %s\n", r.ID, r.Type)
		keys := []string{}
		for k := range r.Params {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := r.Params[k]
			if k == "token" && tokens[r.ID] != "" && newerToken(tokens[r.ID], v) {
				v = tokens[r.ID]
			}
			fmt.Fprintf(&b, "%s = %s\n", k, v)
		}
		switch r.Type {
		case "webdav":
			b.WriteString("vendor = other\n")
		case "azureblob":
		}
		b.WriteString("\n")
	}
	return b.String()
}

func newerToken(a, b string) bool {
	var x, y struct{ Expiry time.Time }
	json.Unmarshal([]byte(a), &x)
	json.Unmarshal([]byte(b), &y)
	return x.Expiry.After(y.Expiry)
}

func deleteRemote(id string) error {
	s := view()
	for _, t := range s.Tasks {
		if t.Remote == id {
			return fmt.Errorf("排程「%s」正在使用這個連線", t.Name)
		}
	}
	for _, c := range s.Clouds {
		if c.Remote == id {
			return fmt.Errorf("外部資料夾「%s」正在使用這個連線", c.Name)
		}
	}
	if err := update(func(s *State) error {
		s.Remotes = slices.DeleteFunc(s.Remotes, func(r Remote) bool { return r.ID == id })
		return nil
	}); err != nil {
		return err
	}
	return writeRclone()
}

func rcloneLS(id, p string) ([]map[string]any, error) {
	s := view()
	r := s.remote(id)
	if r == nil {
		return nil, errors.New("找不到連線")
	}
	if err := checkRemotePath(p); err != nil {
		return nil, err
	}
	l, err := listRemote(cmdOpt{}, rcloneConf, id+":"+p)
	if err != nil && r.Type == "s3" {
		return nil, s3Error(r.Params, strings.Trim(p, "/"), err)
	}
	return l, err
}

func checkRemotePath(p string) error {
	if slices.Contains(strings.Split(p, "/"), "..") {
		return errors.New("路徑不能包含 ..")
	}
	return oneLine("路徑", p)
}

// ---- tasks ----

func checkTask(s State, t *Task) error {
	if strings.TrimSpace(t.Name) == "" {
		return errors.New("請輸入名稱")
	}
	if err := oneLine("名稱", t.Name); err != nil {
		return err
	}
	c := t.Schedule
	if !slices.Contains([]string{"manual", "hourly", "daily", "weekly", "monthly"}, c.Every) || c.Hour < 0 || c.Hour > 23 || c.Min < 0 || c.Min > 59 || c.Dow < 0 || c.Dow > 6 || c.Every == "monthly" && (c.Dom < 1 || c.Dom > 28) {
		return errors.New("排程時間不正確")
	}
	need := func(max int) error {
		if len(t.Shares) == 0 || max > 0 && len(t.Shares) > max {
			return errors.New("請選擇共享資料夾")
		}
		for _, n := range t.Shares {
			if s.share(n) == nil {
				return fmt.Errorf("找不到共享資料夾：%s", n)
			}
		}
		return nil
	}
	remote := func() error {
		if s.remote(t.Remote) == nil {
			return errors.New("請選擇遠端連線")
		}
		if strings.Trim(t.Path, "/") == "" {
			return errors.New("請輸入遠端路徑，例如 儲存桶名稱/備份")
		}
		return checkRemotePath(t.Path)
	}
	switch t.Type {
	case "snapshot":
		if t.Keep < 1 || t.Keep > 1000 {
			return errors.New("保留份數請用 1 到 1000")
		}
		if err := need(0); err != nil {
			return err
		}
		for _, n := range t.Shares {
			if v := s.volume(s.share(n).Volume); v.FS != "zfs" && v.FS != "btrfs" {
				return fmt.Errorf("「%s」不在 ZFS 或 Btrfs 上，不能建立快照", n)
			}
		}
		return nil
	case "sync":
		if t.Dir != "up" && t.Dir != "down" || t.Mode != "copy" && t.Mode != "sync" {
			return errors.New("同步方向不正確")
		}
		if err := need(1); err != nil {
			return err
		}
		return remote()
	case "backup":
		if t.Keep < 1 || t.Keep > 1000 {
			return errors.New("保留份數請用 1 到 1000")
		}
		if err := need(0); err != nil {
			return err
		}
		return remote()
	case "scrub":
		if s.volume(t.Volume) == nil {
			return errors.New("請選擇儲存空間")
		}
		return nil
	case "smart":
		return nil
	case "script":
		if strings.TrimSpace(t.Script) == "" {
			return errors.New("請輸入指令")
		}
		return nil
	}
	return errors.New("不支援的排程類型")
}

func saveTask(t Task, by string) error {
	t.Owner = by
	return update(func(s *State) error {
		if err := checkTask(*s, &t); err != nil {
			return err
		}
		if o := s.task(t.ID); o != nil {
			if o.Type != t.Type {
				return errors.New("不能更改排程類型")
			}
			t.Password, t.LastRun, t.LastOK, t.LastMsg = o.Password, o.LastRun, o.LastOK, o.LastMsg
			*o = t
			return nil
		}
		t.ID, t.LastRun, t.LastMsg, t.Password = "t"+randID(6), time.Time{}, "", ""
		if t.Type == "backup" {
			t.Password = randID(25)
		}
		s.Tasks = append(s.Tasks, t)
		return nil
	})
}

// due reports whether a task should start in the minute of now.
func due(c Schedule, now time.Time) bool {
	if c.Every == "manual" || now.Minute() != c.Min {
		return false
	}
	switch c.Every {
	case "hourly":
		return true
	case "daily":
		return now.Hour() == c.Hour
	case "weekly":
		return now.Hour() == c.Hour && int(now.Weekday()) == c.Dow
	case "monthly":
		return now.Hour() == c.Hour && now.Day() == c.Dom
	}
	return false
}

func scheduler() {
	last := time.Now().Truncate(time.Minute)
	for {
		time.Sleep(time.Until(last.Add(time.Minute)))
		now := time.Now().Truncate(time.Minute)
		if now.Sub(last) > 10*time.Minute || now.Before(last) {
			last = now.Add(-time.Minute) // the clock jumped
		}
		for m := last.Add(time.Minute); !m.After(now); m = m.Add(time.Minute) {
			for _, t := range view().Tasks {
				if t.Enabled && due(t.Schedule, m) {
					runTask(t.ID)
				}
			}
			for _, h := range view().PCs {
				if h.Enabled && due(h.Schedule, m) {
					if err := runPC(h.ID); err != nil {
						alert("host-"+h.ID, now.Format("0102"), "error", "電腦「"+h.Name+"」沒有備份："+err.Error())
					}
				}
			}
			if m.Minute() == 0 {
				pcCare(m)
			}
		}
		last = now
	}
}

var running = map[string]bool{}
var runMu = make(chan struct{}, 1)

func runTask(id string) (*Job, error) {
	s := view()
	t := s.task(id)
	if t == nil {
		return nil, errors.New("找不到排程")
	}
	runMu <- struct{}{}
	defer func() { <-runMu }()
	if running[id] {
		return nil, errors.New("這個排程正在執行")
	}
	running[id] = true
	start := time.Now()
	return startJob("排程「"+t.Name+"」", func(log func(string)) error {
		err := doTask(*t, log)
		runMu <- struct{}{}
		delete(running, id)
		<-runMu
		update(func(s *State) error {
			if o := s.task(id); o != nil {
				o.LastRun, o.LastOK, o.LastMsg = start, err == nil, "完成"
				if err != nil {
					o.LastMsg = err.Error()
				}
			}
			return nil
		})
		return err
	}), nil
}

const taskLimit = 7 * 24 * time.Hour

func doTask(t Task, log func(string)) error {
	s := view()
	paths := []string{}
	for _, n := range t.Shares {
		h := s.share(n)
		if h == nil || shareLocked(*h) {
			return fmt.Errorf("「%s」已上鎖或尚未掛載", n)
		}
		paths = append(paths, h.path())
	}
	switch t.Type {
	case "snapshot":
		for _, n := range t.Shares {
			if _, err := takeSnap(n, true); err != nil {
				return err
			}
			if err := pruneSnaps(n, t.Keep); err != nil {
				return err
			}
		}
		return nil
	case "sync":
		from, to := paths[0], t.Remote+":"+strings.Trim(t.Path, "/")
		a := []string{"--config", rcloneConf, t.Mode, "--stats", "30s", "--stats-one-line", "-v", "--exclude", "/" + recycleDir + "/**", "--exclude", ".~upload-*", "--exclude", "/.zfs/**", "--exclude", "/" + fnDir + "/**"}
		for _, c := range s.cloudsIn(t.Shares[0]) {
			a = append(a, "--exclude", "/"+rcloneGlob.Replace(c.Name)+"/**") // it is outside already
		}
		if t.Dir == "down" {
			from, to = to, from
		} else if t.Mode == "sync" {
			// An empty source usually means a problem, not a wish to
			// delete the copy in the cloud.
			if dirEmpty(from) {
				return errors.New("來源資料夾是空的，為避免清空雲端資料，已停止同步")
			}
		}
		_, err := runOpt(cmdOpt{Timeout: taskLimit, Log: log}, "rclone", append(a, from, to)...)
		return err
	case "backup":
		if _, err := restic(t, log, "cat", "config"); err != nil {
			if _, err := restic(t, log, "init"); err != nil {
				return err
			}
		}
		a := []string{"backup", "--host", "nas", "--tag", t.ID, "--exclude", recycleDir, "--exclude", ".~upload-*"}
		froze, end := freezeShares(t.Shares, log)
		_, err := runOpt(resticOpt(t, log), froze[0], append(froze[1:], append(a, paths...)...)...)
		end()
		if err != nil {
			return err
		}
		_, err = restic(t, log, "forget", "--host", "nas", "--tag", t.ID, "--group-by", "host,tags", "--keep-last", fmt.Sprint(t.Keep), "--prune")
		return err
	case "scrub":
		return checkVolume(t.Volume, log)
	case "smart":
		ds, err := listDisks()
		if err != nil {
			return err
		}
		for _, d := range ds {
			if d.Smart.OK != nil {
				run("smartctl", "-t", "short", d.Path)
			}
		}
		return nil
	case "script":
		if hardened() {
			// While files are locked, a script keeps root for ordinary work but
			// cannot lift locks, reach the disks or start other services. With
			// root locked it runs as the one who saved it.
			box := scriptBox(s)
			if rootLocked() {
				u := s.user(t.Owner)
				if u == nil || u.off() || !u.Admin {
					return errors.New("root 已鎖定，指令要用管理員的身分執行。請由管理員重新儲存這個排程")
				}
				box = append(box, "--property=User="+u.Name, "--property=CapabilityBoundingSet=", "--property=WorkingDirectory=/")
			}
			_, err := runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "systemd-run", append(box, "/bin/bash", "-c", t.Script)...)
			return err
		}
		_, err := runOpt(cmdOpt{Timeout: 24 * time.Hour, Log: log}, "/bin/bash", "-c", t.Script)
		return err
	}
	return errors.New("不支援的排程類型")
}

func scriptBox(s State) []string {
	a := []string{"--quiet", "--wait", "--collect", "--pipe", "--expand-environment=no", "--unit=nas-script-" + randHex(3)}
	for _, p := range []string{"NoNewPrivileges=yes", "PrivateDevices=yes", "ProtectSystem=strict", "ProtectKernelModules=yes", "ProtectKernelTunables=yes", "ProtectControlGroups=yes", "RestrictNamespaces=yes", "PrivateTmp=yes",
		"CapabilityBoundingSet=CAP_CHOWN CAP_DAC_OVERRIDE CAP_FOWNER CAP_FSETID CAP_SETUID CAP_SETGID CAP_NET_BIND_SERVICE CAP_NET_RAW CAP_KILL",
		// Every way to ask a more powerful process for help. All of /run/systemd
		// can't be hidden, because systemd needs it to build the sandbox.
		"InaccessiblePaths=/var/lib/nasd /run/dbus /run/systemd/private /run/systemd/system /run/docker.sock -/run/containerd -/run/libvirt -/run/nasd -/run/snapd.socket -/run/snapd-snap.socket -/run/udev -/run/lvm -/run/nut"} {
		a = append(a, "--property="+p)
	}
	for _, h := range s.Shares {
		if !shareLocked(h) {
			a = append(a, "--property=ReadWritePaths="+h.path())
		}
	}
	return a
}

func resticOpt(t Task, log func(string)) cmdOpt {
	return cmdOpt{Timeout: taskLimit, Log: log, Env: []string{
		"RESTIC_REPOSITORY=rclone:" + t.Remote + ":" + strings.Trim(t.Path, "/"),
		"RESTIC_PASSWORD=" + t.Password, "RCLONE_CONFIG=" + rcloneConf, "RESTIC_CACHE_DIR=/var/cache/nasd-restic"}}
}

func restic(t Task, log func(string), args ...string) (string, error) {
	return runOpt(resticOpt(t, log), "restic", args...)
}

// frozenRun mounts snapshots over the folders, for the program after "--"
// only. So a backup keeps the paths it always had. -i: the zfs helper would
// refuse a folder that is not empty.
const frozenRun = `while [ "$1" != -- ]; do case "$1" in /*) mount --bind "$1" "$2";; *) mount -i -t zfs -o ro "$1" "$2";; esac || exit 1; shift 2; done; shift; exec "$@"`

// freezeShares takes a snapshot of every folder and returns how to start
// restic so that it reads those: files that change meanwhile stay as they
// were. A folder whose disk has no snapshots is read as it is.
func freezeShares(shares []string, log func(string)) (cmd []string, end func()) {
	var mounts []string
	var ends []func()
	for _, n := range shares {
		v, h, err := snapTarget(n)
		if err != nil {
			log("「" + n + "」不能做快照，直接備份目前的檔案\n")
			continue
		}
		name, err := snapshot(v, h, "", 0)
		if err != nil {
			log("「" + n + "」這次沒有做成快照，直接備份目前的檔案：" + err.Error() + "\n")
			continue
		}
		ends = append(ends, func() {
			if err := deleteSnap(n, name); err != nil {
				event("warn", "備份用的快照沒有刪除：「"+n+"」"+name+"，"+err.Error())
			}
		})
		src := h.dataset() + "@" + name
		if v.FS == "btrfs" {
			src = snapDir(v, h) + "/" + name
		}
		mounts = append(mounts, src, h.path())
	}
	end = func() {
		for _, f := range ends {
			f()
		}
	}
	if len(mounts) == 0 {
		return []string{"restic"}, end
	}
	return slices.Concat([]string{"unshare", "-m", "--propagation", "private", "sh", "-c", frozenRun, "sh"}, mounts, []string{"--", "restic"}), end
}

type Version struct {
	ID    string    `json:"id"`
	Time  time.Time `json:"time"`
	Paths []string  `json:"paths"`
}

func backupTask(id string) (Task, error) {
	s := view()
	t := s.task(id)
	if t == nil || t.Type != "backup" {
		return Task{}, errors.New("找不到備份工作")
	}
	return *t, nil
}

func backupVersions(id string) ([]Version, error) {
	t, err := backupTask(id)
	if err != nil {
		return nil, err
	}
	out, err := restic(t, nil, "snapshots", "--json", "--tag", t.ID)
	if err != nil {
		return nil, err
	}
	var raw []struct {
		Time    time.Time `json:"time"`
		Paths   []string  `json:"paths"`
		ShortID string    `json:"short_id"`
	}
	if err := json.Unmarshal([]byte(out), &raw); err != nil {
		return nil, err
	}
	r := []Version{}
	for i := len(raw) - 1; i >= 0; i-- {
		r = append(r, Version{raw[i].ShortID, raw[i].Time, raw[i].Paths})
	}
	return r, nil
}

var reVersion = regexp.MustCompile(`^[0-9a-f]{8}$`)

// restoreBackup never writes over live data: the files go to a new folder.
func restoreBackup(id, version, share string) (*Job, error) {
	t, err := backupTask(id)
	if err != nil {
		return nil, err
	}
	s := view()
	h := s.share(share)
	if h == nil || shareLocked(*h) || !reVersion.MatchString(version) {
		return nil, errors.New("請選擇版本和目的資料夾")
	}
	dst := filepath.Join(h.path(), "還原-"+time.Now().Format("20060102-150405"))
	return startJob("還原備份「"+t.Name+"」", func(log func(string)) error {
		if _, err := restic(t, log, "restore", version, "--target", dst); err != nil {
			return err
		}
		// Give the restored files the permissions of the folder they are in.
		if _, err := run("chown", "-R", "-h", "root:root", dst); err != nil {
			return err
		}
		if _, err := runOpt(cmdOpt{Timeout: 6 * time.Hour}, "setfacl", "-R", "-P", "--set", aclSpec(*h), dst); err != nil {
			return err
		}
		for _, n := range t.Shares { // the data of functions stays closed, see fnCopies
			if x := s.share(n); x != nil && exists(dst+x.path()+"/"+fnDir) {
				if err := steps(func(string) {}, []string{"setfacl", "-b", dst + x.path() + "/" + fnDir}, []string{"chmod", "700", dst + x.path() + "/" + fnDir}); err != nil {
					return err
				}
			}
		}
		return nil
	}), nil
}
