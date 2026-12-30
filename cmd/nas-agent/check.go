package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"nasos/internal/link"
)

// finding is one line of a test or a repair, in words for the person.
type finding struct {
	State state
	Name  string
	Text  string
}

type state int

const (
	fine  state = iota
	fixed       // a repair changed it
	note        // worth knowing, a backup works all the same
	wrong       // a backup would fail
)

func (s state) String() string { return [...]string{"正常", "已修好", "注意", "要處理"}[s] }

type report struct {
	kind string // 測試, 修復
	at   time.Time
	list []finding
}

func newReport(kind string) *report { return &report{kind: kind, at: time.Now()} }

func (r *report) add(s state, name, text string, a ...any) {
	r.list = append(r.list, finding{s, name, fmt.Sprintf(text, a...)})
}

func (r *report) count(s state) (n int) {
	for _, f := range r.list {
		if f.State == s {
			n++
		}
	}
	return n
}

// head is the result in one sentence.
func (r *report) head() string {
	bad, notes, done := r.count(wrong), r.count(note), r.count(fixed)
	switch {
	case r.kind == "測試" && bad > 0:
		return fmt.Sprintf("有 %d 項要處理，現在備份會失敗", bad)
	case r.kind == "測試" && notes > 0:
		return fmt.Sprintf("可以備份，有 %d 項要注意", notes)
	case r.kind == "測試":
		return "測試通過，可以正常備份"
	case bad > 0 && done > 0:
		return fmt.Sprintf("修好 %d 項，還有 %d 項要你處理", done, bad)
	case bad > 0:
		return fmt.Sprintf("有 %d 項沒辦法在這台電腦上修好", bad)
	case done > 0:
		return fmt.Sprintf("修好了 %d 項", done)
	}
	return "沒有發現需要修復的地方"
}

// lines puts what needs the person first.
func (r *report) lines() string {
	l := slices.Clone(r.list)
	slices.SortStableFunc(l, func(a, b finding) int { return int(b.State) - int(a.State) })
	var s []string
	for _, f := range l {
		s = append(s, fmt.Sprintf("[%s] %s：%s", f.State, f.Name, f.Text))
	}
	return strings.Join(s, "\n")
}

// text is the whole result, to save or to send to somebody. It holds no key.
func (r *report) text() string {
	return fmt.Sprintf("NAS 備份的%s結果\n電腦：%s\n時間：%s\n程式版本：%s（%s）\n\n%s\n\n%s\n", r.kind, hostname(), r.at.Format("2006-01-02 15:04"), version, goos, r.head(), r.lines())
}

// print is for a command. The error only sets the exit code.
func (r *report) print() error {
	fmt.Println(r.head())
	fmt.Println()
	fmt.Println(r.lines())
	if r.count(wrong) > 0 {
		return errReported
	}
	return nil
}

var errReported = errors.New("reported")

const newProgram = "請在 NAS 的「其他電腦」按這台電腦的「更多」，選「重新安裝備份程式」，再到這台電腦安裝新的。"

// hello asks the NAS what a backup would meet. It changes nothing there. A NAS
// before 0.7.12 leaves h.Name empty.
func (n *nas) hello() (h link.Hello, addr string, err error) {
	err = n.do(20*time.Second, "GET", "/hello?os="+goos+"&arch="+goarch, nil, func(w *http.Response) error {
		if b, err := io.ReadAll(io.LimitReader(w.Body, 1<<20)); err != nil {
			return err
		} else if len(b) > 0 && json.Unmarshal(b, &h) != nil {
			h = link.Hello{}
		}
		return nil
	})
	return h, n.addr(), err
}

// unreached says why there was no answer and what helps.
func unreached(err error) string {
	var t net.Error
	is := func(l ...syscall.Errno) bool {
		return slices.ContainsFunc(l, func(e syscall.Errno) bool { return errors.Is(err, e) })
	}
	// The second numbers are those of Windows.
	switch {
	case strings.Contains(err.Error(), "not the NAS that made the code"):
		return "這個位址上的不是原來那台 NAS，可能是別的裝置用了它的 IP，或 NAS 重新安裝過。請確認 NAS 的 IP。NAS 重新安裝過的話，請在「其他電腦」重新產生安裝程式。"
	case is(syscall.ECONNREFUSED, 10061):
		return "找得到 NAS 的位址，但它的 " + link.Port + " 連接埠沒有開。請確認 NAS 已經開機完成，而且這台電腦還在 NAS 的「其他電腦」清單上。"
	case is(syscall.ENETUNREACH, syscall.EHOSTUNREACH, 10051, 10065):
		return "這台電腦連不到 NAS 所在的網路。請確認網路線或 Wi-Fi 已經連上，而且和 NAS 在同一個網路。"
	case errors.As(err, &t) && t.Timeout():
		return "NAS 沒有回應。請確認 NAS 已經開機、這台電腦和 NAS 在同一個網路，而且防火牆沒有擋住連到 " + link.Port + " 連接埠的連線。"
	}
	return "連不上 NAS。請確認 NAS 已經開機，而且這台電腦連得到它的 " + link.Port + " 連接埠。（" + err.Error() + "）"
}

func gb(n int64) string {
	if n < 1<<30 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	if n < 1<<40 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%.1f TB", float64(n)/(1<<40))
}

// lastly names the end of the last backup.
func lastly(r *report) {
	l := readMemory().Last
	if l == nil {
		return
	}
	switch l.State {
	case "done":
		r.add(fine, "上次備份", "成功。")
	case "warning":
		r.add(note, "上次備份", "完成，但有檔案沒有備份到：%s", l.Message)
	case "stopped":
		r.add(note, "上次備份", "被停止，沒有完成。")
	default:
		r.add(note, "上次備份", "失敗，NAS 的「其他電腦」會說明原因。（%s）", l.Message)
	}
}

// examine finds out whether a backup would work. It changes nothing on this
// computer or the NAS, and makes no backup and no snapshot. extra is the code
// in the program that was opened, for a computer without the installed one.
func examine(extra string) *report {
	r := newReport("測試")
	if err := admin(); err != nil {
		r.add(wrong, "權限", "%s", err)
		return r
	}
	r.add(fine, "權限", "有系統管理員權限。")
	c, err := readCode()
	there := err == nil
	if !there {
		if c, err = readSpare(); err == nil {
			r.add(wrong, "設定", "不見了或已經損壞，可以用備用的一份補回。%s。", doRepair)
		} else if c, err = link.Parse(extra); err != nil {
			r.add(wrong, "設定", "%s", noCode())
			return r
		} else if installed() {
			r.add(wrong, "設定", "不見了或已經損壞，可以用這個檔案補回。%s。", doRepair)
		} else {
			r.add(note, "安裝", "這台電腦還沒安裝，以下是用這個檔案裡的設定測試的結果。")
		}
	}
	n := &nas{code: c}
	h, addr, err := n.hello()
	if t := trouble(err); t != "" {
		r.add(fine, "連線", "連得到 NAS（%s）。", addr)
		r.add(wrong, "備份金鑰", "%s", t)
	} else if err != nil {
		r.add(wrong, "連線", "%s", unreached(err))
	} else {
		r.add(fine, "連線", "連得到 NAS（%s）。", addr)
		r.add(fine, "備份金鑰", "NAS 接受這台電腦的金鑰。")
	}
	known := err == nil && h.Name != ""
	if err == nil && !known {
		r.add(note, "NAS 的版本", "NAS 是 0.7.12 以前的版本，這次沒辦法檢查它的可用空間和要備份的內容。")
	}
	if there || installed() {
		if checkService(r) && known {
			checkContact(r, h)
		}
		checkRestic(r, h)
	}
	if known {
		used := checkSources(r, h.Plan)
		checkRoom(r, h, used)
	} else if err != nil {
		checkSources(r, link.Plan{What: "all"}) // at least the drive of the system
	}
	if there {
		lastly(r)
	}
	return r
}

func noCode() string {
	if installed() {
		return "這台電腦的備份設定不見了或已經損壞。" + newProgram
	}
	return "這台電腦還沒安裝「NAS 備份」。請在 NAS 的「其他電腦」按「新增」，下載這台電腦的安裝程式。"
}

// checkContact asks the NAS when the service called. The test itself may get
// through where the service does not.
func checkContact(r *report, h link.Hello) {
	switch {
	case h.Seen < 0:
		r.add(note, "背景連線", "NAS 還沒收到這台電腦背景服務的連線。剛安裝的話，請過一分鐘再測試一次。")
	case h.Seen > 180:
		r.add(wrong, "背景連線", "背景服務已經 %s沒有連上 NAS，但現在的測試連得到。%s。還是一樣的話，請檢查防毒軟體或防火牆有沒有擋住 %s。", ago(h.Seen), doRepair, program)
	default:
		r.add(fine, "背景連線", "背景服務有在和 NAS 連線。")
	}
	if want := h.Agent; want != "" && fileSum(program) != want {
		r.add(note, "程式版本", "和 NAS 上的不同，平常會自動更新。過了一天還是這樣的話，%s。", doRepair)
	}
	if !h.Enabled {
		r.add(note, "排程", "NAS 上的排程已停用，不會自動備份。")
	}
}

func ago(s int) string {
	switch {
	case s < 7200:
		return fmt.Sprintf("%d 分鐘", s/60)
	case s < 2*86400:
		return fmt.Sprintf("%d 小時", s/3600)
	}
	return fmt.Sprintf("%d 天", s/86400)
}

// checkRestic looks at the program that carries the data. The NAS hands it out
// with the first backup.
func checkRestic(r *report, h link.Hello) {
	const name = "資料傳輸程式"
	f := resticFile()
	if _, err := os.Stat(f); err != nil {
		if l := readMemory().Last; l != nil && l.State != "stopped" {
			r.add(note, name, "備份過，但 %s 不見了，下次備份會重新下載。如果一再發生，多半是防毒軟體刪除的，請把資料夾 %s 加入排除清單。", f, stateDir)
		} else {
			r.add(fine, name, "第一次備份時會從 NAS 下載。")
		}
		return
	}
	if h.Restic != "" && fileSum(f) != h.Restic {
		r.add(fine, name, "下次備份會從 NAS 下載新的。")
		return
	}
	if err := runs(f, "version"); err != nil {
		r.add(wrong, name, "%s 無法執行，多半是防毒軟體擋住了，請把資料夾 %s 加入排除清單。（%s）", f, stateDir, err)
		return
	}
	r.add(fine, name, "可以執行。")
}

// runs starts a program that ends at once.
func runs(f string, a ...string) error {
	ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
	defer stop()
	c := exec.CommandContext(ctx, f, a...)
	low(c)
	if out, err := c.CombinedOutput(); err != nil {
		return errors.New(tail(string(out), err))
	}
	return nil
}

// checkRoom compares what is in use here with what is free there. used < 0: not known.
func checkRoom(r *report, h link.Hello, used int64) {
	const name = "NAS 的空間"
	switch {
	case h.Full != "":
		r.add(wrong, name, "%s。", strings.TrimSuffix(h.Full, "。"))
	case !h.Good && used > h.Free-5<<30:
		r.add(note, name, "還有 %s，這台電腦要備份的磁碟用了 %s。第一次備份可能放不下，壓縮後會小一些。", gb(h.Free), gb(used))
	default:
		r.add(fine, name, "還有 %s。", gb(h.Free))
	}
	if h.Busy {
		r.add(note, "NAS 的工作", "NAS 正在整理或還原這台電腦的備份，完成後才會開始新的備份。")
	}
}

// checkFolders is for a plan that names folders.
func checkFolders(r *report, p link.Plan) {
	var gone []string
	for _, f := range p.Paths {
		if _, err := os.Lstat(f); err != nil {
			gone = append(gone, f)
		}
	}
	switch {
	case len(gone) == len(p.Paths):
		r.add(wrong, "要備份的資料夾", "一個都找不到：%s。請到 NAS 的「其他電腦」編輯要備份的資料夾。", strings.Join(gone, "、"))
	case len(gone) > 0:
		r.add(note, "要備份的資料夾", "找不到 %s，其他的會照常備份。", strings.Join(gone, "、"))
	default:
		r.add(fine, "要備份的資料夾", "%d 個都找得到。", len(p.Paths))
	}
}

func exists(f string) bool { _, err := os.Lstat(f); return err == nil }

// ownFiles names what the owner of this computer put into the folder of the
// settings. A removal leaves it alone.
func ownFiles() (r []string) {
	for _, x := range []string{"before", "after"} {
		if f := filepath.Join(confDir, x+hookExt); exists(f) {
			r = append(r, "你自己放的指令檔還在："+f)
		}
	}
	return r
}
