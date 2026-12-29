package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

/*
The version before the last update stays on the disk, so that the NAS can go
back: by itself when the new one keeps crashing, or by hand from the page, the
screen or rescue mode. Going back swaps the two, so it can also be undone.
*/

var (
	binDir  = "/opt/nas/bin"
	prevDir = "/opt/nas/previous"
	unitDir = "/etc/systemd/system"
)

var (
	nasBins  = []string{"nasd", "versitygw", "rclone", "nas-cloud", "lego", "workerd", "nas-tailscale"}
	nasUnits = []string{"nasd.service", "nas-target.service", "nas-fallback.service"}
)

// Older versions know nothing of the root lock and would run scripts as root.
const rootLockSince = "0.4.0"

func prevVersion() string {
	b, _ := os.ReadFile(prevDir + "/version")
	if v := strings.TrimSpace(string(b)); reSemver.MatchString(v) {
		return v
	}
	return ""
}

func canGoBack() error {
	v := prevVersion()
	if v == "" || v == installedVersion() {
		return errors.New("沒有上一版可以改回")
	}
	if rootLocked() && v != rootLockSince && !newer(v, rootLockSince) {
		return fmt.Errorf("上一版 %s 沒有 root 鎖定功能，鎖定後不能改回", v)
	}
	return nil
}

// keepPrevious stores the running programs before an update.
func keepPrevious(from string) error {
	tmp := prevDir + ".new"
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	for _, b := range nasBins {
		if _, err := os.Stat(binDir + "/" + b); err != nil {
			continue // the older version did not have it yet
		}
		if _, err := run("cp", "-a", binDir+"/"+b, tmp+"/"+b); err != nil {
			return err
		}
	}
	for _, u := range nasUnits {
		run("cp", "-a", unitDir+"/"+u, tmp+"/"+u)
	}
	if err := writeFile(tmp+"/version", from+"\n", 0o644); err != nil {
		return err
	}
	os.RemoveAll(prevDir)
	return os.Rename(tmp, prevDir)
}

// swapPrevious puts the previous version in place and keeps the current one.
// nasd must not be running.
func swapPrevious(now string) error {
	os.RemoveAll(finishDir() + "ing")
	os.RemoveAll(finishDir()) // or the newer version would come again
	if prevVersion() == "" {
		return errors.New("沒有上一版可以改回")
	}
	if _, err := os.Stat(prevDir + "/nasd"); err != nil {
		return err
	}
	old := prevDir + ".old"
	os.RemoveAll(old)
	if err := os.Rename(prevDir, old); err != nil {
		return err
	}
	if err := keepPrevious(now); err != nil {
		os.RemoveAll(prevDir)
		os.Rename(old, prevDir)
		return err
	}
	if err := putFiles(old, unitDir); err != nil {
		return errors.Join(err, putFiles(prevDir, unitDir))
	}
	return os.RemoveAll(old)
}

// putFiles installs programs and units from a folder, each in one step.
func putFiles(from, units string) error {
	for _, b := range nasBins {
		if _, err := os.Stat(from + "/" + b); err != nil {
			continue
		}
		if _, err := run("cp", from+"/"+b, binDir+"/."+b); err != nil {
			return err
		}
		if err := errors.Join(os.Chmod(binDir+"/."+b, 0o755), os.Rename(binDir+"/."+b, binDir+"/"+b)); err != nil {
			return err
		}
	}
	for _, u := range nasUnits {
		b, err := os.ReadFile(from + "/" + u)
		if err != nil {
			continue
		}
		if err := writeFile(units+"/"+u, string(b), 0o644); err != nil {
			return err
		}
	}
	run("sync")
	return nil
}

func putResult(i UpdateItem) {
	b, _ := json.Marshal(i)
	writeFile(updResult(), string(b), 0o600)
}

// goBack is asked for on the page.
func goBack(by string) error {
	if err := canGoBack(); err != nil {
		return err
	}
	if !selfBusy.CompareAndSwap(false, true) {
		return errors.New("正在更新 NAS 主程式")
	}
	if err := avoid(version); err != nil {
		selfBusy.Store(false)
		return err
	}
	event("warn", by+" 把 NAS 主程式改回上一版 "+prevVersion())
	go func() {
		for jobsRunning() || len(updates.busy) > 0 {
			time.Sleep(2 * time.Second)
		}
		// From a copy, because the swap replaces the program itself.
		_, err := run("cp", binDir+"/nasd", "/opt/nas/nasd-swap") // programs cannot run in /run
		if err == nil {
			_, err = run("systemd-run", "--unit=nas-selfupdate", "--collect", "--quiet", "/opt/nas/nasd-swap", "go-back", version)
		}
		if err != nil {
			event("error", "沒有改回上一版："+err.Error())
			selfBusy.Store(false)
		}
	}()
	return nil
}

// avoid keeps the automatic update from installing a version again.
func avoid(v string) error {
	return update(func(s *State) error {
		if s.Updates.Bad == nil {
			s.Updates.Bad = map[string]string{}
		}
		s.Updates.Bad["nasd"] = v
		return nil
	})
}

func goBackMain(now string) error {
	to := prevVersion()
	run("systemctl", "stop", "nasd")
	err := swapPrevious(now)
	run("systemctl", "daemon-reload")
	run("systemctl", "reset-failed", "nasd")
	if err == nil {
		wakeForOlder(to)
	}
	i := UpdateItem{Name: selfName, From: now, To: to, Time: time.Now()}
	if err == nil {
		run("systemctl", "start", "nasd")
		if err = answers(to); err != nil {
			run("systemctl", "stop", "nasd")
			err = errors.Join(err, swapPrevious(to))
			run("systemctl", "daemon-reload")
			run("systemctl", "reset-failed", "nasd")
		}
	}
	if err != nil {
		i.Err = err.Error()
		putResult(i)
		run("systemctl", "start", "nasd")
		return err
	}
	event("info", "NAS 主程式已改回 "+to)
	return nil
}

func fallbackMark() string { return filepath.Join(stateDir, "fell-back") }

// fallback runs, from the previous version, when nasd failed again and again.
// It goes back once after an update. If that is not the cause, rescue mode
// answers on the page instead.
func fallback() error {
	if err := loadState(); err == nil && canGoBack() == nil {
		fi, err := os.Stat(prevDir + "/version")
		_, done := os.Stat(fallbackMark())
		if err == nil && time.Since(fi.ModTime()) < 7*24*time.Hour && done != nil {
			now, to := installedVersion(), prevVersion()
			os.WriteFile(fallbackMark(), []byte(now), 0o600)
			if err := swapPrevious(now); err != nil {
				return err
			}
			avoid(now)
			event("error", "NAS 主程式 "+now+" 一直無法執行，已自動改回 "+to)
			// For the page, once it works again. An update that is still at work
			// notices this and writes the result itself.
			if _, err := run("systemctl", "is-active", "--quiet", "nas-selfupdate"); err != nil {
				putResult(UpdateItem{Name: selfName, From: to, To: now, Time: time.Now(), Err: "新版 " + now + " 一直無法執行", Told: true})
			}
			run("systemctl", "daemon-reload")
			run("systemctl", "reset-failed", "nasd")
			_, err := run("systemctl", "start", "--no-block", "nasd")
			return err
		}
	}
	event("error", "NAS 主程式一直無法執行，已進入救援模式")
	_, err := run("systemctl", "start", "--no-block", "nas-rescue.service")
	return err
}

func versionFile() string { return filepath.Join(stateDir, "version") }

// installedVersion also works when the program does not start any more.
func installedVersion() string {
	if v := toolVersion(binDir + "/nasd"); v != "" {
		return v
	}
	b, _ := os.ReadFile(versionFile())
	return strings.TrimSpace(string(b))
}
