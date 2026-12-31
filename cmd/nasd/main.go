package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"maps"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var version = "0.7.12"

//go:embed web
var webFS embed.FS

func main() {
	var err error
	if len(os.Args) > 1 && os.Args[1] == "worker" {
		err = workerMain()
	} else if len(os.Args) > 1 && os.Args[1] == "proxy" {
		err = gateMain()
	} else if len(os.Args) > 1 && os.Args[1] == "fn-store" {
		err = storeMain()
	} else if len(os.Args) > 1 && os.Args[1] == "firewall-off" {
		err = firewallRescue()
	} else if len(os.Args) > 1 && (os.Args[1] == "version" || os.Args[1] == "--version") {
		fmt.Println(version)
	} else if len(os.Args) > 2 && os.Args[1] == "reset-password" {
		if err = loadState(); err == nil {
			var p string
			if p, err = newPassword(os.Args[2]); err == nil {
				run("systemctl", "restart", "nasd")
				fmt.Println("新密碼：", p)
			}
		}
	} else if len(os.Args) > 1 && os.Args[1] == "console" {
		err = consoleMain()
	} else if len(os.Args) > 4 && os.Args[1] == "apply-update" {
		err = applyUpdate(os.Args[2], os.Args[3], os.Args[4])
	} else if len(os.Args) > 2 && os.Args[1] == "go-back" {
		err = goBackMain(os.Args[2])
	} else if len(os.Args) > 1 && os.Args[1] == "start-boot" {
		err = startBoot(20 * time.Second)
	} else if len(os.Args) > 1 && os.Args[1] == "fallback" {
		err = fallback()
	} else if len(os.Args) > 1 && os.Args[1] == "rescue" {
		err = rescueMain(len(os.Args) > 2 && os.Args[2] == "--usb")
	} else if len(os.Args) > 1 && os.Args[1] == "pc-restore" { // inside the system of the stick
		err = pcRestoreMain(os.Args[2:])
	} else if len(os.Args) > 1 && os.Args[1] == "rescue-do" {
		err = rescueDo(os.Args[2:])
	} else if len(os.Args) > 3 && os.Args[1] == "rescue-initrd" { // kernel version, file; for the ISO
		err = makeInitrd(os.Args[2], os.Args[3], os.Args[3]+".conf", func(s string) { fmt.Print(s) })
		os.RemoveAll(os.Args[3] + ".conf")
	} else if len(os.Args) > 2 && os.Args[1] == "rescue-image" {
		err = makeRescue(os.Args[2], func(s string) { fmt.Print(s) })
	} else {
		err = serve()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "nasd:", err)
		os.Exit(1)
	}
}

// newPassword is the way back in for someone with console access.
func newPassword(name string) (string, error) {
	s := view()
	u := s.user(name)
	if u == nil {
		return "", errors.New("找不到帳號")
	}
	p := randID(10)
	r := UserReq{User: *u, Password: p}
	r.Disabled = false
	if err := saveUser(r, false); err != nil {
		return "", err
	}
	return p, update(func(s *State) error { s.user(name).TOTP = ""; return nil })
}

func ids(name string) (string, string, error) {
	u, err := findUser(name)
	if err != nil {
		return "", "", err
	}
	return u.Uid, u.Gid, nil
}

// ---- HTTP helpers ----

func fail(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

type call struct {
	*http.Request
	w http.ResponseWriter
	u *User
}

func (c *call) body(v any) error {
	d := json.NewDecoder(http.MaxBytesReader(c.w, c.Body, 1<<20))
	if err := d.Decode(v); err != nil {
		return errors.New("送出的資料格式不正確")
	}
	return nil
}

type handler func(*call) (any, error)

// guarded checks the session, the role and, for changes, a header that other
// web sites cannot send (cross-site request forgery).
func guarded(admin bool, fn func(w http.ResponseWriter, r *http.Request, u *User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" && r.Header.Get("X-NAS") != "1" {
			fail(w, 403, errors.New("要求被拒絕"))
			return
		}
		u := sessionUser(r)
		if u == nil {
			fail(w, 401, errors.New("請先登入"))
			return
		}
		s := view()
		if admin && !s.allowed(u, r.Method, r.URL.Path) {
			fail(w, 403, errors.New("需要管理員權限"))
			return
		}
		if err := s.refuse(r.Method, r.URL.Path); err != nil {
			fail(w, 404, err)
			return
		}
		fn(w, r, u)
	}
}

func api(admin bool, h handler) http.HandlerFunc {
	return guarded(admin, func(w http.ResponseWriter, r *http.Request, u *User) {
		v, err := h(&call{r, w, u})
		if err != nil {
			fail(w, 400, err)
			return
		}
		if v == nil {
			v = map[string]bool{"ok": true}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(v)
	})
}

func done(err error) (any, error) { return nil, err }

func publicUser(u User) User {
	if u.TOTP != "" {
		u.TOTP = "on"
	}
	u.Hash, u.Icons, u.Seen = "", nil, Seen{}
	return u
}

func audit(c *call, msg string) {
	ip := clientIP(c.Request)
	logEvent(Event{Level: "info", Msg: fmt.Sprintf("%s（%s）%s", c.u.Name, ip, msg), User: c.u.Name, IP: ip})
}

// ---- routes ----

func routes() http.Handler {
	m := http.NewServeMux()
	web, _ := fs.Sub(webFS, "web")
	static := http.FileServerFS(web)
	m.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" && r.Method != "HEAD" {
			http.Error(w, "Method Not Allowed", 405)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		static.ServeHTTP(w, r)
	})
	m.HandleFunc("GET /api/hello", func(w http.ResponseWriter, r *http.Request) {
		host, _ := os.Hostname()
		out := map[string]any{"host": host, "setup": len(view().Users) == 0}
		if u := sessionUser(r); u != nil {
			s := view()
			out["user"] = publicUser(*u)
			out["manage"] = s.managed(u)
			out["desk"] = s.desk(u)
			out["mods"] = s.modsOn()
			if u.Admin {
				out["apps"] = deskApps(s)
			}
			out["files"] = s.mayUse(u, "files")
			out["guide"] = u.Admin && !s.Guided && (len(s.Volumes) == 0 || len(s.Shares) == 0)
			out["vms"] = s.has("vms") && slices.ContainsFunc(s.VMs, func(v VM) bool { return v.seenBy(u) })
		}
		w.Header().Set("Cache-Control", "no-store")
		wjson(w, out)
	})
	m.HandleFunc("POST /api/setup", setup)
	m.HandleFunc("POST /api/login", login)
	m.HandleFunc("POST /api/logout", guarded(false, func(w http.ResponseWriter, r *http.Request, u *User) {
		c, _ := r.Cookie("nas_sid")
		endSession(c.Value)
		wjson(w, map[string]bool{"ok": true})
	}))

	get := func(p string, admin bool, h handler) { m.HandleFunc("GET /api/"+p, api(admin, h)) }
	post := func(p string, admin bool, h handler) { m.HandleFunc("POST /api/"+p, api(admin, h)) }
	del := func(p string, h handler) { m.HandleFunc("DELETE /api/"+p, api(true, h)) }

	// Own account
	post("me/password", false, func(c *call) (any, error) {
		var q struct{ Old, New string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		key := "帳號 " + c.u.Name
		if blocked(key) {
			return nil, errors.New("嘗試次數太多，請稍後再試")
		}
		if verify(c.u.Name, q.Old) == nil {
			failed(key, "驗證密碼")
			return nil, errors.New("目前的密碼不正確")
		}
		if q.New == "" {
			return nil, errors.New("請輸入新密碼")
		}
		return done(saveUser(UserReq{User: *c.u, Password: q.New}, false))
	})
	post("me/name", false, func(c *call) (any, error) {
		var q struct{ Name, Password string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		key := "帳號 " + c.u.Name
		if blocked(key) {
			return nil, errors.New("嘗試次數太多，請稍後再試")
		}
		if verify(c.u.Name, q.Password) == nil {
			failed(key, "驗證密碼")
			return nil, errors.New("密碼不正確")
		}
		audit(c, "把自己的帳號改名成 "+q.Name)
		return done(renameUser(c.u.Name, q.Name))
	})
	post("me/totp", false, func(c *call) (any, error) {
		var q struct{ Secret, Code, Password string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if verify(c.u.Name, q.Password) == nil {
			return nil, errors.New("密碼不正確")
		}
		if q.Secret != "" && !checkTOTP(q.Secret, q.Code) {
			return nil, errors.New("驗證碼不正確，請確認手機時間")
		}
		return done(update(func(s *State) error { s.user(c.u.Name).TOTP = strings.ToUpper(q.Secret); return nil }))
	})

	// What each version changed, and the windows about it
	get("me/news", false, func(c *call) (any, error) { return news(c.u), nil })
	post("me/news", false, func(c *call) (any, error) {
		var q Seen
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return done(closeNews(c.u.Name, q))
	})

	// The home page: icons and widgets
	post("me/desk", false, func(c *call) (any, error) {
		var q struct {
			Home    []string
			Widgets []Widget
			Told    bool
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return done(saveDesk(c.u.Name, q))
	})

	// The store: modules of the NAS and programs in Docker
	get("store", true, func(*call) (any, error) { return storeItems(), nil })
	get("store/{id}/removal", true, func(c *call) (any, error) { return removal(c.PathValue("id"), clientIP(c.Request)), nil })
	post("store/{id}/install", true, func(c *call) (any, error) {
		id := c.PathValue("id")
		var q struct {
			AppReq
			Pin bool `json:"pin"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if modNames[id] != "" {
			audit(c, "安裝模組「"+modNames[id]+"」")
			return addModule(id, c.u.Name, q.Pin)
		}
		q.ID = id
		audit(c, "安裝應用程式 "+id)
		return installApp(q.AppReq, c.u.Name, q.Pin)
	})
	post("store/{id}/remove", true, func(c *call) (any, error) {
		id := c.PathValue("id")
		var q struct {
			Wipe    bool
			Confirm string
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		n := firstOf(modNames[id], appName(id))
		if q.Wipe && q.Confirm != n {
			return nil, errors.New("請輸入「" + n + "」確認刪除資料")
		}
		audit(c, map[bool]string{true: "解除安裝並刪除資料：", false: "解除安裝："}[q.Wipe]+n)
		if modNames[id] != "" {
			return dropModule(id, clientIP(c.Request), q.Wipe)
		}
		return dropApp(id, q.Wipe)
	})

	// System
	get("overview", false, func(c *call) (any, error) {
		o := overview()
		if s := view(); !s.mayManage(c.u, "monitor") {
			return map[string]any{"host": o["host"], "version": version}, nil
		}
		return o, nil
	})
	m.HandleFunc("GET /api/live", guarded(false, liveMonitor))
	m.HandleFunc("GET /api/changes", guarded(false, tellChanges))
	get("jobs", true, func(*call) (any, error) { return listJobs(), nil })
	get("events", true, func(*call) (any, error) { return recentEvents(300), nil })
	logRoutes(get)
	post("power", true, func(c *call) (any, error) {
		var q struct{ Action string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if q.Action != "reboot" && q.Action != "poweroff" {
			return nil, errors.New("不支援的操作")
		}
		audit(c, map[string]string{"reboot": "重新開機", "poweroff": "關機"}[q.Action])
		_, err := run("systemctl", q.Action)
		return nil, err
	})
	post("hostname", true, func(c *call) (any, error) {
		var q struct{ Name string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if !reUser.MatchString(strings.ToLower(q.Name)) || len(q.Name) > 15 || strings.Contains(q.Name, "_") {
			return nil, errors.New("主機名稱只能用英文、數字和 -，最多 15 字")
		}
		_, err := run("hostnamectl", "set-hostname", q.Name)
		return nil, err
	})
	get("notify", true, func(*call) (any, error) { return view().Notify.shown(), nil })
	post("notify", true, func(c *call) (any, error) {
		var q struct {
			Notify
			Test string `json:"test"` // one channel, or "all"
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		n, err := q.Notify.check(view().Notify)
		if err != nil {
			return nil, err
		}
		if err := update(func(s *State) error { s.Notify = n; return nil }); err != nil {
			return nil, err
		}
		if q.Test != "" {
			return done(notify(n, Event{T: time.Now(), Level: "info", Msg: "這是一則測試通知"}, q.Test))
		}
		return nil, nil
	})
	post("notify/chats", true, func(c *call) (any, error) {
		var q struct{ Token string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return telegramChats(firstOf(q.Token, view().Notify.TgToken))
	})

	// Storage
	get("disks", true, func(*call) (any, error) { return listDisks() })
	get("levels", true, func(*call) (any, error) { return levels, nil })
	get("volumes", true, func(*call) (any, error) {
		out := []VolumeInfo{}
		for _, v := range view().Volumes {
			out = append(out, volumeInfo(v))
		}
		return out, nil
	})
	post("volumes", true, func(c *call) (any, error) {
		var q VolumeReq
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "建立儲存空間")
		return createVolume(q)
	})
	post("volumes/{name}/disk", true, func(c *call) (any, error) {
		var q DiskOp
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更 "+c.PathValue("name")+" 的硬碟："+q.Action)
		return volumeDiskOp(c.PathValue("name"), q)
	})
	get("volumes/{name}/change", true, func(c *call) (any, error) {
		s := view()
		v := s.volume(c.PathValue("name"))
		if v == nil {
			return nil, errors.New("找不到儲存空間")
		}
		if placeOf(volumeParts(*v)) != "" {
			return nil, errOnSystem
		}
		m := dataMembers(*v)
		groups := [][]string{}
		if v.Kind == "zfs" {
			g, err := zpoolGroups(v.Name)
			if err != nil {
				return nil, err
			}
			for _, x := range g {
				groups = append(groups, x.Disks)
			}
		}
		return map[string]any{"options": changeOptions(*v, len(m)), "members": m, "groups": groups}, nil
	})
	post("volumes/{name}/change/check", true, func(c *call) (any, error) {
		var q ChangeReq
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return offerPlan(c.PathValue("name"), q)
	})
	post("volumes/{name}/change", true, func(c *call) (any, error) {
		var q ChangeReq
		if err := c.body(&q); err != nil {
			return nil, err
		}
		j, err := startChange(c.PathValue("name"), q)
		if err == nil {
			audit(c, "開始"+j.Title)
		}
		return j, err
	})
	post("volumes/{name}/scrub", true, func(c *call) (any, error) {
		n := c.PathValue("name")
		return startJob("檢查資料 "+n, func(log func(string)) error { return checkVolume(n, log) }), nil
	})
	get("care", true, func(*call) (any, error) {
		names := []string{}
		for _, t := range careTargets() {
			names = append(names, t.Name)
		}
		return map[string]any{"conf": view().Care.orDefault(), "names": names, "results": careAll()}, nil
	})
	post("care", true, func(c *call) (any, error) {
		var q CareConf
		if err := c.body(&q); err != nil {
			return nil, err
		}
		q.Set = true
		if err := q.check(); err != nil {
			return nil, err
		}
		audit(c, "變更自動檢查與最佳化的設定")
		return done(update(func(s *State) error { s.Care = q; return nil }))
	})
	get("sysdisk", true, func(*call) (any, error) {
		return struct {
			sysMirror
			Data sysData `json:"data"`
		}{systemMirror(), systemData()}, nil
	})
	post("sysdisk/volume", true, func(c *call) (any, error) {
		var q sysVolumeReq
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "在系統碟建立儲存空間")
		return createSysVolume(q)
	})
	post("sysdisk/grow", true, func(c *call) (any, error) {
		var q struct{ Confirm string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "把系統碟的剩餘空間交給系統")
		return growSystem(q.Confirm)
	})
	post("sysdisk/replace", true, func(c *call) (any, error) {
		var q sysReplace
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "更換系統硬碟")
		return replaceSystemDisk(q)
	})
	get("health", true, func(*call) (any, error) { return view().Health.orDefault(), nil })
	post("health", true, func(c *call) (any, error) {
		var q HealthConf
		if err := c.body(&q); err != nil {
			return nil, err
		}
		q.Set = true
		if err := q.check(); err != nil {
			return nil, err
		}
		audit(c, "變更硬碟風險門檻")
		return done(update(func(s *State) error { s.Health = q; return nil }))
	})
	post("care/check", true, func(*call) (any, error) { return startJob("檢查所有資料", checkAll), nil })
	post("care/tidy", true, func(*call) (any, error) { return startJob("最佳化", tidyAll), nil })
	post("care/stop", true, func(c *call) (any, error) {
		var q struct{ Name string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return done(stopCheck(q.Name))
	})
	del("volumes/{name}", func(c *call) (any, error) {
		if c.FormValue("confirm") != c.PathValue("name") {
			return nil, errors.New("請輸入儲存空間名稱以確認刪除")
		}
		audit(c, "刪除儲存空間 "+c.PathValue("name"))
		return deleteVolume(c.PathValue("name"))
	})

	get("foreign", true, func(*call) (any, error) { return foreignVolumes(), nil })
	post("foreign/{id}/adopt", true, func(c *call) (any, error) {
		var q struct{ Key string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "加回儲存空間")
		return adoptVolume(c.PathValue("id"), q.Key)
	})
	post("foreign/{id}/restore", true, func(c *call) (any, error) {
		var q struct{ Key string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "接回舊 NAS")
		return restoreNAS(c.PathValue("id"), q.Key)
	})
	get("recovery", true, func(*call) (any, error) { return recoveryStatus(), nil })
	post("recovery", true, func(c *call) (any, error) {
		var q struct{ Password, Old string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if verify(c.u.Name, q.Password) == nil {
			return nil, errors.New("你的登入密碼不正確")
		}
		audit(c, "建立新的復原金鑰")
		k, err := newRecovery(q.Old)
		return map[string]string{"key": k}, err
	})
	post("shares/{name}/passphrase", true, func(c *call) (any, error) {
		var q struct{ Old, New string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更加密密碼 "+c.PathValue("name"))
		return done(setPassphrase(c.PathValue("name"), q.Old, q.New))
	})

	// Updates and ransomware guard
	get("updates", true, func(*call) (any, error) {
		vs := map[string]string{"nasd": version}
		for _, t := range tools {
			vs[t.Name] = t.Version("/opt/nas/bin/" + t.Name)
		}
		return map[string]any{"conf": view().Updates, "status": updateStatus(), "now": time.Now().Format("2006/01/02 15:04 MST"), "versions": vs, "previous": previousInfo()}, nil
	})
	post("updates", true, func(c *call) (any, error) {
		var q UpdateConf
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if q.Hour < 0 || q.Hour > 23 || q.Day < 0 || q.Day > 7 {
			return nil, errors.New("時間不正確")
		}
		if u, err := url.Parse(q.Source); q.Source != "" && (err != nil || u.Scheme != "https" || u.Host == "" || oneLine("網址", q.Source) != nil) {
			return nil, errors.New("更新來源要是 https:// 開頭的網址")
		}
		audit(c, "變更自動更新設定")
		was := view().Updates.Source
		err := update(func(s *State) error { q.Bad = s.Updates.Bad; s.Updates = q; return nil })
		if err == nil && q.Source != was {
			setNext(updHead{}) // the other source may not have it
		}
		return done(err)
	})
	get("updates/release", true, func(*call) (any, error) {
		return map[string]any{"now": osRelease("PRETTY_NAME"), "blocks": releaseBlocks(), "tested": tested(updateStatus().Release.Found), "auto": releaseWait.Hours() / 24}, nil
	})
	get("updates/release/progress", true, func(*call) (any, error) { return releaseProgress(), nil })
	post("updates/release", true, func(c *call) (any, error) {
		var q struct{ Confirm string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if q.Confirm != updateStatus().Release.Found || q.Confirm == "" {
			return nil, errors.New("請輸入新的版本號碼確認")
		}
		audit(c, "開始升級 Ubuntu 大版本")
		return done(startRelease())
	})
	post("updates/check", true, func(c *call) (any, error) {
		if len(updates.busy) > 0 {
			return nil, errors.New("正在檢查更新")
		}
		return startJob("檢查更新", func(log func(string)) error {
			defer func() { go listCVEs(true) }()
			return errors.Join(checkUpdates(true, log), selfRound(log, false), checkRelease())
		}), nil
	})
	get("updates/self", true, func(*call) (any, error) {
		v, err := latestSelf(view().Updates)
		return map[string]any{"latest": v, "newer": newer(v, version), "bad": v != "" && view().Updates.Bad["nasd"] == v}, err
	})
	post("updates/self", true, func(c *call) (any, error) {
		if v, err := latestSelf(view().Updates); err != nil {
			return nil, err
		} else if !newer(v, version) {
			return map[string]any{"latest": version}, nil
		}
		audit(c, "從更新來源安裝 NAS 主程式")
		return startJob("更新 NAS 主程式", func(log func(string)) error { return selfRound(log, true) }), nil
	})
	post("updates/upload", true, func(c *call) (any, error) {
		if err := cleanUpdate(); err != nil {
			return nil, err
		}
		audit(c, "上傳 NAS 主程式更新檔")
		body := http.MaxBytesReader(c.w, c.Body, updMax)
		err := putUpdate(body)
		if err != nil {
			io.Copy(io.Discard, body) // a browser shows the answer only after it has sent everything
		}
		return done(err)
	})
	get("updates/usb", true, func(*call) (any, error) { return usbUpdates() })
	post("updates/usb", true, func(c *call) (any, error) {
		var q screenWish
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "從 USB 隨身碟更新 NAS 主程式："+q.Name)
		return done(updateFromUSB(q.Dev, q.Name))
	})
	post("updates/back", true, func(c *call) (any, error) {
		audit(c, "改回上一版 NAS 主程式")
		return done(goBack(c.u.Name))
	})
	get("rescue", true, func(*call) (any, error) {
		ds, err := listDisks()
		if err != nil {
			return nil, err
		}
		ds = slices.DeleteFunc(ds, func(d Disk) bool { return d.Tran != "usb" || d.Use == "volume" || d.Use == "system" })
		return map[string]any{"sticks": ds}, nil
	})
	post("rescue/stick", true, func(c *call) (any, error) {
		var q struct{ Disk, Confirm string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "製作救援 USB："+q.Disk)
		return rescueStick(q.Disk, q.Confirm)
	})
	get("root", true, func(*call) (any, error) {
		return map[string]any{"at": view().RootLock, "blocks": rootBlocks()}, nil
	})
	post("root/lock", true, func(c *call) (any, error) {
		var q struct {
			Confirm, Password string
			Accept            bool
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if q.Confirm != "鎖定 root" || !q.Accept {
			return nil, errors.New("請先確認所有說明")
		}
		key := "帳號 " + c.u.Name
		if blocked(key) {
			return nil, errors.New("嘗試次數太多，請稍後再試")
		}
		if verify(c.u.Name, q.Password) == nil {
			failed(key, "驗證密碼")
			return nil, errors.New("密碼不正確")
		}
		audit(c, "鎖定 root")
		return startRootLock(c.u.Name)
	})
	get("guard", true, func(*call) (any, error) {
		g := view().Guard
		files := map[string][]string{}
		for k := range g.Blocked {
			if b, err := os.ReadFile(alarmFile(k)); err == nil {
				files[k] = strings.Split(strings.TrimSpace(string(b)), "\n")
			}
		}
		b, _ := os.ReadFile(passFile())
		last, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		return map[string]any{"off": g.Off, "blocked": g.Blocked, "files": files, "pass": last}, nil
	})
	post("guard/check", true, func(c *call) (any, error) {
		select {
		case passAsk <- true:
		default:
		}
		return done(nil)
	})
	post("guard", true, func(c *call) (any, error) {
		var q struct{ Off bool }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, map[bool]string{true: "關閉", false: "開啟"}[q.Off]+"勒索偵測")
		return done(update(func(s *State) error { s.Guard.Off = q.Off; return nil }))
	})
	post("guard/release/{name}", true, func(c *call) (any, error) {
		audit(c, "解除封鎖 "+c.PathValue("name"))
		return done(guardRelease(c.PathValue("name")))
	})

	// Backup of other computers
	get("pcs", true, func(*call) (any, error) {
		type info struct {
			PC
			Live pcLive `json:"live"`
			Busy bool   `json:"busy"`
		}
		out := []info{}
		for _, h := range view().PCs {
			i := info{PC: h}
			i.Token, i.Old, i.Password, i.Back = "", nil, "", ""
			if i.Hook != "" {
				i.Hook = "on"
			}
			if h.Site != nil {
				x := *h.Site
				x.Key = ""
				i.Site = &x
			}
			h.live(func(l *pcLive) bool { i.Live, i.Busy = *l, l.busy; return false })
			out = append(out, i)
		}
		return out, nil
	})
	get("pcs/refused", true, func(*call) (any, error) { return refusedNow(time.Now()), nil })
	get("pcdiag", true, func(*call) (any, error) { return diagViews(), nil })
	m.HandleFunc("GET /api/pcdiag/{id}", guarded(true, func(w http.ResponseWriter, r *http.Request, _ *User) {
		x, err := diagGet(r.PathValue("id"))
		if err != nil {
			fail(w, 404, err)
			return
		}
		// Others wrote it: a browser must save it and never open it as a page.
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "sandbox; default-src 'none'")
		w.Header().Set("Content-Disposition", `attachment; filename="nas-diag-`+x.At.Format("20060102-150405")+`.txt"`)
		io.WriteString(w, "\ufeff"+strings.ReplaceAll(x.text(), "\n", "\r\n"))
	}))
	del("pcdiag/{id}", func(c *call) (any, error) { return done(diagDelete(c.PathValue("id"))) })
	post("pcs/{id}/diag", true, func(c *call) (any, error) { return done(wantDiag(c.PathValue("id"))) })
	m.HandleFunc("GET /api/pcs/setup.exe", guarded(true, func(w http.ResponseWriter, r *http.Request, _ *User) {
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeFile(w, r, agentFile("nas-agent-windows-amd64.exe"))
	}))
	post("pcs", true, func(c *call) (any, error) {
		var h PC
		if err := c.body(&h); err != nil {
			return nil, err
		}
		audit(c, "儲存電腦「"+h.Name+"」的備份設定")
		id, code, err := savePC(h, c.Host)
		return pcAnswer(id, code), err
	})
	post("pcs/{id}/code", true, func(c *call) (any, error) {
		audit(c, "重新產生備份電腦的代碼")
		code, err := newCode(c.PathValue("id"), c.Host)
		return pcAnswer(c.PathValue("id"), code), err
	})
	post("pcs/{id}/back", true, func(c *call) (any, error) {
		audit(c, "產生還原整台電腦的代碼")
		code, err := backCode(c.PathValue("id"), c.Host)
		return map[string]string{"code": code}, err
	})
	post("pcs/{id}/hook", true, func(c *call) (any, error) {
		var q struct{ Off bool }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更啟動備份的網址")
		return newHook(c.PathValue("id"), c.Host, q.Off)
	})
	post("pcs/{id}/look", true, func(c *call) (any, error) {
		var q struct{ Accept string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return siteLook(c.PathValue("id"), q.Accept)
	})
	post("pcs/{id}/versions/{ver}/disks", true, func(c *call) (any, error) {
		var q struct{ Share string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		h, err := pcVersion(c.PathValue("id"), c.PathValue("ver"))
		if err != nil {
			return nil, err
		}
		audit(c, "還原「"+h.Name+"」的磁碟檔")
		return h.partTo(c.PathValue("ver"), q.Share)
	})
	post("pcs/{id}/run", true, func(c *call) (any, error) { return done(runPC(c.PathValue("id"))) })
	post("pcs/{id}/stop", true, func(c *call) (any, error) { return done(stopPC(c.PathValue("id"))) })
	del("pcs/{id}", func(c *call) (any, error) {
		s := view()
		h := s.pc(c.PathValue("id"))
		if h == nil || c.FormValue("confirm") != h.Name {
			return nil, errors.New("請輸入電腦名稱確認刪除")
		}
		audit(c, "刪除電腦「"+h.Name+"」和它的全部備份")
		return deletePC(h.ID)
	})
	get("pcs/{id}/versions", true, func(c *call) (any, error) {
		s := view()
		h := s.pc(c.PathValue("id"))
		if h == nil {
			return nil, errors.New("找不到這台電腦")
		}
		return h.versions()
	})
	get("pcs/{id}/versions/{ver}/files", true, func(c *call) (any, error) {
		h, err := pcVersion(c.PathValue("id"), c.PathValue("ver"))
		if err != nil {
			return nil, err
		}
		return h.list(c.PathValue("ver"), c.FormValue("path"))
	})
	m.HandleFunc("GET /api/pcs/{id}/versions/{ver}/get", guarded(true, func(w http.ResponseWriter, r *http.Request, u *User) {
		h, err := pcVersion(r.PathValue("id"), r.PathValue("ver"))
		if err != nil {
			fail(w, 400, err)
			return
		}
		audit(&call{r, w, u}, "下載電腦「"+h.Name+"」的備份："+r.FormValue("path"))
		h.download(w, r, r.PathValue("ver"), r.FormValue("path"), r.FormValue("dir") == "1")
	}))
	post("pcs/{id}/versions/{ver}/restore", true, func(c *call) (any, error) {
		var q struct{ Path, Share string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		h, err := pcVersion(c.PathValue("id"), c.PathValue("ver"))
		if err != nil {
			return nil, err
		}
		audit(c, "還原電腦「"+h.Name+"」的備份："+q.Path)
		return h.restoreTo(c.PathValue("ver"), q.Path, q.Share)
	})

	// Shares and snapshots
	get("shares/{name}/log", true, func(c *call) (any, error) {
		s := view()
		h := s.share(c.PathValue("name"))
		if h == nil {
			return nil, errors.New("找不到共享資料夾")
		}
		return readOps(*h, c.FormValue("q"), 1000), nil
	})
	get("shares", true, func(*call) (any, error) {
		type info struct {
			Share
			Locked   bool  `json:"locked"`
			LockLeft int64 `json:"lockLeft"`
			Snapshot bool  `json:"snapshot"`
		}
		s := view()
		out := []info{}
		for _, h := range s.Shares {
			v := s.volume(h.Volume)
			out = append(out, info{h, shareLocked(h), lockLeft(h), v != nil && (v.FS == "zfs" || v.FS == "btrfs")})
		}
		return out, nil
	})
	type shareReq struct {
		Share
		Create     bool   `json:"create"`
		Passphrase string `json:"passphrase"`
		Confirm    bool   `json:"confirm"` // for locks over 90 days
	}
	post("shares", true, func(c *call) (any, error) {
		var q shareReq
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if !c.u.Admin {
			// Locks cannot be undone, so only administrators set them.
			var now LockPolicy
			s := view()
			if h := s.share(q.Name); h != nil && !q.Create {
				now = h.Lock
			}
			if a, b := fmt.Sprintf("%v", q.Lock), fmt.Sprintf("%v", now); q.Lock.On && a != b || now.On && a != b {
				return nil, errors.New("只有管理員能變更檔案上鎖")
			}
		}
		if q.Create {
			audit(c, "建立共享資料夾 "+q.Name)
			return done(createShare(q.Share, q.Passphrase, q.Confirm))
		}
		audit(c, "修改共享資料夾 "+q.Name)
		return done(updateShare(q.Share, q.Confirm))
	})
	del("shares/{name}", func(c *call) (any, error) {
		if c.FormValue("confirm") != c.PathValue("name") {
			return nil, errors.New("請輸入資料夾名稱以確認刪除")
		}
		audit(c, "刪除共享資料夾 "+c.PathValue("name"))
		return done(deleteShare(c.PathValue("name")))
	})
	post("shares/{name}/lock", true, func(c *call) (any, error) {
		var q struct {
			Lock       bool
			Passphrase string
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return done(lockShare(c.PathValue("name"), q.Lock, q.Passphrase))
	})
	get("shares/{name}/snapshots", true, func(c *call) (any, error) { return snapsWithSizes(c.PathValue("name")) })
	post("shares/{name}/snapshots", true, func(c *call) (any, error) {
		_, err := takeSnap(c.PathValue("name"), false)
		return nil, err
	})
	post("shares/{name}/snapshots/{snap}/changes", true, func(c *call) (any, error) {
		var q struct {
			Now bool `json:"now"` // compare with the present, not with the snapshot before
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return startDiff(c.PathValue("name"), c.PathValue("snap"), q.Now)
	})
	get("shares/{name}/snapshots/{snap}/changes", true, func(c *call) (any, error) {
		skip, _ := strconv.Atoi(c.FormValue("skip"))
		return readDiff(c.PathValue("name"), c.FormValue("id"), c.FormValue("kind"), c.FormValue("q"), skip)
	})
	del("shares/{name}/snapshots/{snap}/changes", func(c *call) (any, error) {
		endDiff(c.PathValue("name"), c.FormValue("id"))
		return nil, nil
	})
	post("shares/{name}/snapshots/{snap}/restore", true, func(c *call) (any, error) {
		audit(c, "還原快照 "+c.PathValue("name"))
		return restoreSnap(c.PathValue("name"), c.PathValue("snap"))
	})
	del("shares/{name}/snapshots/{snap}", func(c *call) (any, error) {
		return done(deleteSnap(c.PathValue("name"), c.PathValue("snap")))
	})

	// Network, time, names and certificates
	get("network", true, func(*call) (any, error) {
		c := view().Net
		if !c.On {
			c = currentNet()
		}
		return map[string]any{"conf": c, "ports": ports(), "now": interfaces(), "trial": netTrialLeft()}, nil
	})
	post("network", true, func(c *call) (any, error) {
		var q NetConf
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if n := view().sharedBy(q); n != "" {
			return nil, errors.New("虛擬機「" + n + "」還在共用這個網路，請先更改它的網路卡")
		}
		audit(c, "變更網路設定")
		return done(saveNet(q))
	})
	post("network/keep", true, func(c *call) (any, error) {
		audit(c, "確認網路設定")
		return done(keepNet())
	})
	get("gateway", true, func(*call) (any, error) { return gatewayInfo(), nil })
	post("gateway/ports", true, func(c *call) (any, error) {
		var q struct {
			HTTP  int `json:"http"`
			HTTPS int `json:"https"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更代理的連接埠")
		return done(changeGateway(func(g *Gateway) error { g.HTTP, g.HTTPS = q.HTTP, q.HTTPS; return nil }))
	})
	post("gateway/test", true, func(c *call) (any, error) {
		var q struct {
			To   string `json:"to"`
			Port int    `json:"port"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return done(testTarget(q.To, q.Port))
	})
	post("gateway/rules", true, func(c *call) (any, error) {
		var q ProxyRule
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "儲存代理規則 "+q.Host)
		return done(changeGateway(func(g *Gateway) error {
			if g.HTTPS == 0 {
				g.HTTP, g.HTTPS = 80, 443
				if freePort("tcp:80") != nil {
					g.HTTP = 0
				}
			}
			if q.ID == "" {
				q.ID = randHex(4)
				g.Rules = append(g.Rules, q)
				return nil
			}
			i := slices.IndexFunc(g.Rules, func(r ProxyRule) bool { return r.ID == q.ID })
			if i < 0 {
				return errors.New("找不到這條規則")
			}
			g.Rules[i] = q
			return nil
		}))
	})
	del("gateway/rules/{id}", func(c *call) (any, error) {
		audit(c, "刪除代理規則")
		return done(changeGateway(func(g *Gateway) error {
			g.Rules = slices.DeleteFunc(g.Rules, func(r ProxyRule) bool { return r.ID == c.PathValue("id") })
			return nil
		}))
	})
	post("gateway/forwards", true, func(c *call) (any, error) {
		var q Forward
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "儲存連接埠轉發 "+q.Name)
		return done(changeGateway(func(g *Gateway) error {
			if q.ID == "" {
				q.ID = randHex(4)
				g.Forwards = append(g.Forwards, q)
				return nil
			}
			i := slices.IndexFunc(g.Forwards, func(f Forward) bool { return f.ID == q.ID })
			if i < 0 {
				return errors.New("找不到這條規則")
			}
			g.Forwards[i] = q
			return nil
		}))
	})
	del("gateway/forwards/{id}", func(c *call) (any, error) {
		audit(c, "刪除連接埠轉發")
		return done(changeGateway(func(g *Gateway) error {
			g.Forwards = slices.DeleteFunc(g.Forwards, func(f Forward) bool { return f.ID == c.PathValue("id") })
			return nil
		}))
	})
	get("firewall", true, func(c *call) (any, error) { return firewallInfo(clientIP(c.Request)), nil })
	post("firewall", true, func(c *call) (any, error) {
		var q Firewall
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更防火牆")
		return done(saveFirewall(q, c.Request))
	})
	post("firewall/autoblock", true, func(c *call) (any, error) {
		var q AutoBlock
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更自動封鎖")
		return done(saveAutoBlock(q))
	})
	post("firewall/block", true, func(c *call) (any, error) {
		var q struct {
			IP    string `json:"ip"`
			Hours int    `json:"hours"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "封鎖 "+q.IP)
		return done(blockByHand(q.IP, q.Hours, clientIP(c.Request)))
	})
	post("firewall/unblock", true, func(c *call) (any, error) {
		var q struct {
			IP string `json:"ip"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "解除封鎖 "+q.IP)
		return done(unblock(q.IP))
	})
	post("guide", true, func(c *call) (any, error) {
		return done(update(func(s *State) error { s.Guided = true; return nil }))
	})
	get("system/power", true, func(*call) (any, error) {
		return powerInfo(view().Sys.Power, time.Now()), nil
	})
	post("system/power", true, func(c *call) (any, error) {
		var q struct{ Rules []PowerRule }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		n := view().Sys
		old := n.Power
		n.Power = q.Rules
		if err := n.check(); err != nil {
			return nil, err
		}
		if err := newPower(q.Rules, old, time.Now()); err != nil {
			return nil, err
		}
		audit(c, "變更定時開關機")
		if err := update(func(s *State) error {
			keepDone(q.Rules, s.Sys.Power)
			s.Sys.Power = q.Rules
			return nil
		}); err != nil {
			return nil, err
		}
		setAlarm(q.Rules)
		return done(nil)
	})
	get("system", true, func(*call) (any, error) {
		s := view().Sys
		total, _ := memInfo()
		return map[string]any{"conf": s, "suite": osRelease("VERSION_CODENAME"), "memMB": total >> 20, "swap": swapStatus()}, nil
	})
	post("system/swap", true, func(c *call) (any, error) {
		var q struct{ On bool }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, map[bool]string{true: "開啟 SWAP", false: "關閉 SWAP"}[q.On])
		return setSwap(q.On), nil
	})
	post("system", true, func(c *call) (any, error) {
		var q SysConf
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if err := q.check(); err != nil {
			return nil, err
		}
		audit(c, "變更系統設定")
		return startJob("套用系統設定", func(log func(string)) error {
			old := view().Sys
			if err := update(func(s *State) error {
				keepDone(q.Power, s.Sys.Power)
				s.Sys = q
				s.Sys.Mirror = old.Mirror
				return nil
			}); err != nil {
				return err
			}
			if err := applySystem(q); err != nil {
				return err
			}
			if q.Mirror == old.Mirror {
				return nil
			}
			log("測試新的套件來源\n")
			if err := setMirror(q.Mirror); err != nil {
				return err
			}
			return update(func(s *State) error { s.Sys.Mirror = q.Mirror; return nil })
		}), nil
	})
	m.HandleFunc("GET /api/system/report", guarded(true, func(w http.ResponseWriter, r *http.Request, u *User) {
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Content-Disposition", `attachment; filename="nas-report-`+time.Now().Format("20060102-1504")+`.tar.gz"`)
		event("info", u.Name+" 下載了診斷報告")
		if err := diagnose(w); err != nil {
			event("warn", "診斷報告沒有完成："+err.Error())
		}
	}))
	post("containers/{id}/exec", true, func(c *call) (any, error) {
		var q struct{ Cmd string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "在容器 "+c.PathValue("id")[:min(12, len(c.PathValue("id")))]+" 執行："+q.Cmd[:min(200, len(q.Cmd))])
		out, err := containerExec(c.PathValue("id"), q.Cmd)
		return map[string]string{"text": out}, err
	})
	get("time", true, func(*call) (any, error) { return timeInfo(), nil })
	get("time/zones", true, func(*call) (any, error) { return zones(), nil })
	post("time", true, func(c *call) (any, error) {
		var q struct {
			TimeConf
			Set string `json:"set"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更時間設定，時區 "+q.Zone)
		return done(saveTime(q.TimeConf, q.Set))
	})
	get("ddns", true, func(*call) (any, error) {
		l := append([]DDNS{}, view().DDNS...)
		for i := range l {
			l[i].Secret = ""
		}
		return map[string]any{"list": l, "kinds": ddnsKinds, "ips": portIPs(), "multi": ddnsMulti}, nil
	})
	post("ddns", true, func(c *call) (any, error) {
		var q DDNS
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "儲存 DDNS "+q.Host)
		return done(saveDDNS(q))
	})
	del("ddns/{id}", func(c *call) (any, error) {
		return done(update(func(s *State) error {
			s.DDNS = slices.DeleteFunc(s.DDNS, func(d DDNS) bool { return d.ID == c.PathValue("id") })
			return nil
		}))
	})
	get("reach", true, func(c *call) (any, error) { return checkReach(c.FormValue("again") != ""), nil })
	get("tailscale", true, func(*call) (any, error) { return tailShown(), nil })
	post("tailscale", true, func(c *call) (any, error) {
		var q struct {
			On     bool
			Server string
			Routes []string
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if q.On {
			audit(c, "開啟 Tailscale，可連到的家裡網段："+firstOf(strings.Join(q.Routes, "、"), "無"))
		} else {
			audit(c, "關閉 Tailscale")
		}
		return done(saveTail(TailConf{On: q.On, Server: q.Server, Routes: q.Routes}))
	})
	post("tailscale/login", true, func(c *call) (any, error) {
		audit(c, "重新登入 Tailscale")
		return done(tailLogin())
	})
	post("tailscale/logout", true, func(c *call) (any, error) {
		audit(c, "登出 Tailscale")
		return done(tailLogout())
	})
	get("certs", true, func(*call) (any, error) { return certList(), nil })
	get("certs/dns", true, func(c *call) (any, error) {
		if p := c.FormValue("code"); p != "" {
			return dnsHelp(p)
		}
		return dnsProviders(), nil
	})
	post("certs", true, func(c *call) (any, error) {
		var q Cert
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "申請憑證 "+strings.Join(q.Domains, "、"))
		return saveCert(q)
	})
	post("certs/upload", true, func(c *call) (any, error) {
		var q struct{ Cert, Key, Chain string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "上傳憑證")
		return done(uploadCert(q.Cert, q.Key, q.Chain))
	})
	post("certs/default", true, func(c *call) (any, error) {
		var q struct{ ID string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更預設憑證")
		return done(setDefaultCert(q.ID))
	})
	post("certs/{id}/renew", true, func(c *call) (any, error) {
		for _, x := range view().Certs {
			if x.ID == c.PathValue("id") && x.Kind == "acme" {
				return startJob("更新憑證 "+x.Domains[0], func(log func(string)) error { return finishIssue(x, log, true) }), nil
			}
		}
		return nil, errors.New("找不到這張憑證")
	})
	del("certs/{id}", func(c *call) (any, error) {
		audit(c, "刪除憑證 "+c.PathValue("id"))
		return done(deleteCert(c.PathValue("id")))
	})

	// Accounts
	get("users", true, func(*call) (any, error) {
		out := []User{}
		for _, u := range view().Users {
			out = append(out, publicUser(u))
		}
		return out, nil
	})
	post("users", true, func(c *call) (any, error) {
		var q struct {
			UserReq
			Create    bool `json:"create"`
			ResetTOTP bool `json:"resetTotp"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if err := limitUser(c.u, &q.UserReq); err != nil {
			return nil, err
		}
		audit(c, "儲存帳號 "+q.Name)
		if err := saveUser(q.UserReq, q.Create); err != nil {
			return nil, err
		}
		if q.ResetTOTP {
			if err := update(func(s *State) error { s.user(q.Name).TOTP = ""; return nil }); err != nil {
				return nil, err
			}
		}
		opMu.Lock()
		defer opMu.Unlock()
		return done(applyServices())
	})
	post("users/{name}/rename", true, func(c *call) (any, error) {
		var q struct{ Name string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		old := c.PathValue("name")
		if err := limitUser(c.u, &UserReq{User: User{Name: old}}); err != nil {
			return nil, err
		}
		audit(c, "把帳號 "+old+" 改名成 "+q.Name)
		return done(renameUser(old, q.Name))
	})
	del("users/{name}", func(c *call) (any, error) {
		if c.PathValue("name") == c.u.Name {
			return nil, errors.New("不能刪除自己")
		}
		if err := limitUser(c.u, &UserReq{User: User{Name: c.PathValue("name")}}); err != nil {
			return nil, err
		}
		audit(c, "刪除帳號 "+c.PathValue("name"))
		return done(deleteUser(c.PathValue("name")))
	})
	get("groups", true, func(*call) (any, error) { return append([]Group{}, view().Groups...), nil })
	post("groups", true, func(c *call) (any, error) {
		var q GroupReq
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "儲存群組 "+q.Name)
		if err := saveGroup(q.Group, q.Create); err != nil {
			return nil, err
		}
		opMu.Lock()
		defer opMu.Unlock()
		if q.Members != nil {
			if err := setMembers(q.Name, *q.Members); err != nil {
				return nil, err
			}
			resetWorkers()
		}
		return done(applyServices())
	})
	post("groups/{name}/rename", true, func(c *call) (any, error) {
		var q struct{ Name string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "把群組 "+c.PathValue("name")+" 改名成 "+q.Name)
		return done(renameGroup(c.PathValue("name"), q.Name))
	})
	get("domain", true, func(*call) (any, error) {
		d := view().Domain
		d.BindPW = ""
		return d, nil
	})
	post("domain/join", true, func(c *call) (any, error) {
		var q JoinReq
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "加入網域 "+q.name())
		return startJob("加入網域 "+q.name(), func(log func(string)) error { return joinDomain(log, q) }), nil
	})
	post("domain/sync", true, func(*call) (any, error) { return done(syncDomain()) })
	post("domain/leave", true, func(c *call) (any, error) {
		var q struct{ User, Pass string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if c.u.From == fromDomain {
			return nil, errors.New("請先用不屬於網域的管理員登入")
		}
		audit(c, "離開網域")
		return done(leaveDomain(q.User, q.Pass))
	})
	get("everyone", true, func(*call) (any, error) { return map[string]any{"access": view().Everyone}, nil })
	post("everyone", true, func(c *call) (any, error) {
		var q struct {
			Access map[string]string `json:"access"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if err := checkAccess(q.Access); err != nil {
			return nil, err
		}
		audit(c, "變更所有人的服務權限")
		opMu.Lock()
		defer opMu.Unlock()
		if err := update(func(s *State) error { s.Everyone = q.Access; return nil }); err != nil {
			return nil, err
		}
		return done(applyServices())
	})
	del("groups/{name}", func(c *call) (any, error) { return done(deleteGroup(c.PathValue("name"))) })

	// File services
	get("services", true, func(*call) (any, error) { return view().Services, nil })
	post("services", true, func(c *call) (any, error) {
		var q Services
		if err := c.body(&q); err != nil {
			return nil, err
		}
		if !reWorkgroup.MatchString(q.Workgroup) {
			return nil, errors.New("工作群組名稱不正確")
		}
		audit(c, "變更檔案服務設定")
		opMu.Lock()
		defer opMu.Unlock()
		if err := update(func(s *State) error { s.Services = q; return nil }); err != nil {
			return nil, err
		}
		return done(applyServices())
	})

	// S3
	get("s3", true, func(*call) (any, error) {
		c := view().S3
		c.RootAccess, c.RootSecret, c.LogKey = "", "", ""
		c.Keys = append([]S3Key{}, c.Keys...)
		for i := range c.Keys {
			c.Keys[i].Secret = ""
		}
		used := []string{} // folders that already hold something
		for _, h := range view().Shares {
			if h.Name != c.Share && !shareLocked(h) && !emptyShare(h.path()) {
				used = append(used, h.Name)
			}
		}
		out := map[string]any{"conf": c, "running": unitActive("nas-s3"), "buckets": []Bucket{}, "used": used}
		if c.Enabled {
			if b, err := listBuckets(); err == nil {
				out["buckets"] = b
			} else {
				out["error"] = err.Error()
			}
		}
		return out, nil
	})
	post("s3", true, func(c *call) (any, error) {
		var q S3Conf
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更 S3 設定")
		return done(saveS3(q))
	})
	post("s3/keys", true, func(c *call) (any, error) {
		var q struct{ User, Role string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "為 "+q.User+" 建立 S3 金鑰")
		return addS3Key(q.User, q.Role)
	})
	post("s3/keys/{key}", true, func(c *call) (any, error) {
		var q S3Key
		if err := c.body(&q); err != nil {
			return nil, err
		}
		q.Access = c.PathValue("key")
		audit(c, "變更 S3 金鑰 "+q.Access+" 的權限")
		return done(editS3Key(q))
	})
	post("s3/buckets/{name}/owner", true, func(c *call) (any, error) {
		var q struct{ Owner string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更儲存桶 "+c.PathValue("name")+" 的擁有者")
		return done(ownBucket(c.PathValue("name"), q.Owner))
	})
	del("s3/keys/{key}", func(c *call) (any, error) { return done(delS3Key(c.PathValue("key"))) })
	post("s3/buckets", true, func(c *call) (any, error) {
		var q struct{ Name, Owner string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return done(addBucket(q.Name, q.Owner))
	})

	fnRoutes(get, post, del)

	// Backup and schedules
	get("remotes", true, func(*call) (any, error) {
		rs := append([]Remote{}, view().Remotes...)
		s3, gone := map[string]map[string]string{}, []string{}
		for i := range rs {
			if needsLogin(rs[i].ID) {
				gone = append(gone, rs[i].ID)
			}
			if rs[i].Type == "s3" {
				s3[rs[i].ID] = s3Show(rs[i].Params)
			}
			for _, f := range findRemoteType(rs[i].Type).Fields {
				if f.Secret {
					delete(rs[i].Params, f.Key)
				}
			}
		}
		return map[string]any{"remotes": rs, "types": remoteTypes, "providers": providers(), "presets": s3Presets, "s3": s3, "gone": gone}, nil
	})
	post("remotes/login", true, func(c *call) (any, error) {
		var q loginAsk
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "開始登入雲端硬碟")
		return startLogin(q)
	})
	post("remotes/login/finish", true, func(c *call) (any, error) {
		var q loginAnswer
		if err := c.body(&q); err != nil {
			return nil, err
		}
		id, err := finishLogin(q)
		if err == nil {
			audit(c, "登入雲端硬碟「"+view().remoteName(id)+"」")
		}
		return map[string]string{"id": id}, err
	})
	post("remotes", true, func(c *call) (any, error) {
		var q Remote
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return done(saveRemote(q))
	})
	post("remotes/test", true, func(c *call) (any, error) {
		var q struct {
			Remote
			Bucket string `json:"bucket"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return testS3(q.Remote, q.Bucket)
	})
	get("clouds", true, func(*call) (any, error) { return listClouds(), nil })
	post("clouds", true, func(c *call) (any, error) {
		var q CloudDir
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return done(saveCloud(q))
	})
	del("clouds/{id}", func(c *call) (any, error) { return done(deleteCloud(c.PathValue("id"))) })
	get("remotes/{id}/ls", true, func(c *call) (any, error) { return rcloneLS(c.PathValue("id"), c.FormValue("path")) })
	del("remotes/{id}", func(c *call) (any, error) { return done(deleteRemote(c.PathValue("id"))) })
	get("tasks", true, func(*call) (any, error) {
		ts := append([]Task{}, view().Tasks...)
		for i := range ts {
			ts[i].Password = ""
		}
		return ts, nil
	})
	post("tasks", true, func(c *call) (any, error) {
		var q Task
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "儲存排程 "+q.Name)
		return done(saveTask(q, c.u.Name))
	})
	post("tasks/{id}/run", true, func(c *call) (any, error) { return runTask(c.PathValue("id")) })
	get("tasks/{id}/password", true, func(c *call) (any, error) {
		t, err := backupTask(c.PathValue("id"))
		audit(c, "查看備份密碼 "+t.Name)
		return map[string]string{"password": t.Password}, err
	})
	get("tasks/{id}/versions", true, func(c *call) (any, error) { return backupVersions(c.PathValue("id")) })
	post("tasks/{id}/restore", true, func(c *call) (any, error) {
		var q struct{ Version, Share string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return restoreBackup(c.PathValue("id"), q.Version, q.Share)
	})
	del("tasks/{id}", func(c *call) (any, error) {
		return done(update(func(s *State) error {
			s.Tasks = slices.DeleteFunc(s.Tasks, func(t Task) bool { return t.ID == c.PathValue("id") })
			return nil
		}))
	})

	// Virtual machines. People without rights on the NAS see those that were
	// given to them.
	get("vms", false, func(c *call) (any, error) {
		cpus, mem := hostCPU()
		_, err := os.Stat("/dev/kvm")
		r := map[string]any{"ready": vmReady(), "kvm": err == nil, "list": listVMs(c.u)}
		if c.u.Admin {
			vmMu.Lock()
			busy := maps.Clone(vmBusy)
			vmMu.Unlock()
			sh := []string{}
			for _, i := range view().Net.Ifs {
				if i.Share {
					sh = append(sh, i.Name)
				}
			}
			r["cpus"], r["memMB"], r["shared"], r["ports"], r["busy"], r["iommu"] = cpus, mem, sh, ports(), busy, iommuOn()
		}
		return r, nil
	})
	post("vms/install", true, func(c *call) (any, error) { audit(c, "安裝虛擬機功能"); return installVMs() })
	post("vms", true, func(c *call) (any, error) {
		var q VM
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "儲存虛擬機 "+q.Name)
		return done(saveVM(q, c.u.Name))
	})
	post("vms/import", true, func(c *call) (any, error) {
		var q struct {
			VM
			From string `json:"from"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "匯入虛擬機 "+q.Name)
		return importVM(q.VM, q.From)
	})
	post("vms/{id}/power", false, func(c *call) (any, error) {
		var q struct{ Action string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		s := view()
		v := s.vm(c.PathValue("id"))
		if v == nil || !v.seenBy(c.u) {
			return nil, errors.New("找不到這台虛擬機")
		}
		audit(c, "虛擬機「"+v.Name+"」："+q.Action)
		return done(vmPower(v.ID, q.Action))
	})
	post("vms/{id}/move", true, func(c *call) (any, error) {
		var q struct{ File, Volume string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "搬移虛擬機磁碟到 "+q.Volume)
		return moveDisk(c.PathValue("id"), q.File, q.Volume)
	})
	post("vms/{id}/clone", true, func(c *call) (any, error) {
		var q struct{ Name string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "複製虛擬機成 "+q.Name)
		return cloneVM(c.PathValue("id"), q.Name)
	})
	post("vms/{id}/export", true, func(c *call) (any, error) {
		var q struct{ Share string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "匯出虛擬機到 "+q.Share)
		return exportVM(c.PathValue("id"), q.Share, c.u.Name)
	})
	post("vms/{id}/snapshots", true, func(c *call) (any, error) {
		var q struct{ Desc string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "建立虛擬機快照")
		return done(snapVM(c.PathValue("id"), q.Desc, false))
	})
	post("vms/{id}/snapshots/{name}/revert", true, func(c *call) (any, error) {
		audit(c, "還原虛擬機快照")
		return done(revertVM(c.PathValue("id"), c.PathValue("name")))
	})
	del("vms/{id}/snapshots/{name}", func(c *call) (any, error) {
		audit(c, "刪除虛擬機快照")
		return done(dropVMSnap(c.PathValue("id"), c.PathValue("name")))
	})
	del("vms/{id}", func(c *call) (any, error) {
		s := view()
		v := s.vm(c.PathValue("id"))
		if v == nil || c.URL.Query().Get("confirm") != v.Name {
			return nil, errors.New("請輸入虛擬機名稱確認")
		}
		audit(c, "刪除虛擬機 "+v.Name)
		return done(deleteVM(v.ID))
	})
	m.HandleFunc("GET /api/vms/{id}/screen", guarded(false, vmScreen))
	get("isos", true, func(*call) (any, error) { return listISOs(), nil })
	post("isos", true, func(c *call) (any, error) {
		var q struct{ Volume, From string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "加入映像檔 "+q.From)
		return addISO(q.Volume, q.From)
	})
	del("isos/{vol}/{name}", func(c *call) (any, error) {
		return done(deleteISO(c.PathValue("vol"), c.PathValue("name")))
	})
	get("pci", true, func(*call) (any, error) {
		return map[string]any{"pci": pciList(), "usb": usbList(), "iommu": iommuOn(), "ready": vmReady()}, nil
	})
	post("pci/iommu", true, func(c *call) (any, error) { audit(c, "開啟裝置直通功能"); return done(enableIOMMU()) })
	post("pci/{addr}/reserve", true, func(c *call) (any, error) {
		var q struct{ On bool }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更裝置 "+c.PathValue("addr")+" 的直通保留")
		return done(reserveDev(c.PathValue("addr"), q.On))
	})
	post("gpu/{vendor}/install", true, func(c *call) (any, error) {
		audit(c, "安裝顯示卡驅動程式 "+c.PathValue("vendor"))
		return installGPU(c.PathValue("vendor"))
	})
	post("apps/{id}/gpu", true, func(c *call) (any, error) {
		var q struct{ On bool }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更 "+c.PathValue("id")+" 的顯示卡設定")
		return setAppGPU(c.PathValue("id"), q.On)
	})

	// Apps and containers
	get("apps", true, func(*call) (any, error) {
		need := map[string][]string{}
		es, _ := fs.ReadDir(appFS, "apps")
		for _, e := range es {
			b, _ := appFS.ReadFile("apps/" + e.Name())
			need[strings.TrimSuffix(e.Name(), ".yml")] = appShares(string(b))
		}
		return map[string]any{"apps": listApps(), "shares": need, "docker": unitActive("docker")}, nil
	})
	post("apps", true, func(c *call) (any, error) {
		var q AppReq
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "安裝應用程式 "+q.ID)
		return installApp(q, c.u.Name, false)
	})
	post("apps/{id}/{act}", true, func(c *call) (any, error) {
		audit(c, "應用程式 "+c.PathValue("id")+"："+c.PathValue("act"))
		return appAction(c.PathValue("id"), c.PathValue("act"))
	})
	get("containers", true, func(*call) (any, error) { return dockerPS() })
	post("containers/{id}/{act}", true, func(c *call) (any, error) {
		out, err := containerAction(c.PathValue("id"), c.PathValue("act"))
		return map[string]string{"text": out}, err
	})

	get("apps/{id}/compose", true, func(c *call) (any, error) {
		t, err := readCompose(c.PathValue("id"))
		return map[string]string{"text": t}, err
	})
	m.HandleFunc("PUT /api/apps/{id}/compose", api(true, func(c *call) (any, error) {
		var q struct{ Text string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "修改並重新部署 "+c.PathValue("id"))
		return redeploy(c.PathValue("id"), q.Text)
	}))
	post("containers", true, func(c *call) (any, error) {
		var q RunReq
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "部署容器 "+q.Name)
		return deployContainer(q, c.u.Name)
	})
	get("containers/stats", true, func(*call) (any, error) {
		return dockerLines("stats", "--no-stream", "--no-trunc", "--format", "{{json .}}")
	})
	get("images", true, func(*call) (any, error) { return dockerLines("images", "--no-trunc", "--format", "{{json .}}") })
	post("images", true, func(c *call) (any, error) {
		var q struct{ Image string }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return pullImage(strings.TrimSpace(q.Image))
	})
	post("images/prune", true, func(*call) (any, error) {
		out, err := run("docker", "image", "prune", "-a", "-f")
		return map[string]string{"text": lastLines(out, 1)}, err
	})
	del("images/{id}", func(c *call) (any, error) { return done(removeImage(c.PathValue("id"))) })

	// Block storage
	get("san", true, func(*call) (any, error) {
		s := view()
		c := s.SAN
		for i := range c.Hosts {
			c.Hosts[i].Pass = ""
		}
		out := map[string]any{"conf": c, "fc": fcPorts(), "net": interfaces(), "sessions": sanSessions(s)}
		if c.Enabled {
			out["problem"] = sanProblem(s)
		}
		return out, nil
	})
	post("san", true, func(c *call) (any, error) {
		var q SAN
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更 SAN 設定")
		return done(saveSAN(q))
	})
	post("san/luns", true, func(c *call) (any, error) {
		var q LUN
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "建立 LUN "+q.Name)
		return done(addLUN(q))
	})
	post("san/luns/{name}/grow", true, func(c *call) (any, error) {
		var q struct{ SizeGB int }
		if err := c.body(&q); err != nil {
			return nil, err
		}
		return done(growLUN(c.PathValue("name"), q.SizeGB))
	})
	del("san/luns/{name}", func(c *call) (any, error) {
		if c.FormValue("confirm") != c.PathValue("name") {
			return nil, errors.New("請輸入 LUN 名稱以確認刪除")
		}
		audit(c, "刪除 LUN "+c.PathValue("name"))
		return done(deleteLUN(c.PathValue("name")))
	})
	post("san/hosts", true, func(c *call) (any, error) {
		var q struct {
			SANHost
			Create bool `json:"create"`
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "儲存 SAN 主機 "+q.Name)
		return saveHost(q.SANHost, q.Create)
	})
	get("san/hosts/{id}/secret", true, func(c *call) (any, error) {
		for _, h := range view().SAN.Hosts {
			if h.ID == c.PathValue("id") {
				audit(c, "查看 SAN 主機密碼 "+h.Name)
				return h, nil
			}
		}
		return nil, errors.New("找不到主機")
	})
	del("san/hosts/{id}", func(c *call) (any, error) {
		audit(c, "移除 SAN 主機 "+c.PathValue("id"))
		return done(deleteHost(c.PathValue("id")))
	})

	// UPS
	get("ups", true, func(*call) (any, error) {
		s := view()
		c := s.UPS.public()
		if c.Mode == "" {
			c.Mode = "off"
		}
		upsNow.Lock()
		defer upsNow.Unlock()
		return map[string]any{"conf": c, "state": upsNow.s, "drivers": upsDrivers[:len(upsDrivers)-1]}, nil
	})
	post("ups/scan", true, func(*call) (any, error) { return map[string]string{"driver": scanUPS()}, nil })
	post("ups", true, func(c *call) (any, error) {
		var q UPSConf
		if err := c.body(&q); err != nil {
			return nil, err
		}
		audit(c, "變更 UPS 設定")
		return done(saveUPS(q))
	})

	post("files/lock", false, func(c *call) (any, error) {
		var q struct {
			Paths   []string
			Days    int
			Confirm bool
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		n, err := lockPaths(c.u, q.Paths, q.Days, q.Confirm, clientIP(c.Request))
		if n > 0 {
			audit(c, fmt.Sprintf("上鎖 %d 個檔案，%d 天", n, q.Days))
		}
		return map[string]int{"count": n}, err
	})
	get("files/lockinfo", false, func(c *call) (any, error) {
		n, err := lockInfo(c.u, c.FormValue("path"))
		return map[string]int64{"left": n}, err
	})

	// Files: handled by the worker that runs as the signed-in person
	m.HandleFunc("/api/files/{op}", guarded(false, func(w http.ResponseWriter, r *http.Request, u *User) {
		if s := view(); !s.mayUse(u, "files") {
			fail(w, 403, errors.New("你的帳號不能使用網頁檔案管理"))
			return
		}
		if share, ok := beforeRestore(r, u); ok {
			takeVersion(share) // a full volume must not stop anyone from deleting
		}
		loggedAsUser(w, r, u.Name, "網頁", "/"+r.PathValue("op"), nil)
		if r.Method == "POST" && r.PathValue("op") == "arc" {
			go keepWorker(u.Name)
		}
	}))
	m.HandleFunc("/dav/", func(w http.ResponseWriter, r *http.Request) {
		if !view().Services.WebDAV {
			http.NotFound(w, r)
			return
		}
		u := basicUser(r)
		if u == nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="NAS", charset="UTF-8"`)
			http.Error(w, "Unauthorized", 401)
			return
		}
		if s := view(); !s.mayUse(u, "webdav") {
			http.Error(w, "Forbidden", 403)
			return
		}
		loggedAsUser(w, r, u.Name, "WebDAV", r.URL.Path, nil)
	})

	// Share links
	get("links", false, func(c *call) (any, error) {
		out := []Link{}
		for _, l := range view().Links {
			if l.User == c.u.Name || c.u.Admin {
				l.HasPass, l.Hash = l.Hash != "", ""
				out = append(out, l)
			}
		}
		return out, nil
	})
	post("links", false, func(c *call) (any, error) {
		var q struct {
			Path, Password string
			Days           int
		}
		if err := c.body(&q); err != nil {
			return nil, err
		}
		q.Path = path.Clean("/" + q.Path)
		if strings.Count(q.Path, "/") < 2 {
			return nil, errors.New("不能分享整個共享資料夾，請選裡面的檔案或資料夾")
		}
		var e entry
		if err := workerGet(c.u.Name, "/stat", url.Values{"path": {q.Path}}, &e); err != nil {
			return nil, err
		}
		if q.Days < 1 || q.Days > 365 {
			return nil, errors.New("有效天數請用 1 到 365")
		}
		l := Link{Token: randID(16), User: c.u.Name, Path: q.Path, Created: time.Now(), Expires: time.Now().AddDate(0, 0, q.Days)}
		if q.Password != "" {
			l.Hash = hashPass(q.Password)
		}
		err := update(func(s *State) error {
			s.Links = slices.DeleteFunc(s.Links, func(l Link) bool { return time.Now().After(l.Expires) })
			s.Links = append(s.Links, l)
			return nil
		})
		audit(c, "分享 "+q.Path)
		return map[string]string{"token": l.Token}, err
	})
	m.HandleFunc("DELETE /api/links/{token}", api(false, func(c *call) (any, error) {
		return done(update(func(s *State) error {
			s.Links = slices.DeleteFunc(s.Links, func(l Link) bool {
				return l.Token == c.PathValue("token") && (l.User == c.u.Name || c.u.Admin)
			})
			return nil
		}))
	}))
	m.HandleFunc("GET /s/{token}", linkPage)
	m.HandleFunc("POST /s/{token}", linkPage)
	return secure(m)
}

// cspHost keeps a forged Host header out of the policy.
func cspHost(h string) string {
	if strings.IndexFunc(h, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune(".:-[]", r))
	}) >= 0 {
		return ""
	}
	return h
}

func secure(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x := w.Header()
		x.Set("X-Content-Type-Options", "nosniff")
		x.Set("X-Frame-Options", "SAMEORIGIN")
		x.Set("Referrer-Policy", "no-referrer")
		if !strings.HasPrefix(r.URL.Path, "/api/files/") {
			x.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'self'; connect-src 'self' wss://"+cspHost(r.Host))
		}
		h.ServeHTTP(w, r)
	})
}

func setup(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-NAS") != "1" || len(view().Users) > 0 {
		fail(w, 403, errors.New("系統已經設定過了"))
		return
	}
	var q struct {
		Name, Password string
		RootLock       bool
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&q) != nil {
		fail(w, 400, errors.New("送出的資料格式不正確"))
		return
	}
	err := saveUser(UserReq{User: User{Name: q.Name, Admin: true}, Password: q.Password}, true)
	if err == nil {
		opMu.Lock()
		err = applyServices()
		opMu.Unlock()
	}
	if err != nil {
		fail(w, 400, err)
		return
	}
	s := view()
	if u := s.user(q.Name); u != nil {
		newSession(w, u)
	}
	event("info", "建立第一個管理員 "+q.Name)
	if q.RootLock {
		if _, err := startRootLock(q.Name); err != nil {
			event("error", "沒有鎖定 root："+err.Error())
		}
	}
	wjson(w, map[string]bool{"ok": true})
}

func login(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	if r.Header.Get("X-NAS") != "1" {
		fail(w, 403, errors.New("要求被拒絕"))
		return
	}
	if blocked(ip) {
		fail(w, 429, errors.New("登入失敗次數太多，請 30 分鐘後再試"))
		return
	}
	var q struct{ Name, Password, Code string }
	if json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&q) != nil {
		fail(w, 400, errors.New("送出的資料格式不正確"))
		return
	}
	u := verify(q.Name, q.Password)
	if u == nil {
		failed(ip, "登入")
		fail(w, 401, errors.New("帳號或密碼不正確"))
		return
	}
	if u.TOTP != "" {
		if q.Code == "" {
			w.Header().Set("Content-Type", "application/json")
			wjson(w, map[string]bool{"needCode": true})
			return
		}
		if !checkTOTP(u.TOTP, q.Code) {
			failed(ip, "登入")
			fail(w, 401, errors.New("驗證碼不正確"))
			return
		}
	}
	cleared(ip)
	newSession(w, u)
	logEvent(Event{Level: "info", Msg: u.Name + " 從 " + ip + " 登入", Cat: catSecurity, User: u.Name, IP: ip})
	wjson(w, map[string]bool{"ok": true})
}

var linkTmpl = template.Must(template.New("l").Parse(`<!doctype html><html lang="zh-Hant"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>{{.Name}}</title>
<style>body{font:16px/1.6 system-ui,sans-serif;background:#eef2f1;color:#17302d;display:grid;place-items:center;min-height:100vh;margin:0}main{background:#fff;padding:32px;border-radius:14px;width:min(340px,80vw)}h1{font-size:19px;overflow-wrap:anywhere;margin:0 0 4px}p{margin:0 0 20px;color:#55706b}input,button{font:inherit;width:100%;box-sizing:border-box;padding:11px;border-radius:8px;border:1px solid #b9c9c5;margin-bottom:10px}button{background:#0c6b5e;color:#fff;border:0}.e{color:#a8321f}</style>
<main><h1>{{.Name}}</h1><p>{{.Info}}</p>{{if .OK}}<form method="post">{{if .Pass}}<input type="password" name="password" placeholder="密碼" aria-label="密碼" required autofocus>{{end}}{{if .Err}}<p class="e">{{.Err}}</p>{{end}}<button>下載</button></form>{{end}}</main></html>`))

func linkPage(w http.ResponseWriter, r *http.Request) {
	type page struct {
		Name, Info, Err string
		OK, Pass        bool
	}
	show := func(code int, p page) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		linkTmpl.Execute(w, p)
	}
	s := view()
	i := slices.IndexFunc(s.Links, func(l Link) bool { return l.Token == r.PathValue("token") && time.Now().Before(l.Expires) })
	if i < 0 {
		show(404, page{Name: "連結已失效", Info: "這個分享連結不存在或已過期。"})
		return
	}
	l := s.Links[i]
	var e entry
	if err := workerGet(l.User, "/stat", url.Values{"path": {l.Path}}, &e); err != nil {
		show(404, page{Name: "檔案不存在", Info: "檔案可能已被移動或刪除。"})
		return
	}
	info := fmt.Sprintf("%.1f MB", float64(e.Size)/1e6)
	if e.Dir {
		info = "資料夾，下載後為 ZIP 檔"
	}
	p := page{Name: e.Name, Info: info + "。有效到 " + l.Expires.Format("2006-01-02"), OK: true, Pass: l.Hash != ""}
	if r.Method == "GET" {
		show(200, p)
		return
	}
	if l.Hash != "" {
		key := clientIP(r) + "/" + l.Token
		if blocked(key) {
			p.Err = "嘗試次數太多，請稍後再試"
			show(429, p)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
		if !checkPass(l.Hash, r.PostFormValue("password")) {
			failed(key, "輸入分享密碼")
			p.Err = "密碼不正確"
			show(403, p)
			return
		}
	}
	r.Method, r.Body, r.ContentLength = "GET", http.NoBody, 0
	to, q := "/get", url.Values{"path": {l.Path}, "dl": {"1"}}
	if e.Dir {
		to = "/zip"
	}
	loggedAsUser(w, r, l.User, "分享連結", to, q)
}

// ---- start ----

func ensureCert() error {
	d := filepath.Join(stateDir, "tls")
	if _, err := os.Stat(d + "/cert.pem"); err == nil {
		return nil
	}
	os.MkdirAll(d, 0o700)
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	host, _ := os.Hostname()
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	t := x509.Certificate{SerialNumber: n, Subject: pkix.Name{CommonName: host}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(2, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, DNSNames: []string{host, host + ".local", "localhost"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	as, _ := net.InterfaceAddrs()
	for _, a := range as {
		if x, ok := a.(*net.IPNet); ok {
			t.IPAddresses = append(t.IPAddresses, x.IP)
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, &t, &t, &k.PublicKey, k)
	if err != nil {
		return err
	}
	kb, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return err
	}
	if err := writeFile(d+"/key.pem", string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb})), 0o600); err != nil {
		return err
	}
	return writeFile(d+"/cert.pem", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), 0o644)
}

func serve() error {
	if os.Getuid() != 0 {
		return errors.New("必須以 root 執行")
	}
	os.Setenv("PATH", "/opt/nas/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	if err := loadState(); err != nil {
		return fmt.Errorf("無法讀取設定：%w", err)
	}
	findModules()
	if err := ensureGroups(); err != nil {
		return err
	}
	if err := ensureCert(); err != nil {
		return err
	}
	setProxy(view().Sys)
	wakeNet()
	resetNet()
	followNet()
	lvmFilter()
	os.RemoveAll(runDir)
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return err
	}
	go func() {
		opMu.Lock()
		// The boot-time mount can run without a UTF-8 locale and then skips
		// folders with non-ASCII names. Mounting again is harmless.
		wakeMD()
		for _, v := range view().Volumes {
			if v.Kind == "zfs" {
				run("zfs", "mount", "-a")
				// It would format whatever is put in the place of a broken disk.
				run("zpool", "set", "autoreplace=off", v.Name)
				syncZFSLevel(v.Name)
			}
		}
		if err := applyServices(); err != nil {
			event("error", "套用檔案服務設定失敗："+err.Error())
		}
		if s := view(); s.S3.Enabled {
			if err := startS3(); err != nil {
				eventIn(catShare, "error", err.Error())
			}
		}
		if err := applySAN(); err != nil {
			event("error", "啟動區塊儲存失敗："+err.Error())
		}
		opMu.Unlock()
		resumeMD()
		healthLoop()
	}()
	go sampler()
	go scheduler()
	go reapWorkers()
	go lockLoop()
	go guardLoop()
	go contentLoop()
	go versionLoop()
	loadUpdates()
	go updateLoop()
	go rootLoop()
	loadSessions(ranBefore())
	afterUpdate(ranBefore())
	followUpdate()
	go followSuccess()
	os.WriteFile(versionFile(), []byte(version+"\n"), 0o644)
	go func() {
		if err := setupRescue(); err != nil {
			event("error", "救援模式沒有設定完成："+err.Error())
		}
	}()
	go screenLoop()
	go finishInstall()
	go upsLoop()
	go ddnsLoop()
	go certLoop()
	go gatewayLoop()
	go firewallLoop()
	go loginLoop()
	go pcLoop()
	go restModules()
	go vmLoop()
	go domainLoop()
	go careLoop()
	go powerLoop()
	go pkgLoop()
	go cloudLoop()
	go cloudLoginLoop()
	go tailLoop()
	go swapLoop()
	go s3Loop()
	go fnLoop()
	go func() {
		if err := applySystem(view().Sys); err != nil {
			event("error", "套用系統設定失敗："+err.Error())
		}
	}()

	crt := &tlsFiles{dir: filepath.Join(stateDir, "tls")}
	srv := &http.Server{Addr: ":5001", Handler: routes(), ErrorLog: quietLog(), ReadHeaderTimeout: 15 * time.Second, IdleTimeout: 2 * time.Minute,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: crt.get}}
	redirect := &http.Server{Addr: ":5000", ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			h = r.Host
		}
		http.Redirect(w, r, "https://"+h+":5001"+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	})}
	errc := make(chan error, 2)
	go func() { errc <- srv.ListenAndServeTLS("", "") }()
	go func() { errc <- redirect.ListenAndServe() }()
	event("info", "系統啟動，版本 "+version)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	select {
	case err := <-errc:
		return err
	case <-sig:
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(ctx)
		saveSessions()
		return nil
	}
}

// tlsFiles reloads the certificate when the file changes, so a renewed
// certificate needs no restart.
type tlsFiles struct {
	dir string
	mod time.Time
	c   *tls.Certificate
}

func (t *tlsFiles) get(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if c := certFor(h.ServerName); c != nil {
		return c, nil
	}
	certMu <- struct{}{}
	defer func() { <-certMu }()
	fi, err := os.Stat(t.dir + "/cert.pem")
	if err != nil {
		return nil, err
	}
	if t.c == nil || !fi.ModTime().Equal(t.mod) {
		c, err := tls.LoadX509KeyPair(t.dir+"/cert.pem", t.dir+"/key.pem")
		if err != nil {
			if t.c != nil {
				return t.c, nil
			}
			return nil, err
		}
		t.c, t.mod = &c, fi.ModTime()
	}
	return t.c, nil
}

var certMu = make(chan struct{}, 1)
