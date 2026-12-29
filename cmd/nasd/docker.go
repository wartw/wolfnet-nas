package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

//go:embed apps/*.yml
var appFS embed.FS

type AppInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Desc      string `json:"desc"`
	Like      string `json:"like"` // the Synology or fnOS feature it stands in for
	Port      int    `json:"port"`
	Scheme    string `json:"scheme"`
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	URLPort   int    `json:"urlPort"`
	GPU       bool   `json:"gpu"`
}

// The first lines of each template hold its description as "# key: value".
func parseApp(id, text string) AppInfo {
	a := AppInfo{ID: id, Scheme: "http"}
	for _, l := range strings.Split(text, "\n") {
		l, ok := strings.CutPrefix(l, "# ")
		if !ok {
			break
		}
		k, v, _ := strings.Cut(l, ": ")
		switch k {
		case "name":
			a.Name = v
		case "desc":
			a.Desc = v
		case "like":
			a.Like = v
		case "scheme":
			a.Scheme = v
		case "port":
			fmt.Sscan(v, &a.Port)
		}
	}
	return a
}

func dockerPS() ([]map[string]any, error) {
	out, err := runOpt(cmdOpt{Timeout: 20 * time.Second}, "docker", "ps", "-a", "--no-trunc", "--format", "{{json .}}")
	if err != nil {
		return nil, err
	}
	r := []map[string]any{}
	for _, l := range strings.Split(out, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m != nil {
			r = append(r, map[string]any{"id": m["ID"], "name": m["Names"], "image": m["Image"], "state": m["State"], "status": m["Status"], "ports": m["Ports"], "labels": m["Labels"]})
		}
	}
	return r, nil
}

func listApps() []AppInfo {
	out := []AppInfo{}
	s := view()
	up := map[string]bool{}
	if ps, err := dockerPS(); err == nil {
		for _, c := range ps {
			l, _ := c["labels"].(string)
			for _, a := range s.Apps {
				if strings.Contains(l, "com.docker.compose.project=nas-"+a.ID+",") || strings.HasSuffix(l, "com.docker.compose.project=nas-"+a.ID) {
					up[a.ID] = up[a.ID] || c["state"] == "running"
				}
			}
		}
	}
	es, _ := fs.ReadDir(appFS, "apps")
	for _, e := range es {
		id := strings.TrimSuffix(e.Name(), ".yml")
		b, _ := appFS.ReadFile("apps/" + e.Name())
		a := parseApp(id, string(b))
		for _, x := range s.Apps {
			if x.ID == id {
				a.Installed, a.Running, a.URLPort, a.GPU = true, up[id], x.Port, x.GPU
			}
		}
		out = append(out, a)
	}
	for _, x := range s.Apps {
		if _, err := appFS.ReadFile("apps/" + x.ID + ".yml"); err != nil {
			out = append(out, AppInfo{ID: x.ID, Name: x.ID, Desc: "自訂的 Docker Compose 專案", Scheme: "http", Installed: true, Running: up[x.ID], URLPort: x.Port, GPU: x.GPU})
		}
	}
	return out
}

func appDir(a App) string { return path.Join("/", a.Volume, ".apps", a.ID) }

func compose(a App, log func(string), args ...string) error {
	f := []string{"compose", "-p", "nas-" + a.ID, "--project-directory", appDir(a), "-f", appDir(a) + "/compose.yml"}
	if a.GPU {
		f = append(f, "-f", appDir(a)+"/gpu.yml")
	}
	_, err := runOpt(cmdOpt{Timeout: time.Hour, Log: log}, "docker", append(f, args...)...)
	return err
}

type AppReq struct {
	ID      string            `json:"id"`
	Volume  string            `json:"volume"`
	Port    int               `json:"port"`
	Shares  map[string]string `json:"shares"`
	Compose string            `json:"compose"`
}

var reAppShare = regexp.MustCompile(`\{\{share:([a-z]+)(:ro)?\}\}`)

// renderApp fills in a template. Shares are bound by path; the container runs
// with the ids of the person who installs it where the image supports that.
func renderApp(text string, r AppReq, s State, uid, gid, secret string) (string, error) {
	var bad error
	text = reAppShare.ReplaceAllStringFunc(text, func(m string) string {
		k := reAppShare.FindStringSubmatch(m)[1]
		h := s.share(r.Shares[k])
		if h == nil || shareLocked(*h) {
			bad = errors.New("請選擇應用程式要使用的共享資料夾")
			return ""
		}
		if h.Lock.On {
			bad = errLockMount(h.Name)
			return ""
		}
		return h.path()
	})
	if bad != nil {
		return "", bad
	}
	zone, _ := os.ReadFile("/etc/timezone")
	tz := strings.TrimSpace(string(zone))
	if tz == "" {
		tz = "Asia/Taipei"
	}
	return strings.NewReplacer("{{port}}", fmt.Sprint(r.Port), "{{secret}}", firstOf(secret, randID(20)), "{{uid}}", uid, "{{gid}}", gid, "{{tz}}", tz, "{{ip}}", mainIP()).Replace(text), nil
}

// mainIP is the address used for the default route. Binding port 53 to it
// leaves Ubuntu's own resolver on 127.0.0.53 alone.
func mainIP() string {
	c, err := net.Dial("udp", "192.0.2.1:9") // sends nothing
	if err != nil {
		return "0.0.0.0"
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String()
}

func appShares(text string) []string {
	var out []string
	for _, m := range reAppShare.FindAllStringSubmatch(text, -1) {
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	return out
}

func installApp(r AppReq, by string, pin bool) (*Job, error) {
	s := view()
	if !reUser.MatchString(r.ID) {
		return nil, errors.New("名稱只能用小寫英文、數字、_ 和 -")
	}
	for _, a := range s.Apps {
		if a.ID == r.ID {
			return nil, errors.New("已經安裝了")
		}
	}
	if s.volume(r.Volume) == nil || !isMounted("/"+r.Volume) {
		return nil, errors.New("請選擇儲存空間")
	}
	b, err := appFS.ReadFile("apps/" + r.ID + ".yml")
	text := string(b)
	custom := err != nil
	if err != nil {
		if strings.TrimSpace(r.Compose) == "" {
			return nil, errors.New("請貼上 Compose 內容")
		}
		text = r.Compose
	} else {
		if r.Port == 0 {
			r.Port = parseApp(r.ID, text).Port
		}
		if r.Port < 1 || r.Port > 65535 {
			return nil, errors.New("連接埠不正確")
		}
		if l, err := net.Listen("tcp", fmt.Sprintf(":%d", r.Port)); err != nil {
			return nil, fmt.Errorf("連接埠 %d 已被使用，請換一個", r.Port)
		} else {
			l.Close()
		}
		b, _ := os.ReadFile(appDir(App{ID: r.ID, Volume: r.Volume}) + "/compose.yml")
		had := string(b)
		uid, gid, err := ids(by)
		if err != nil {
			return nil, err
		}
		if text, err = renderApp(text, r, s, uid, gid, oldSecret(text, had)); err != nil {
			return nil, err
		}
	}
	a := App{ID: r.ID, Volume: r.Volume, Port: r.Port}
	return startOnce("安裝 "+r.ID, func(log func(string)) error {
		if err := turnOn("docker", log); err != nil {
			return err
		}
		if err := os.MkdirAll(appDir(a), 0o750); err != nil {
			return err
		}
		if err := writeFile(appDir(a)+"/compose.yml", text, 0o600); err != nil {
			return err
		}
		if err := compose(a, log, "config", "-q"); err != nil {
			return err
		}
		if custom {
			if err := checkPowers(a); err != nil {
				return err
			}
		}
		if err := compose(a, log, "up", "-d", "--quiet-pull"); err != nil {
			compose(a, log, "down")
			return err
		}
		if err := update(func(s *State) error { s.Apps = append(s.Apps, a); return nil }); err != nil || !pin {
			return err
		}
		return pinIcon(by, a.ID)
	}), nil
}

func appAction(id, act string) (*Job, error) {
	if act == "remove" { // the data folder stays, so that a reinstall finds it again
		return dropApp(id, false)
	}
	s := view()
	i := slices.IndexFunc(s.Apps, func(a App) bool { return a.ID == id })
	if i < 0 {
		return nil, errors.New("尚未安裝")
	}
	a := s.Apps[i]
	args := map[string][]string{"start": {"up", "-d"}, "stop": {"stop"}, "restart": {"restart"}}[act]
	if act != "update" && args == nil {
		return nil, errors.New("不支援的操作")
	}
	title := map[string]string{"start": "啟動", "stop": "停止", "restart": "重新啟動", "update": "更新"}[act]
	return startJob(title+" "+id, func(log func(string)) error {
		if act == "update" {
			if err := compose(a, log, "pull"); err != nil {
				return err
			}
			return compose(a, log, "up", "-d")
		}
		if err := compose(a, log, args...); err != nil {
			return err
		}
		return nil
	}), nil
}

var reCID = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

func containerAction(id, act string) (string, error) {
	if !reCID.MatchString(id) {
		return "", errors.New("容器編號不正確")
	}
	switch act {
	case "start", "stop", "restart":
		return run("docker", act, id)
	case "remove":
		return run("docker", "rm", id)
	case "logs":
		var all strings.Builder
		_, err := runOpt(cmdOpt{Timeout: 20 * time.Second, Log: func(s string) { all.WriteString(s) }}, "docker", "logs", "--tail", "200", id)
		return all.String(), err
	}
	return "", errors.New("不支援的操作")
}

// ---- deployment ----

func appByID(id string) (App, error) {
	for _, a := range view().Apps {
		if a.ID == id {
			return a, nil
		}
	}
	return App{}, errors.New("尚未安裝")
}

func readCompose(id string) (string, error) {
	a, err := appByID(id)
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(appDir(a) + "/compose.yml")
	return string(b), err
}

// redeploy puts a changed project live, and goes back to the previous file
// when the new one is invalid or does not start.
func redeploy(id, text string) (*Job, error) {
	a, err := appByID(id)
	if err != nil {
		return nil, err
	}
	old, err := readCompose(id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(text) == "" {
		return nil, errors.New("Compose 內容是空的")
	}
	f := appDir(a) + "/compose.yml"
	return startJob("重新部署 "+id, func(log func(string)) error {
		if err := writeFile(f, text, 0o600); err != nil {
			return err
		}
		err := compose(a, log, "config", "-q")
		if err == nil {
			err = checkPowers(a)
		}
		if err == nil {
			err = compose(a, log, "up", "-d", "--remove-orphans", "--quiet-pull")
		}
		if err == nil {
			return writeFile(f+".previous", old, 0o600)
		}
		log("部署失敗，改回原本的設定\n")
		if e := writeFile(f, old, 0o600); e != nil {
			return e
		}
		if e := compose(a, log, "up", "-d", "--remove-orphans"); e != nil {
			return fmt.Errorf("%w；改回原本的設定時也失敗：%v", err, e)
		}
		return err
	}), nil
}

type RunReq struct {
	Name    string `json:"name"`
	Volume  string `json:"volume"`
	Image   string `json:"image"`
	Restart string `json:"restart"`
	Host    bool   `json:"hostNet"`
	Command string `json:"command"`
	MemMB   int    `json:"memMB"`
	CPUs    string `json:"cpus"`
	Ports   []struct {
		Host      int    `json:"host"`
		Container int    `json:"container"`
		Proto     string `json:"proto"`
	} `json:"ports"`
	Mounts []struct {
		Share string `json:"share"`
		Path  string `json:"path"`
		RO    bool   `json:"ro"`
	} `json:"mounts"`
	Env []struct {
		Key string `json:"key"`
		Val string `json:"val"`
	} `json:"env"`
}

var (
	reImage = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]*(@sha256:[0-9a-f]{64})?$|^[a-z0-9][a-z0-9._/:-]*:[A-Za-z0-9._-]+$`)
	reEnv   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)
	reCPUs  = regexp.MustCompile(`^\d{1,3}(\.\d{1,2})?$`)
)

// composeFor turns the "new container" form into a Compose project, so that
// it can later be edited, updated and moved like any other. JSON is valid
// YAML, and encoding it leaves no room for injected keys.
func composeFor(r RunReq, s State) (string, int, error) {
	if !reImage.MatchString(r.Image) {
		return "", 0, errors.New("映像檔名稱不正確，例如 nginx:latest")
	}
	esc := func(v string) string { return strings.ReplaceAll(v, "$", "$$") }
	svc := map[string]any{"image": r.Image}
	switch r.Restart {
	case "no", "always", "unless-stopped", "on-failure":
		svc["restart"] = r.Restart
	default:
		return "", 0, errors.New("重新啟動方式不正確")
	}
	web := 0
	ports := []string{}
	for _, p := range r.Ports {
		if p.Host < 1 || p.Host > 65535 || p.Container < 1 || p.Container > 65535 || p.Proto != "tcp" && p.Proto != "udp" {
			return "", 0, errors.New("連接埠不正確")
		}
		if web == 0 && p.Proto == "tcp" {
			web = p.Host
		}
		ports = append(ports, fmt.Sprintf("%d:%d/%s", p.Host, p.Container, p.Proto))
	}
	if r.Host {
		svc["network_mode"], web = "host", 0
	} else if len(ports) > 0 {
		svc["ports"] = ports
	}
	vols := []map[string]any{}
	for i, m := range r.Mounts {
		if !strings.HasPrefix(m.Path, "/") || path.Clean(m.Path) == "/" || oneLine("路徑", m.Path) != nil {
			return "", 0, errors.New("容器內的路徑要以 / 開頭")
		}
		src := fmt.Sprintf("./data%d", i+1)
		if m.Share != "" {
			h := s.share(m.Share)
			if h == nil || shareLocked(*h) {
				return "", 0, fmt.Errorf("共享資料夾「%s」無法使用", m.Share)
			}
			if h.Lock.On {
				return "", 0, errLockMount(m.Share)
			}
			src = h.path()
		}
		vols = append(vols, map[string]any{"type": "bind", "source": src, "target": esc(m.Path), "read_only": m.RO, "bind": map[string]bool{"create_host_path": true}})
	}
	if len(vols) > 0 {
		svc["volumes"] = vols
	}
	env := map[string]string{}
	for _, e := range r.Env {
		if !reEnv.MatchString(e.Key) {
			return "", 0, fmt.Errorf("環境變數名稱不正確：%s", e.Key)
		}
		env[e.Key] = esc(e.Val)
	}
	if len(env) > 0 {
		svc["environment"] = env
	}
	if c := strings.TrimSpace(r.Command); c != "" {
		svc["command"] = esc(c)
	}
	if r.MemMB > 0 {
		svc["mem_limit"] = fmt.Sprintf("%dm", r.MemMB)
	}
	if r.CPUs != "" {
		if !reCPUs.MatchString(r.CPUs) {
			return "", 0, errors.New("處理器上限不正確，例如 1.5")
		}
		svc["cpus"] = r.CPUs
	}
	b, err := json.MarshalIndent(map[string]any{"services": map[string]any{"app": svc}}, "", "  ")
	return string(b), web, err
}

func deployContainer(r RunReq, by string) (*Job, error) {
	text, web, err := composeFor(r, view())
	if err != nil {
		return nil, err
	}
	if _, err := appFS.ReadFile("apps/" + r.Name + ".yml"); err == nil {
		return nil, errors.New("這個名稱保留給應用商店，請換一個")
	}
	return installApp(AppReq{ID: r.Name, Volume: r.Volume, Port: web, Compose: text}, by, false)
}

func dockerLines(args ...string) ([]map[string]any, error) {
	out, err := runOpt(cmdOpt{Timeout: 40 * time.Second}, "docker", args...)
	if err != nil {
		return nil, err
	}
	r := []map[string]any{}
	for _, l := range strings.Split(out, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m != nil {
			r = append(r, m)
		}
	}
	return r, nil
}

func pullImage(ref string) (*Job, error) {
	if !reImage.MatchString(ref) {
		return nil, errors.New("映像檔名稱不正確，例如 nginx:latest")
	}
	return startJob("下載映像檔 "+ref, func(log func(string)) error {
		_, err := runOpt(cmdOpt{Timeout: 2 * time.Hour, Log: log}, "docker", "pull", "-q", ref)
		return err
	}), nil
}

var reImgID = regexp.MustCompile(`^(sha256:)?[0-9a-f]{12,64}$`)

func removeImage(id string) error {
	if !reImgID.MatchString(id) {
		return errors.New("映像檔編號不正確")
	}
	_, err := run("docker", "rmi", id)
	return err
}

func errLockMount(n string) error {
	return fmt.Errorf("「%s」啟用了檔案上鎖，不能給容器使用，因為無法記錄是誰在讀取", n)
}

// checkPowers refuses projects that could get around file locks: root on the
// host is the only way to remove one, and some container options give just that.
func checkPowers(a App) error { return powersOf(a, hardened()) }

func powersOf(a App, live bool) error {
	args := []string{"compose", "-p", "nas-" + a.ID, "--project-directory", appDir(a), "-f", appDir(a) + "/compose.yml", "config", "--format", "json"}
	if live { // keeps the names of env files, which are read from the host
		args = append(args, "--no-env-resolution")
	}
	out, err := run("docker", args...)
	if err != nil {
		return err
	}
	return composePowers([]byte(out), view(), appDir(a), live)
}

func composePowers(b []byte, s State, own string, live bool) error {
	var c struct {
		Services map[string]struct {
			Privileged bool     `json:"privileged"`
			CapAdd     []string `json:"cap_add"`
			Pid        string   `json:"pid"`
			Security   []string `json:"security_opt"`
			CgroupRule []string `json:"device_cgroup_rules"`
			Devices    []struct {
				Source string `json:"source"`
			} `json:"devices"`
			Volumes []struct {
				Type   string `json:"type"`
				Source string `json:"source"`
			} `json:"volumes"`
			EnvFile   []struct{ Path string } `json:"env_file"`
			LabelFile []string                `json:"label_file"`
			Build     *struct {
				Context    string            `json:"context"`
				Additional map[string]string `json:"additional_contexts"`
				Privileged bool              `json:"privileged"`
				SSH        any               `json:"ssh"`
			} `json:"build"`
			PostStart []struct{ Privileged bool } `json:"post_start"`
			PreStop   []struct{ Privileged bool } `json:"pre_stop"`
		} `json:"services"`
		Secrets map[string]struct{ File string } `json:"secrets"`
		Configs map[string]struct{ File string } `json:"configs"`
		Volumes map[string]struct {
			Opts map[string]string `json:"driver_opts"`
		} `json:"volumes"`
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return err
	}
	no := func(what string) error {
		return errors.New("root 已鎖定或 NAS 上有未到期的檔案鎖定，不能部署可取得主機最高權限的容器：" + what)
	}
	bind := func(src string) error {
		src = path.Clean(src)
		// Docker follows links, and people can make links in their folders.
		if r, err := filepath.EvalSymlinks(src); err == nil {
			src = r
		}
		for i := range s.Shares {
			h := &s.Shares[i]
			if h.Lock.On && (src == h.path() || strings.HasPrefix(src, h.path()+"/") || strings.HasPrefix(h.path()+"/", strings.TrimSuffix(src, "/")+"/")) {
				return errLockMount(h.Name)
			}
		}
		if !live || strings.HasPrefix(src+"/", own+"/") || slices.Contains([]string{"/etc/localtime", "/etc/timezone"}, src) {
			return nil
		}
		for i := range s.Shares {
			if strings.HasPrefix(src+"/", s.Shares[i].path()+"/") {
				return nil
			}
		}
		return no("掛載 " + src)
	}
	for n, v := range c.Services {
		for _, m := range v.Volumes {
			if m.Type == "bind" {
				if err := bind(m.Source); err != nil {
					return err
				}
			}
		}
		if !live {
			continue
		}
		if v.Privileged || v.Pid == "host" || len(v.CgroupRule) > 0 {
			return no(n + " 使用 privileged、pid: host 或 device_cgroup_rules")
		}
		for _, k := range v.CapAdd {
			if !slices.Contains([]string{"NET_ADMIN", "NET_RAW", "NET_BIND_SERVICE", "CHOWN", "SETUID", "SETGID", "FOWNER", "DAC_OVERRIDE", "KILL", "SYS_NICE", "IPC_LOCK"}, strings.TrimPrefix(strings.ToUpper(k), "CAP_")) {
				return no(n + " 的 cap_add " + k)
			}
		}
		for _, o := range v.Security {
			if strings.Contains(o, "unconfined") {
				return no(n + " 的 security_opt " + o)
			}
		}
		files := slices.Clone(v.LabelFile)
		for _, f := range v.EnvFile {
			files = append(files, f.Path)
		}
		if b := v.Build; b != nil {
			if b.Privileged || b.SSH != nil {
				return no(n + " 的 build 設定")
			}
			for _, c := range append(slices.Collect(maps.Values(b.Additional)), b.Context) {
				if strings.HasPrefix(c, "/") {
					files = append(files, c)
				}
			}
		}
		for _, f := range files {
			if err := bind(f); err != nil {
				return err
			}
		}
		for _, h := range append(v.PostStart, v.PreStop...) {
			if h.Privileged {
				return no(n + " 的 privileged 指令")
			}
		}
		for _, d := range v.Devices {
			d.Source = path.Clean(d.Source)
			if !strings.HasPrefix(d.Source, "/dev/dri") && !strings.HasPrefix(d.Source, "/dev/ttyUSB") && !strings.HasPrefix(d.Source, "/dev/ttyACM") && !strings.HasPrefix(d.Source, "/dev/serial/") && d.Source != "/dev/net/tun" {
				return no(n + " 使用裝置 " + d.Source)
			}
		}
	}
	for _, m := range []map[string]struct{ File string }{c.Secrets, c.Configs} {
		for _, x := range m {
			if x.File != "" {
				if err := bind(x.File); err != nil {
					return err
				}
			}
		}
	}
	for _, v := range c.Volumes {
		if d := v.Opts["device"]; d != "" {
			if err := bind(d); err != nil {
				return err
			}
		}
	}
	return nil
}
