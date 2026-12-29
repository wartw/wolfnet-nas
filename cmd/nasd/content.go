package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

/*
Ransomware that keeps the names

guard.go sees files get strange names. This part looks inside: after every
write, from whatever protocol, the kernel names the file and the process. The
NAS keeps a fingerprint in an attribute of the file that only root can write:
SHA-256, the format, whether the file is complete, and how random it looks.
A hash alone only says that a file changed, which is what files are for. So a
new hash leads to the question what the file turned into: a document that is
no document any more but noise was encrypted. Ten of those in ten minutes from
one person, container or NFS folder raise the alarm.

A daily pass gives files their first fingerprint and finds what changed while
nobody watched, also when the time of the file was set back.
*/

const (
	fpAttr      = "trusted.nas.fp"
	badAttr     = "trusted.nas.bad" // size and time of a file found encrypted
	fpWhole     = 64 << 20          // larger files are hashed in samples
	fpPart      = 64 << 10
	fpParts     = 16
	noiseWindow = 10 * time.Minute
	noiseLimit  = 10
)

// print describes the content of a file.
type fprint struct {
	Size, Mtime int64
	Sum         string // SHA-256 of the file, or of the samples of a large one
	Kind        string // see sniff; empty when unknown
	Whole       bool   // the end that belongs to the format is there
	Noise       int    // samples that look random, in percent
}

func (p fprint) String() string {
	return fmt.Sprintf("1 %d %d %s %s %t %d", p.Size, p.Mtime, p.Sum, firstOf(p.Kind, "-"), p.Whole, p.Noise)
}

func parsePrint(s string) (p fprint, ok bool) {
	v := 0
	n, _ := fmt.Sscanf(s, "%d %d %d %s %s %t %d", &v, &p.Size, &p.Mtime, &p.Sum, &p.Kind, &p.Whole, &p.Noise)
	if p.Kind == "-" {
		p.Kind = ""
	}
	return p, n == 7 && v == 1
}

type magic struct {
	kind, at0 string
	off       int
}

var magics = []magic{
	{"pdf", "%PDF-", 0}, {"zip", "PK\x03\x04", 0}, {"zip", "PK\x05\x06", 0}, {"ole", "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1", 0},
	{"jpg", "\xff\xd8\xff", 0}, {"png", "\x89PNG\r\n\x1a\n", 0}, {"gif", "GIF8", 0}, {"tif", "II*\x00", 0}, {"tif", "MM\x00*", 0},
	{"riff", "RIFF", 0}, {"mp4", "ftyp", 4}, {"mp4", "moov", 4}, {"mp4", "mdat", 4}, {"mp4", "wide", 4}, {"mp4", "free", 4}, {"mp4", "skip", 4},
	{"mp3", "ID3", 0}, {"mp3", "\xff\xfb", 0}, {"mp3", "\xff\xf3", 0}, {"mp3", "\xff\xf2", 0}, {"aac", "\xff\xf1", 0}, {"aac", "\xff\xf9", 0},
	{"flac", "fLaC", 0}, {"ogg", "OggS", 0}, {"mkv", "\x1a\x45\xdf\xa3", 0}, {"7z", "7z\xbc\xaf\x27\x1c", 0}, {"rar", "Rar!\x1a\x07", 0},
	{"gz", "\x1f\x8b\x08", 0}, {"bz2", "BZh", 0}, {"xz", "\xfd7zXZ\x00", 0}, {"zst", "\x28\xb5\x2f\xfd", 0}, {"lz4", "\x04\x22\x4d\x18", 0},
	{"exe", "MZ", 0}, {"elf", "\x7fELF", 0}, {"sqlite", "SQLite format 3\x00", 0}, {"rtf", "{\\rtf", 0}, {"psd", "8BPS", 0}, {"bmp", "BM", 0},
	{"mpg", "\x00\x00\x01\xba", 0}, {"mpg", "\x00\x00\x01\xb3", 0}, {"wmv", "\x30\x26\xb2\x75\x8e\x66\xcf\x11", 0}, {"flv", "FLV\x01", 0},
	{"woff", "wOFF", 0}, {"woff", "wOF2", 0}, {"qcow", "QFI\xfb", 0}, {"vmdk", "KDMV", 0}, {"vmdk", "COWD", 0}, {"vhdx", "vhdxfile", 0}, {"vhd", "conectix", 0},
	{"raw", "FUJIFILM", 0}, {"raw", "IIRO", 0}, {"raw", "IIU\x00", 0}, {"dwg", "AC10", 0}, {"ps", "%!PS", 0}, {"tar", "ustar", 257}, {"iso", "CD001", 0x8001},
	{"pst", "!BDN", 0}, {"mdb", "\x00\x01\x00\x00Standard", 0}, {"kdbx", "\x03\xd9\xa2\x9a", 0}, {"heif", "\x00\x00\x00\x0cjP  ", 0}, {"djvu", "AT&TFORM", 0},
	// Encryption that people chose themselves says so.
	{"luks", "LUKS\xba\xbe", 0}, {"age", "age-encryption.org", 0}, {"pgp", "-----BEGIN PGP", 0}, {"tc", "gocryptfs", 0},
}

func sniff(head []byte) string {
	for _, m := range magics {
		if len(head) >= m.off+len(m.at0) && string(head[m.off:m.off+len(m.at0)]) == m.at0 {
			return m.kind
		}
	}
	return ""
}

// fixedKind are extensions whose content always starts with a known mark.
var fixedKind = map[string]bool{}

func init() {
	for _, e := range strings.Fields(`pdf docx docm xlsx xlsm pptx pptm odt ods odp doc xls ppt zip jar epub jpg jpeg png gif tif tiff psd heic heif webp
mp4 m4v m4a mov mkv webm avi wmv wav flac ogg 7z rar gz xz bz2 zst exe dll msi sqlite rtf dwg vhdx vmdk qcow2 cr2 nef arw dng pst`) {
		fixedKind["."+e] = true
	}
}

// noisy tells whether bytes look random, as encrypted and tightly compressed
// data does. A short text of random bytes misses some values, which lowers
// its entropy in a known way.
func noisy(b []byte) bool {
	if len(b) < 512 {
		return false
	}
	var c [256]int
	for _, x := range b {
		c[x]++
	}
	h, n := 0.0, float64(len(b))
	for _, k := range c {
		if k > 0 {
			p := float64(k) / n
			h -= p * math.Log2(p)
		}
	}
	return h > 8-255/(2*n*math.Ln2)-0.012-60/n
}

// fingerprint reads a file. Its times do not change by that.
func fingerprint(f *os.File) (fprint, error) {
	i, err := f.Stat()
	if err != nil {
		return fprint{}, err
	}
	p := fprint{Size: i.Size(), Mtime: i.ModTime().UnixNano()}
	at := func(off int64, n int) ([]byte, error) {
		b := make([]byte, n)
		k, err := f.ReadAt(b, off)
		if err == io.EOF {
			err = nil
		}
		return b[:k], err
	}
	sum := sha256.New()
	n := 1
	if p.Size > fpPart {
		n = min(fpParts, int((p.Size+fpPart-1)/fpPart))
	}
	noise, parts := 0, 0
	var head, tail []byte
	for k := range n {
		off := int64(0)
		if k > 0 {
			off = (p.Size - fpPart) * int64(k) / int64(n-1)
		}
		b, err := at(off, int(min(p.Size, fpPart)))
		if err != nil {
			return p, err
		}
		if k == 0 {
			head = b
		}
		tail = b
		// In small steps, since some encrypt only every other block.
		for c := range slices.Chunk(b, 4096) {
			if len(c) >= 512 {
				parts++
				if noisy(c) {
					noise++
				}
			}
		}
		if p.Size > fpWhole {
			sum.Write(b)
		}
	}
	if p.Size <= fpWhole {
		if _, err := io.Copy(sum, io.NewSectionReader(f, 0, p.Size)); err != nil {
			return p, err
		}
	}
	p.Sum, p.Noise = hex.EncodeToString(sum.Sum(nil)), noise*100/max(parts, 1)
	p.Kind = sniff(head)
	switch p.Kind {
	case "zip":
		p.Whole = bytes.Contains(tail, []byte("PK\x05\x06"))
	case "pdf":
		p.Whole = bytes.Contains(tail, []byte("%%EOF"))
	case "png":
		p.Whole = bytes.Contains(tail, []byte("IEND"))
	case "":
		// Noise from the first byte on, as opposed to a file with a header
		// that is not in the list.
		if !noisy(head) && len(head) >= 512 {
			p.Kind = "plain"
		}
	}
	return p, nil
}

// encrypted compares what a file was with what it is. old is nil when the
// file is new here.
func encrypted(name string, old *fprint, p fprint) bool {
	if old != nil && old.Sum == p.Sum || p.Size < 512 {
		return false
	}
	if p.Kind == "" && p.Noise >= 50 { // noise from the start
		return fixedKind[strings.ToLower(path.Ext(name))] || old != nil && old.Size >= 512 && (old.Kind != "" || old.Noise < 50)
	}
	if old == nil {
		return false
	}
	// Some keep the beginning, or encrypt only every other block.
	if old.Kind == p.Kind && old.Whole && !p.Whole && p.Noise >= 50 && p.Size >= old.Size*9/10 {
		return true
	}
	return p.Kind == "plain" && old.Kind == p.Kind && old.Noise <= 10 && p.Noise >= 40 && p.Size > 4*fpPart
}

func readPrint(f *os.File) *fprint {
	b := make([]byte, 256)
	n, err := unix.Fgetxattr(int(f.Fd()), fpAttr, b)
	if err != nil {
		return nil
	}
	if p, ok := parsePrint(string(b[:n])); ok {
		return &p
	}
	return nil
}

// former finds the fingerprint of a file that was replaced: many programs
// write a new file and give it the old name. The snapshots still have the old.
func former(p string) *fprint {
	s := view()
	for i := range s.Shares {
		h := &s.Shares[i]
		rel, ok := strings.CutPrefix(p, h.path()+"/")
		if !ok {
			continue
		}
		w := wshare{Snaps: snapBase(&s, &User{Admin: true}, h)}
		for k, n := range w.snaps() {
			if k == 5 {
				break
			}
			f, err := os.OpenFile(w.Snaps+"/"+n+"/"+rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
			if err != nil {
				continue
			}
			o := readPrint(f)
			f.Close()
			if o != nil {
				return o
			}
		}
	}
	return nil
}

// inspect brings the fingerprint of a file up to date. It reports true when
// the file was encrypted. The good fingerprint then stays, next to a note
// that makes sure the file is counted once.
func inspect(p string, hash bool) (bool, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOATIME, 0)
	if err != nil {
		return false, err
	}
	defer f.Close()
	i, err := f.Stat()
	if err != nil || !i.Mode().IsRegular() {
		return false, err
	}
	fd, state := int(f.Fd()), fmt.Sprint(i.Size(), " ", i.ModTime().UnixNano())
	b := make([]byte, 64)
	if n, err := unix.Fgetxattr(fd, badAttr, b); err == nil && string(b[:n]) == state {
		return false, nil
	}
	own := readPrint(f)
	if own != nil && !hash && own.Size == i.Size() && own.Mtime == i.ModTime().UnixNano() {
		return false, nil
	}
	now, err := fingerprint(f)
	if err != nil {
		return false, err
	}
	if j, err := f.Stat(); err != nil || j.ModTime() != i.ModTime() || j.Size() != i.Size() {
		return false, err // still being written; another event follows
	}
	if own != nil && *own == now {
		return false, nil
	}
	old := own
	if old == nil && now.Noise >= 40 {
		old = former(p)
	}
	if encrypted(p, old, now) {
		unix.Fsetxattr(fd, badAttr, []byte(state), 0)
		return true, nil
	}
	unix.Fsetxattr(fd, fpAttr, []byte(now.String()), 0)
	return false, nil
}

// ---- who did it ----

// writer is who to stop: "user", "app" (a container) or "nfs".
type writer struct{ kind, name string }

// smbPeople remembers who a Samba process serves, by process and share. The
// audit log tells it at the start of a connection; the list of connections
// helps for those that are older than nasd.
var smbPeople = struct {
	sync.Mutex
	m map[string]smbUser
}{m: map[string]smbUser{}}

type smbUser struct {
	name string
	at   time.Time
}

func smbJoined(pid int, share, user string) {
	smbPeople.Lock()
	defer smbPeople.Unlock()
	for k, u := range smbPeople.m {
		p, _, _ := strings.Cut(k, " ")
		if time.Since(u.at) > 5*time.Minute && !exists("/proc/"+p) {
			delete(smbPeople.m, k)
		}
	}
	smbPeople.m[fmt.Sprint(pid, " ", share)] = smbUser{user, time.Now()}
}

func smbPerson(pid int, share string) string {
	for range 6 {
		smbPeople.Lock()
		u, ok := smbPeople.m[fmt.Sprint(pid, " ", share)]
		smbPeople.Unlock()
		if ok {
			return u.name
		}
		if exists(fmt.Sprintf("/proc/%d", pid)) {
			out, _ := run("smbstatus", "-b")
			for _, l := range strings.Split(out, "\n") {
				if f := strings.Fields(l); len(f) > 2 && f[0] == strconv.Itoa(pid) {
					return f[1]
				}
			}
		}
		time.Sleep(500 * time.Millisecond) // the log may be a moment behind
	}
	return ""
}

var reDocker = regexp.MustCompile(`docker[-/]([0-9a-f]{64})`)

// writerOf must be asked while the process still runs.
func writerOf(pid int, share string) writer {
	dir := fmt.Sprintf("/proc/%d", pid)
	comm := sysStr(dir + "/comm")
	if strings.HasPrefix(comm, "smbd") {
		return writer{"smb", strconv.Itoa(pid)}
	}
	if strings.HasPrefix(comm, "nfsd") {
		return writer{"nfs", share}
	}
	if m := reDocker.FindStringSubmatch(sysStr(dir + "/cgroup")); m != nil {
		return writer{"app", m[1]}
	}
	for _, l := range strings.Split(sysStr(dir+"/status"), "\n") {
		if r, ok := strings.CutPrefix(l, "Uid:"); ok {
			if f := strings.Fields(r); len(f) > 1 && f[1] != "0" {
				if a, err := user.LookupId(f[1]); err == nil {
					if s := view(); s.user(a.Username) != nil {
						return writer{"user", a.Username}
					}
				}
			}
		}
	}
	return writer{"other", share}
}

// ---- watching ----

// touched keeps the kernel's handle of a file, not its name: the name often
// changes right after the writing.
type touched struct {
	file  unix.FileHandle
	share string
	who   writer
	at    time.Time
}

func (t touched) path() string {
	s := view()
	h := s.share(t.share)
	if h == nil || shareLocked(*h) {
		return ""
	}
	d, err := os.Open(h.path())
	if err != nil {
		return ""
	}
	defer d.Close()
	p, err := pathInShare(t.file, int(d.Fd()))
	if rel, ok := strings.CutPrefix(p, h.path()+"/"); err != nil || !ok || skipContent(rel) {
		return ""
	}
	return p
}

type alarm struct {
	at    []time.Time
	files []string
}

var noise = struct {
	sync.Mutex
	m map[writer]*alarm
}{m: map[writer]*alarm{}}

// count adds an encrypted file and returns all of them once there are enough.
func countNoise(w writer, p string, now time.Time, window time.Duration) []string {
	noise.Lock()
	defer noise.Unlock()
	a := noise.m[w]
	if a == nil {
		a = &alarm{}
		noise.m[w] = a
	}
	for len(a.at) > 0 && now.Sub(a.at[0]) > window {
		a.at, a.files = a.at[1:], a.files[1:]
	}
	if slices.Contains(a.files, p) {
		return nil
	}
	a.at, a.files = append(a.at, now), append(a.files, p)
	if len(a.files) < noiseLimit {
		return nil
	}
	delete(noise.m, w)
	return a.files
}

func contentLoop() {
	queue := make(chan touched, 20000)
	for range 2 {
		go func() {
			for t := range queue {
				time.Sleep(time.Second - time.Since(t.at))
				p := t.path()
				if p == "" {
					continue
				}
				bad, _ := inspect(p, true)
				if !bad {
					continue
				}
				if t.who.kind == "smb" {
					n, _ := strconv.Atoi(t.who.name)
					if u := smbPerson(n, t.share); u != "" {
						t.who = writer{"user", u}
					} else {
						t.who = writer{"other", t.share}
					}
				}
				if l := countNoise(t.who, p, time.Now(), noiseWindow); l != nil {
					contentAlarm(t.who, t.share, l)
				}
			}
		}()
	}
	go passLoop()
	for ; ; time.Sleep(10 * time.Second) {
		if err := watchContent(queue); err != nil {
			alert("content", err.Error(), "warn", "檔案內容的勒索偵測沒有運作："+err.Error())
		}
	}
}

// heldDir is a shared folder that the watch keeps open. A folder that is being
// locked has to be let go, or it cannot be unmounted.
type heldDir struct {
	sync.Mutex
	f *os.File
}

var heldDirs sync.Map

func (d *heldDir) close() {
	d.Lock()
	if d.f != nil {
		d.f.Close()
		d.f = nil
	}
	d.Unlock()
}

func (d *heldDir) pathOf(file unix.FileHandle) (string, error) {
	d.Lock()
	defer d.Unlock()
	if d.f == nil {
		return "", os.ErrClosed
	}
	return pathInShare(file, int(d.f.Fd()))
}

func letGo(share string) {
	if d, ok := heldDirs.Load(share); ok {
		d.(*heldDir).close()
	}
}

func watchContent(queue chan<- touched) error {
	fd, err := unix.FanotifyInit(unix.FAN_CLASS_NOTIF|unix.FAN_CLOEXEC|unix.FAN_NONBLOCK|unix.FAN_UNLIMITED_QUEUE, unix.O_RDONLY|unix.O_LARGEFILE|unix.O_CLOEXEC|unix.O_NOATIME)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	alert("content", "", "", "")
	me, buf := int32(os.Getpid()), make([]byte, 64<<10)
	type root struct {
		share, path string
		dev         uint64
		d           *heldDir
	}
	var roots []root
	forget := func() {
		for _, r := range roots {
			r.d.close()
		}
		roots = nil
	}
	defer forget()
	last := map[string]time.Time{}
	var marked time.Time
	for {
		if time.Since(marked) > 15*time.Second {
			marked = time.Now()
			s := view()
			forget()
			for _, h := range s.Shares {
				if shareLocked(h) {
					continue
				}
				if err := unix.FanotifyMark(fd, unix.FAN_MARK_ADD|unix.FAN_MARK_FILESYSTEM, unix.FAN_CLOSE_WRITE, -1, h.path()); err != nil {
					return fmt.Errorf("%s：%w", h.Name, err)
				}
				f, err := os.Open(h.path())
				if err != nil {
					return err
				}
				d := &heldDir{f: f}
				heldDirs.Store(h.Name, d)
				roots = append(roots, root{h.Name, h.path() + "/", deviceOf(h.path()), d})
			}
			for p, t := range last {
				if time.Since(t) > time.Minute {
					delete(last, p)
				}
			}
		}
		if _, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 5000); err != nil && err != unix.EINTR {
			return err
		}
		n, err := unix.Read(fd, buf)
		if err == unix.EAGAIN || err == unix.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		for b := buf[:n]; len(b) >= int(unsafe.Sizeof(unix.FanotifyEventMetadata{})); {
			e := (*unix.FanotifyEventMetadata)(unsafe.Pointer(&b[0]))
			if e.Event_len < uint32(e.Metadata_len) || int(e.Event_len) > len(b) {
				return errors.New("無法辨認的通知")
			}
			b = b[e.Event_len:]
			if e.Fd < 0 {
				continue
			}
			p, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", e.Fd))
			var y syscall.Stat_t
			if err != nil || e.Pid == me || syscall.Fstat(int(e.Fd), &y) != nil {
				unix.Close(int(e.Fd))
				continue
			}
			file, _, err := unix.NameToHandleAt(int(e.Fd), "", unix.AT_EMPTY_PATH)
			unix.Close(int(e.Fd))
			if err != nil {
				continue
			}
			for _, r := range roots {
				if !strings.HasPrefix(p, r.path) {
					if y.Dev != r.dev {
						continue
					}
					// A container sees the share under another name.
					if p, err = r.d.pathOf(file); err != nil || !strings.HasPrefix(p, r.path) {
						continue
					}
				}
				if d, _, _ := strings.Cut(p[len(r.path):], "/"); d == ".zfs" || d == metaDir || d == fnDir {
					break
				}
				versionTouch(r.share)
				if view().Guard.Off {
					break
				}
				select {
				case queue <- touched{file, r.share, writerOf(int(e.Pid), r.share), time.Now()}:
				default: // the daily pass looks at it
				}
				break
			}
		}
	}
}

func skipContent(rel string) bool {
	d, _, _ := strings.Cut(rel, "/")
	return d == ".zfs" || d == metaDir || d == fnDir || d == "#recycle" || d == ".snapshots" || strings.HasPrefix(path.Base(rel), ".~upload-") || strings.HasSuffix(rel, " (deleted)")
}

// ---- the daily pass ----

func passFile() string { return filepath.Join(stateDir, "content.last") }

var (
	passBusy sync.Mutex
	passAsk  = make(chan bool, 1)
)

func passLoop() {
	time.Sleep(10 * time.Minute)
	for {
		b, _ := os.ReadFile(passFile())
		last, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
		now := time.Now()
		hash := false
		if last == 0 || now.Unix()-last > 86400*3/2 || now.Hour() == 2 && now.Unix()-last > 86400/2 {
			hash = now.Weekday() == time.Sunday && last != 0
		} else {
			select {
			case hash = <-passAsk:
			case <-time.After(10 * time.Minute):
				continue
			}
		}
		if !view().Guard.Off {
			contentPass(hash)
		}
		writeFile(passFile(), strconv.FormatInt(time.Now().Unix(), 10), 0o600)
	}
}

// contentPass looks at every file whose size or time changed, and with hash
// at the content of all. It only uses the disks while nobody else does.
func contentPass(hash bool) {
	passBusy.Lock()
	defer passBusy.Unlock()
	runtime.LockOSThread() // not unlocked: the thread ends with its low priority
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		unix.Syscall(unix.SYS_IOPRIO_SET, 1, 0, 3<<13)
		for _, h := range view().Shares {
			if shareLocked(h) {
				continue
			}
			var bad, away []string
			for _, c := range view().cloudsIn(h.Name) {
				away = append(away, h.path()+"/"+c.Name) // reading it would fetch the whole bucket
			}
			filepath.WalkDir(h.path(), func(p string, d fs.DirEntry, err error) error {
				if slices.Contains(away, p) {
					return fs.SkipDir
				}
				if err != nil || p == h.path() {
					return nil
				}
				if shareLocked(h) {
					return fs.SkipAll
				}
				if skipContent(p[len(h.path())+1:]) {
					if d.IsDir() {
						return fs.SkipDir
					}
					return nil
				}
				if !d.Type().IsRegular() {
					return nil
				}
				t := time.Now()
				if b, _ := inspect(p, hash); b {
					bad = append(bad, p)
				}
				time.Sleep(time.Since(t))
				return nil
			})
			if len(bad) >= noiseLimit {
				contentAlarm(writer{"other", h.Name}, h.Name, bad)
			}
		}
	}()
	runtime.UnlockOSThread()
	<-done
}

// ---- alarm ----

func alarmFile(key string) string {
	return filepath.Join(stateDir, "encrypted-"+hex.EncodeToString([]byte(key))+".txt")
}

// contentAlarm stops the writer as far as it can be stopped, and keeps all
// snapshots in any case.
func contentAlarm(w writer, share string, files []string) {
	key := "@" + share
	if w.kind == "user" {
		key = w.name
	}
	if view().Guard.Blocked[key] != 0 {
		return
	}
	writeFile(alarmFile(key), strings.Join(files, "\n")+"\n", 0o600)
	what := fmt.Sprintf("在短時間內有至少 %d 個檔案的內容變成無法辨認的亂碼，檔名沒有改變", len(files))
	if w.kind == "user" {
		guardBlock(w.name, what)
		return
	}
	update(func(s *State) error {
		if s.Guard.Blocked == nil {
			s.Guard.Blocked = map[string]int64{}
		}
		s.Guard.Blocked[key] = time.Now().Unix()
		return nil
	})
	did := "找不到是誰寫入的，所以沒有切斷任何人"
	switch w.kind {
	case "app":
		name, _ := run("docker", "inspect", "-f", "{{.Name}}", w.name)
		name = strings.TrimPrefix(strings.TrimSpace(name), "/")
		did = "寫入的是容器 " + name + "，已暫停它"
		if _, err := run("docker", "pause", w.name); err != nil {
			did = "寫入的是容器 " + name + "，但無法暫停它，請立刻處理"
		}
	case "nfs":
		did = "寫入的是 NFS 用戶端，NAS 無法得知是哪一台，請立刻檢查"
	}
	takeSnapFor(share, false, guardSnap)
	event("error", "疑似勒索軟體：「"+share+"」"+what+"。"+did+"。已建立受保護的快照，並停止清除舊快照")
}
