package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"nasos/internal/link"
)

// spareFile is a second copy of the code, for a repair. Both folders are for
// administrators only.
func spareFile() string { return filepath.Join(stateDir, "code") }

func readSpare() (link.Code, error) {
	b, err := os.ReadFile(spareFile())
	if err != nil {
		return link.Code{}, err
	}
	return link.Parse(string(b))
}

func writeCode(c link.Code) error {
	for _, f := range []string{codeFile(), spareFile()} {
		if err := put(f, []byte(c.String()+"\n"), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// spare keeps the second copy of an installation from before 0.7.12.
func spare(c link.Code) {
	if x, err := readSpare(); err != nil || x.String() != c.String() {
		put(spareFile(), []byte(c.String()+"\n"), 0o600)
	}
}

// repair finds what is broken in the installation and mends it. The computer
// stays the same one for the NAS, so its backups go on. extra is the code in
// the program that was opened, or "".
func repair(extra string) *report {
	r := newReport("修復")
	if err := admin(); err != nil {
		r.add(wrong, "權限", "%s", err)
		return r
	}
	made := !exists(confDir) || !exists(stateDir)
	for _, d := range []string{confDir, stateDir} { // sets the rights again too
		if err := privateDir(d); err != nil {
			r.add(wrong, "資料夾", "無法建立 %s：%s", d, err)
			return r
		}
	}
	if made {
		r.add(fixed, "資料夾", "已重新建立。")
	}

	// The settings: the installed ones, their copy, those of the opened file.
	again := false // the service has to start anew
	mine, _ := link.Parse(extra)
	c, err := readCode()
	if err != nil {
		if c, err = readSpare(); err != nil {
			c, err = link.Parse(extra)
		}
		if err != nil {
			mendEntry(r)
			r.add(wrong, "設定", "%s", "這台電腦的備份設定不見了或已經損壞，沒辦法在這裡修復。"+newProgram+"NAS 上原本的備份會接著用。")
			return r
		}
		if err := writeCode(c); err != nil {
			r.add(wrong, "設定", "無法寫入 %s：%s", codeFile(), err)
			return r
		}
		r.add(fixed, "設定", "已經補回。")
		again = true
	}
	n := &nas{code: c}
	h, addr, err := n.hello()
	if badKey(err) && mine.ID == c.ID && mine.Token != c.Token {
		// The person made a new program for this very computer and opened it.
		m := &nas{code: mine}
		if h2, a2, err2 := m.hello(); err2 == nil {
			if err := writeCode(mine); err != nil {
				r.add(wrong, "設定", "無法寫入 %s：%s", codeFile(), err)
				return r
			}
			n, h, addr, err, again = m, h2, a2, nil, true
			r.add(fixed, "備份金鑰", "舊的已經失效，換成這個檔案裡的新金鑰。")
		}
	}
	if err == nil && !again {
		r.add(fine, "設定", "完整，NAS 也接受。")
	}
	if b, err := os.ReadFile(memoryFile()); err == nil && !json.Valid(b) {
		os.Remove(memoryFile())
		r.add(fixed, "執行記錄", "已經損壞，重新開始記錄。")
	}

	if mendProgram(r, n, h.Agent) {
		again = true
	}
	mendService(r, again)
	mendEntry(r)

	switch t := trouble(err); {
	case t != "":
		showRefused(badKey(err))
		if mine.ID != "" && mine.ID != c.ID {
			t += "這個檔案是給另一台電腦用的，要改用它的話，請選「重新安裝」。"
		}
		r.add(wrong, "備份金鑰", "%s", t)
	case err != nil:
		r.add(wrong, "連線", "%s", unreached(err))
	default:
		r.add(fine, "連線", "連得到 NAS（%s）。", addr)
		if h.Name != "" && r.count(wrong) == 0 {
			waitContact(r, n, again)
		}
	}
	return r
}

// waitContact sees with the eyes of the NAS whether the service came through.
func waitContact(r *report, n *nas, again bool) {
	start, limit := time.Now(), 180
	for {
		h, _, err := n.hello()
		if again {
			limit = int(time.Since(start).Seconds()) + 1
		}
		if err == nil && h.Seen >= 0 && h.Seen <= limit {
			r.add(fine, "背景連線", "背景服務已經連上 NAS。")
			return
		}
		if time.Since(start) > 75*time.Second {
			r.add(note, "背景連線", "背景服務還沒連上 NAS。請過幾分鐘用「測試」再看一次。")
			return
		}
		time.Sleep(2 * time.Second)
	}
}

// mendProgram puts the right program in place. want is its hash, "" if the NAS
// did not say. true: the service has to start anew.
func mendProgram(r *report, n *nas, want string) bool {
	const name = "程式檔"
	have := fileSum(program)
	bad := have == "" || want != "" && have != want
	if want == "" && have != "" && runs(program, "version") != nil {
		bad = true
	}
	if !bad {
		r.add(fine, name, "完整。")
		return false
	}
	what := "損壞或版本和 NAS 上的不同"
	if have == "" {
		what = "不見了"
	}
	// A running program can't be replaced on Windows, and a backup under way
	// starts again later.
	if err := stopService(); err != nil {
		r.add(wrong, name, "%s，而且無法停止備份服務：%s", what, err)
		return true
	}
	err := os.MkdirAll(filepath.Dir(program), 0o755)
	if err == nil && want != "" {
		err = n.update(program, want)
	} else if err == nil {
		err = placeSelf()
	}
	if err != nil {
		r.add(wrong, name, "%s，無法換成好的：%s。%s", what, strings.TrimSuffix(err.Error(), "."), "如果是防毒軟體擋住的，請把 "+filepath.Dir(program)+" 加入排除清單再試。")
		return true
	}
	r.add(fixed, name, "%s，已經換成完整的。", what)
	return true
}

// placeSelf installs a copy of the program that runs now.
func placeSelf() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if strings.EqualFold(self, program) {
		return errors.New("連不上 NAS，沒辦法下載新的程式")
	}
	b, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	_, end := sealed(b) // everybody can read the installed program
	if err := os.MkdirAll(filepath.Dir(program), 0o755); err != nil {
		return err
	}
	if err := put(program, b[:end], 0o755); err != nil {
		return err
	}
	return os.Chmod(program, 0o755) // whatever the umask
}
