package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"nasos/internal/relnotes"
)

/*
Updates of the NAS software itself

An update is one file: a line of magic, a line of JSON with the version, the
checksum and a signature, then the usual tar.gz. nasd only installs files that
were signed with the key whose public half is below. So a file from the web or
from an administrator cannot bring in anything else.
*/

const (
	updMagic = "NASUPDATE1\n"
	updKey   = "7HRMfGq65YFOU6W63JsbW1qMLYMhaIWuwhsM9FYW3MM="
	updDir   = "/opt/nas/update"
	updMax   = 2 << 30
	// Where new versions come out, unless the administrator set another place.
	updSource = "https://github.com/wartw/wolfnet-nas/releases/latest/download/nas-amd64.nas"
)

type updHead struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Sig     string `json:"sig"`
	// What changed, as in CHANGELOG.md. It has a signature of its own, because
	// versions before 0.7.9 know nothing of it.
	Notes    string `json:"notes,omitempty"`
	NotesSig string `json:"notesSig,omitempty"`
}

var reSemver = regexp.MustCompile(`^\d{1,4}\.\d{1,4}\.\d{1,4}$`)

func (h updHead) signed() []byte { return []byte(updMagic + h.Version + "\n" + h.SHA256 + "\n") }

// readHead reads and checks the two lines in front of the archive.
func readHead(r *bufio.Reader, key ed25519.PublicKey) (h updHead, err error) {
	bad := errors.New("這不是 NAS 更新檔。請選副檔名為 .nas 的檔案")
	if m, err := r.ReadString('\n'); err != nil || m != updMagic {
		return h, bad
	}
	l, err := r.ReadSlice('\n')
	if err != nil || json.Unmarshal(l, &h) != nil {
		return h, bad
	}
	sig, err := base64.StdEncoding.DecodeString(h.Sig)
	if err != nil || !reSemver.MatchString(h.Version) || len(h.SHA256) != 64 || !ed25519.Verify(key, h.signed(), sig) {
		return h, errors.New("更新檔的簽章不正確，沒有安裝")
	}
	// An update without notes, or with wrong ones, is still a good update.
	if sig, err := base64.StdEncoding.DecodeString(h.NotesSig); err != nil || !ed25519.Verify(key, relnotes.Signed(h.Version, h.SHA256, h.Notes), sig) {
		h.Notes = ""
	}
	h.NotesSig = ""
	return h, nil
}

func pubKey() ed25519.PublicKey {
	k, _ := base64.StdEncoding.DecodeString(updKey)
	return k
}

// takeUpdate stores the archive of a signed update that is not older.
func takeUpdate(r io.Reader, to, now string) (updHead, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	h, err := readHead(br, pubKey())
	if err != nil {
		return h, err
	}
	if h.Version != now && !newer(h.Version, now) {
		return h, fmt.Errorf("這是舊版 %s，目前是 %s。不能裝回舊版", h.Version, now)
	}
	f, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return h, err
	}
	s := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, s), io.LimitReader(br, updMax))
	if err = errors.Join(err, f.Close()); err != nil || n == updMax {
		os.Remove(to)
		return h, errors.New("更新檔沒有傳完，請再試一次")
	}
	if hex.EncodeToString(s.Sum(nil)) != h.SHA256 {
		os.Remove(to)
		return h, errors.New("更新檔已損壞，請重新下載")
	}
	return h, nil
}

var selfBusy atomic.Bool

func cleanUpdate() error {
	if !selfBusy.CompareAndSwap(false, true) {
		return errors.New("正在更新 NAS 主程式")
	}
	os.RemoveAll(updDir)
	return os.MkdirAll(updDir, 0o700)
}

// installUpdate hands the work to a unit of its own, because nasd stops on the way.
func installUpdate(h updHead) error {
	if _, err := run("tar", "-xzf", updDir+"/pkg", "-C", updDir, "--no-same-owner"); err != nil {
		return errors.New("更新檔已損壞，請重新下載")
	}
	os.Remove(updDir + "/pkg")
	d := updDir + "/nas-" + h.Version + "-amd64"
	if _, err := os.Stat(d + "/install.sh"); err != nil {
		return errors.New("更新檔的內容不完整")
	}
	os.Remove(updResult())
	go func() {
		// The restart must not cut off a job.
		for jobsRunning() || len(updates.busy) > 0 {
			time.Sleep(2 * time.Second)
		}
		event("info", "開始更新 NAS 主程式："+version+" → "+h.Version)
		if _, err := run("systemd-run", "--unit=nas-selfupdate", "--collect", "--quiet", "/opt/nas/bin/nasd", "apply-update", d, version, h.Version); err != nil {
			event("error", "NAS 主程式沒有更新："+err.Error())
			selfBusy.Store(false)
		}
	}()
	return nil
}

func updResult() string { return filepath.Join(stateDir, "selfupdate.json") }

// applyUpdate runs as its own process, from the old program. When the new one
// does not answer, the old one and its settings come back.
func applyUpdate(dir, from, to string) error {
	old := updDir + "/old"
	if err := os.MkdirAll(old, 0o700); err != nil {
		return err
	}
	// Installing the same version again must not lose the older one.
	if from != to {
		if err := keepPrevious(from); err != nil {
			return err
		}
	}
	for _, b := range nasBins {
		if _, err := run("cp", "-a", binDir+"/"+b, old+"/"+b); err != nil {
			return err
		}
	}
	state := filepath.Join(stateDir, "state.json")
	if _, err := run("cp", "-a", state, old+"/state.json"); err != nil {
		return err
	}
	for _, u := range nasUnits {
		run("cp", "-a", unitDir+"/"+u, old+"/"+u)
	}
	os.Remove(fallbackMark())
	why, err := runInstaller(dir + "/install.sh")
	if err == nil {
		err = answers(to)
	}
	r := UpdateItem{Name: selfName, From: from, To: to, Time: time.Now()}
	if err != nil {
		r.Err = firstOf(why, err.Error())
		run("systemctl", "stop", "nasd")
		if e := putFiles(old, unitDir); e != nil {
			r.Err += "；改回舊版時：" + e.Error()
		}
		run("cp", "-a", old+"/state.json", state)
		run("systemctl", "daemon-reload")
	}
	putResult(r)
	if err != nil {
		run("systemctl", "reset-failed", "nasd")
		run("systemctl", "start", "nasd")
	}
	os.RemoveAll(updDir)
	return err
}

// runInstaller also returns the line that tells why it failed.
func runInstaller(script string) (string, error) {
	// Both outputs in one keep their order. Without that, a progress line of
	// apt hides its error.
	out, err := runOpt(cmdOpt{Timeout: 2 * time.Hour}, "/bin/bash", "-c", `exec /bin/bash "$0" 2>&1`, script)
	var x *exec.ExitError
	if err == nil || !errors.As(err, &x) {
		return "", err // it did not end by itself, so its last line says nothing
	}
	return failLine(out), err
}

// failLine picks the error from the output of an installation: what the script
// says itself, else the start of the last errors of apt, else the last line.
func failLine(out string) string {
	last, apt, in := "", "", false
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "== ") { // the step before went well
			apt = ""
		}
		e := strings.HasPrefix(l, "E: ")
		if e && !in {
			apt = l
		}
		in = e
		if l != "" && !strings.HasPrefix(l, `See "`) { // systemctl adds where to read more
			last = l
		}
	}
	if apt != "" && !strings.HasPrefix(last, "錯誤：") {
		return apt
	}
	return last
}

// answers waits until the page of the new version works.
func answers(want string) error {
	if v := toolVersion("/opt/nas/bin/nasd"); v != want {
		if _, err := os.Stat(fallbackMark()); err == nil { // set since this update began
			return fmt.Errorf("新版 %s 一直無法啟動", want)
		}
		return fmt.Errorf("裝好的版本是 %s，不是 %s", v, want)
	}
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(2 * time.Second) {
		if _, err := run("curl", "-fsko", "/dev/null", "-m", "5", "https://127.0.0.1:5001/api/hello"); err == nil {
			// It must also stay up.
			time.Sleep(15 * time.Second)
			if _, err := run("systemctl", "is-active", "--quiet", "nasd"); err == nil {
				return nil
			}
		}
	}
	return errors.New("新版沒有啟動，已改回舊版")
}

// followSuccess reports a success, which is only known when the new version
// has been running for a while.
func followSuccess() {
	for range 60 {
		time.Sleep(5 * time.Second)
		followUpdate()
	}
}

// followUpdate reports the result after the restart.
func followUpdate() {
	b, err := os.ReadFile(updResult())
	if err != nil {
		return
	}
	var i UpdateItem
	if json.Unmarshal(b, &i) == nil && i.To != "" && i.Told {
		i.Told = false
		setUpdates(func(s *UpdateStatus) { s.History = append(s.History, i) })
		avoid(i.To) // the fallback noted it too, but maybe after this nasd had read the settings
	} else if i.To != "" {
		record(i)
		if i.Err != "" {
			event("error", "NAS 主程式更新失敗，已改回 "+i.From+"："+i.Err)
			update(func(s *State) error {
				if s.Updates.Bad == nil {
					s.Updates.Bad = map[string]string{}
				}
				s.Updates.Bad["nasd"] = i.To
				return nil
			})
		} else {
			event("info", "NAS 主程式已更新到 "+i.To)
		}
	}
	os.Remove(updResult())
}

// openSelf asks the source of c for its newest version, and keeps what that one
// is and what it changes. Without a version, h is empty.
func openSelf(c UpdateConf) (h updHead, br *bufio.Reader, end func(), err error) {
	end = func() {}
	if c.Source == "" {
		c.Source = updSource
	}
	hc := &http.Client{Timeout: 30 * time.Minute}
	resp, err := hc.Get(c.Source)
	if err != nil {
		return h, nil, end, errors.New("連不上 NAS 主程式的更新來源")
	}
	end = func() { resp.Body.Close() }
	if resp.StatusCode == 404 && c.Source == updSource {
		setNext(h)
		return h, nil, end, nil // nothing published yet
	}
	if resp.StatusCode != 200 {
		return h, nil, end, fmt.Errorf("NAS 主程式的更新來源回應 %s", resp.Status)
	}
	br = bufio.NewReaderSize(resp.Body, 64<<10)
	if h, err = readHead(br, pubKey()); err != nil {
		err = fmt.Errorf("NAS 主程式的更新來源：%w", err)
	} else {
		setNext(h)
	}
	return h, br, end, err
}

func latestSelf(c UpdateConf) (string, error) {
	h, _, end, err := openSelf(c)
	end()
	return h.Version, err
}

// checkSelf installs a new version, or returns its name when it waits because
// automatic updates are off.
func checkSelf(c UpdateConf, log func(string), force bool) (string, error) {
	h, br, end, err := openSelf(c)
	defer end()
	if err != nil || h.Version == "" {
		return "", err
	}
	if !newer(h.Version, version) || !force && c.Bad["nasd"] == h.Version {
		return "", nil
	}
	if c.NoSelf && !force {
		return "NAS 主程式 " + h.Version, nil
	}
	log("NAS 主程式 " + version + " → " + h.Version + "\n")
	if err := cleanUpdate(); err != nil {
		return "", err
	}
	h.Notes = "" // they are kept already
	l, _ := json.Marshal(h)
	return "", putUpdate(io.MultiReader(strings.NewReader(updMagic+string(l)+"\n"), br))
}

// putUpdate stores and starts an update; cleanUpdate came before.
func putUpdate(r io.Reader) error {
	h, err := takeUpdate(r, updDir+"/pkg", version)
	if err == nil {
		err = installUpdate(h)
	}
	if err != nil {
		os.RemoveAll(updDir)
		selfBusy.Store(false)
	}
	return err
}
