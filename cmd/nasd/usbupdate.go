package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

/*
Updates from a USB stick

The stick is only mounted while it is read, read-only, and nothing on it can
run. An update file must have the same signature as one from the page.
*/

type USBUpdate struct {
	Dev     string `json:"dev"`
	Label   string `json:"label"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Error   string `json:"error"`
}

var (
	usbMu sync.Mutex
	usbFS = map[string]string{"vfat": "vfat", "exfat": "exfat", "ntfs": "ntfs3", "ext4": "ext4", "ext3": "ext4", "ext2": "ext4"}
)

// usbParts lists file systems on USB disks that nothing else uses.
func usbParts() ([]blockDev, error) {
	devs, err := lsblk()
	if err != nil {
		return nil, err
	}
	return usbPartsOf(devs), nil
}

func usbPartsOf(devs []blockDev) []blockDev {
	l := []blockDev{}
	for _, d := range devs {
		if d.Type != "disk" || d.Tran != "usb" {
			continue
		}
		d.walk(func(b blockDev) {
			if usbFS[b.FSType] != "" && len(b.Children) == 0 && !slices.ContainsFunc(b.Mounts, func(m string) bool { return m != "" }) {
				l = append(l, b)
			}
		})
	}
	return l
}

func withUSB(b blockDev, write bool, fn func(dir string) error) error {
	usbMu.Lock()
	defer usbMu.Unlock()
	dir := "/run/nas-usb"
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	o := "nosuid,nodev,noexec,ro"
	if write {
		o = "nosuid,nodev,noexec"
	}
	if _, err := run("mount", "-t", usbFS[b.FSType], "-o", o, b.Path, dir); err != nil {
		return fmt.Errorf("讀不到 USB 隨身碟 %s：%w", b.Name, err)
	}
	defer run("umount", "-l", dir)
	return fn(dir)
}

// usbNAS lists update files in the top folder of a mounted stick.
func usbNAS(dir string) []string {
	l := []string{}
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		if e.Type().IsRegular() && strings.EqualFold(filepath.Ext(e.Name()), ".nas") && !strings.HasPrefix(e.Name(), ".") {
			l = append(l, e.Name())
		}
	}
	return l
}

func usbUpdates() ([]USBUpdate, error) {
	ps, err := usbParts()
	if err != nil {
		return nil, err
	}
	l := []USBUpdate{}
	for _, p := range ps {
		err := withUSB(p, false, func(dir string) error {
			for _, n := range usbNAS(dir) {
				u := USBUpdate{Dev: p.Name, Label: p.Label, Name: n}
				f, err := openPlain(filepath.Join(dir, n))
				if err == nil {
					var h updHead
					h, err = readHead(bufio.NewReaderSize(f, 64<<10), pubKey())
					u.Version = h.Version
					f.Close()
				}
				if err != nil {
					u.Error = err.Error()
				}
				l = append(l, u)
			}
			return nil
		})
		if err != nil {
			l = append(l, USBUpdate{Dev: p.Name, Label: p.Label, Error: err.Error()})
		}
	}
	return l, nil
}

func openPlain(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

// usbOpen finds the stick again and hands its file to fn.
func usbOpen(dev, name string, fn func(*os.File) error) error {
	ps, err := usbParts()
	if err != nil {
		return err
	}
	for _, p := range ps {
		if p.Name != dev {
			continue
		}
		return withUSB(p, false, func(dir string) error {
			if !slices.Contains(usbNAS(dir), name) {
				return errors.New("USB 隨身碟上找不到這個檔案")
			}
			f, err := openPlain(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			defer f.Close()
			return fn(f)
		})
	}
	return errors.New("找不到 USB 隨身碟，請重新插上")
}

func updateFromUSB(dev, name string) error {
	if err := cleanUpdate(); err != nil {
		return err
	}
	err := usbOpen(dev, name, func(f *os.File) error { return putUpdate(f) })
	if err != nil { // also when putUpdate was not reached
		os.RemoveAll(updDir)
		selfBusy.Store(false)
	}
	return err
}

// The menu on the screen is a process of its own. It leaves its wish here,
// because only nasd knows whether a job is running.
func screenAsk() string { return runDir + "/screen-ask" }

type screenWish struct{ Dev, Name string }

func screenLoop() {
	for ; ; time.Sleep(2 * time.Second) {
		b, err := os.ReadFile(screenAsk())
		if err != nil {
			continue
		}
		os.Remove(screenAsk())
		var w screenWish
		msg := "OK"
		if json.Unmarshal(b, &w) == nil {
			event("warn", "在 NAS 的螢幕前選擇從 USB 更新："+w.Name)
			if err := updateFromUSB(w.Dev, w.Name); err != nil {
				msg = "refused"
				event("error", "從 USB 更新沒有開始："+err.Error())
			}
		}
		os.WriteFile(screenAsk()+".out", []byte(msg), 0o600)
	}
}

func consoleUSB(ask func(string) string) error {
	l, err := usbUpdates()
	if err != nil {
		return err
	}
	ok := []USBUpdate{}
	for _, u := range l {
		if u.Error == "" && newer(u.Version, version) {
			ok = append(ok, u)
			fmt.Printf("    %d  %s  (version %s)\n", len(ok), plainASCII(u.Name), u.Version)
		}
	}
	if len(ok) == 0 {
		return errors.New("no newer signed .nas file in the top folder of a USB stick")
	}
	var i int
	if _, err := fmt.Sscan(ask("  Which file? "), &i); err != nil || i < 1 || i > len(ok) {
		return errors.New("nothing chosen")
	}
	if ask("  Type YES to update to "+ok[i-1].Version+": ") != "YES" {
		return errors.New("nothing changed")
	}
	os.Remove(screenAsk() + ".out")
	b, _ := json.Marshal(screenWish{ok[i-1].Dev, ok[i-1].Name})
	if err := writeFile(screenAsk(), string(b), 0o600); err != nil {
		return err
	}
	for range 120 {
		time.Sleep(time.Second)
		if b, err := os.ReadFile(screenAsk() + ".out"); err == nil {
			if string(b) != "OK" {
				return errors.New("the update was refused, see the log on the page")
			}
			fmt.Println("  Checked. The update takes a few minutes. Do not switch off.")
			return nil
		}
	}
	return errors.New("no answer from the NAS service")
}

// plainASCII keeps what the Linux console can show.
func plainASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r > 126 {
			return '?'
		}
		return r
	}, s)
}
