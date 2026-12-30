package main

import (
	"encoding/binary"
	"os"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The windows are the task dialogs of Windows itself. They need version 6 of
// comctl32, which the manifest from winres asks for.

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	comctl32 = windows.NewLazyDLL("comctl32.dll") // the manifest chooses the right one; NewLazySystemDLL would get the old one
	comdlg32 = windows.NewLazySystemDLL("comdlg32.dll")
)

const (
	iconNone  = 0
	iconWarn  = 0xffff
	iconError = 0xfffe
	iconInfo  = 0xfffd

	closeID = 2 // IDCANCEL, also Esc and the X
	yesID   = 6
)

type button struct {
	id    int
	label string // with a line feed: the second line explains
	admin bool   // Windows will ask, so it gets the shield
}

type dialog struct {
	head, text, foot string
	icon             uintptr
	links            bool // big buttons with an explanation
	buttons          []button
	def              int
	busy             bool               // a moving bar, nothing to press
	tick             func(hwnd uintptr) // five times a second
	press            func(hwnd uintptr, id int) (stay bool)
	seen             bool
}

var (
	shown      *dialog // one at a time
	dialogProc = windows.NewCallback(func(hwnd, msg, wp, _, _ uintptr) uintptr {
		d := shown
		if d == nil {
			return 0
		}
		switch uint32(msg) {
		case 0: // TDN_CREATED
			for _, b := range d.buttons {
				if b.admin {
					send(hwnd, 0x400+115, uintptr(b.id), 1) // TDM_SET_BUTTON_ELEVATION_REQUIRED_STATE
				}
			}
			if d.busy {
				send(hwnd, 0x400+107, 1, 0) // TDM_SET_PROGRESS_BAR_MARQUEE
				enable(hwnd, d.buttons[0].id, false)
			}
		case 2: // TDN_BUTTON_CLICKED
			if d.press != nil && d.press(hwnd, int(int32(wp))) {
				return 1 // S_FALSE: the window stays
			}
		case 4: // TDN_TIMER
			if !d.seen {
				// The program is started hidden, for its console, and Windows
				// takes that for the first window too.
				d.seen = true
				user32.NewProc("ShowWindow").Call(hwnd, 5)
				user32.NewProc("ShowWindow").Call(hwnd, 5)
				user32.NewProc("SetForegroundWindow").Call(hwnd)
			}
			if d.tick != nil {
				d.tick(hwnd)
			}
		}
		return 0
	})
)

func send(hwnd uintptr, msg uint32, wp, lp uintptr) {
	user32.NewProc("SendMessageW").Call(hwnd, uintptr(msg), wp, lp)
}

func enable(hwnd uintptr, id int, on bool) {
	v := uintptr(0)
	if on {
		v = 1
	}
	send(hwnd, 0x400+111, uintptr(id), v) // TDM_ENABLE_BUTTON
}

func wide(s string) *uint16 {
	p, _ := windows.UTF16PtrFromString(strings.ReplaceAll(s, "\x00", " "))
	return p
}

// setText changes a part of an open window: 0 the text, 2 the foot, 3 the head.
func setText(hwnd uintptr, part uintptr, s string) {
	p := wide(s)
	send(hwnd, 0x400+108, part, uintptr(unsafe.Pointer(p))) // TDM_SET_ELEMENT_TEXT
	runtime.KeepAlive(p)
}

// show waits for the answer. 0: there are no such windows on this Windows.
func (d *dialog) show() int {
	f := comctl32.NewProc("TaskDialogIndirect")
	if f.Find() != nil {
		return 0
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	// The structures have no gaps between their fields, so they are written by hand.
	var pin runtime.Pinner
	defer pin.Unpin()
	le := binary.LittleEndian
	str := func(s string) uint64 {
		if s == "" {
			return 0
		}
		p := wide(s)
		pin.Pin(p)
		return uint64(uintptr(unsafe.Pointer(p)))
	}
	bs := make([]byte, 12*len(d.buttons)+1)
	for i, b := range d.buttons {
		le.PutUint32(bs[12*i:], uint32(b.id))
		le.PutUint64(bs[12*i+4:], str(b.label))
	}
	pin.Pin(&bs[0])
	flags := uint32(0x800) // TDF_CALLBACK_TIMER
	if d.busy {
		flags |= 0x400 // TDF_SHOW_MARQUEE_PROGRESS_BAR
	} else {
		flags |= 0x8 // TDF_ALLOW_DIALOG_CANCELLATION
	}
	if d.links {
		flags |= 0x10 // TDF_USE_COMMAND_LINKS
	}
	c := make([]byte, 160)
	le.PutUint32(c[0:], uint32(len(c)))
	le.PutUint32(c[20:], flags)
	if d.links {
		le.PutUint32(c[24:], 8) // TDCBF_CANCEL_BUTTON
	}
	le.PutUint64(c[28:], str(appName))
	le.PutUint64(c[36:], uint64(d.icon))
	le.PutUint64(c[44:], str(d.head))
	le.PutUint64(c[52:], str(d.text))
	le.PutUint32(c[60:], uint32(len(d.buttons)))
	le.PutUint64(c[64:], uint64(uintptr(unsafe.Pointer(&bs[0]))))
	le.PutUint32(c[72:], uint32(d.def))
	le.PutUint64(c[132:], str(d.foot))
	le.PutUint64(c[140:], uint64(dialogProc))
	le.PutUint32(c[156:], 300)
	pin.Pin(&c[0])
	shown = d
	defer func() { shown = nil }()
	var id int32
	pin.Pin(&id)
	if r, _, _ := f.Call(uintptr(unsafe.Pointer(&c[0])), uintptr(unsafe.Pointer(&id)), 0, 0); r != 0 {
		return 0
	}
	return int(id)
}

// tell shows something that only has to be read.
func tell(icon uintptr, head, text string) {
	d := dialog{head: head, text: text, icon: icon, buttons: []button{{id: closeID, label: "關閉"}}}
	if d.show() == 0 {
		box(head + "\n\n" + text)
	}
}

func box(text string) {
	windows.MessageBox(0, wide(text), wide(appName), windows.MB_SETFOREGROUND|windows.MB_TOPMOST)
}

// during shows that something is going on until work is done.
func during(head, text string, work func()) {
	done := make(chan struct{})
	go func() { defer close(done); work() }()
	over := func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	const id = 100
	d := dialog{head: head, text: text, busy: true, buttons: []button{{id: id, label: "請稍候"}}}
	d.tick = func(hwnd uintptr) {
		if over() {
			enable(hwnd, id, true)
			send(hwnd, 0x400+102, id, 0) // TDM_CLICK_BUTTON
		}
	}
	d.press = func(uintptr, int) bool { return !over() }
	d.show()
	<-done
}

// copyText puts a text on the clipboard.
func copyText(hwnd uintptr, s string) bool {
	u, err := windows.UTF16FromString(s)
	if err != nil {
		return false
	}
	if r, _, _ := user32.NewProc("OpenClipboard").Call(hwnd); r == 0 {
		return false
	}
	defer user32.NewProc("CloseClipboard").Call()
	user32.NewProc("EmptyClipboard").Call()
	h, _, _ := kernel32.NewProc("GlobalAlloc").Call(2, uintptr(len(u)*2)) // GMEM_MOVEABLE
	if h == 0 {
		return false
	}
	p, _, _ := kernel32.NewProc("GlobalLock").Call(h)
	if p == 0 {
		return false
	}
	kernel32.NewProc("RtlMoveMemory").Call(p, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)*2))
	kernel32.NewProc("GlobalUnlock").Call(h)
	r, _, _ := user32.NewProc("SetClipboardData").Call(13, h) // CF_UNICODETEXT; Windows owns the memory now
	return r != 0
}

// saveText asks for a place. "": the person changed their mind.
func saveText(hwnd uintptr, name, s string) (string, error) {
	type openFile struct { // OPENFILENAMEW
		size              uint32
		owner, inst       uintptr
		filter, custom    *uint16
		maxCustom, index  uint32
		file              *uint16
		maxFile           uint32
		title             *uint16
		maxTitle          uint32
		dir, caption      *uint16
		flags             uint32
		offset, extension uint16
		defExt            *uint16
		data, hook        uintptr
		template          *uint16
		reserved          uintptr
		reserved2, flags2 uint32
	}
	b := make([]uint16, 1024)
	u, _ := windows.UTF16FromString(name)
	copy(b, u)
	filter := append(append(windows.StringToUTF16("文字檔 (*.txt)"), windows.StringToUTF16("*.txt")...), 0)
	o := openFile{owner: hwnd, filter: &filter[0], file: &b[0], maxFile: uint32(len(b)), defExt: wide("txt"), flags: 0x2 | 0x800 | 0x8} // ask before overwriting, the folder has to be there, keep the working directory
	o.size = uint32(unsafe.Sizeof(o))
	if r, _, _ := comdlg32.NewProc("GetSaveFileNameW").Call(uintptr(unsafe.Pointer(&o))); r == 0 {
		return "", nil
	}
	f := windows.UTF16ToString(b)
	return f, os.WriteFile(f, []byte("\ufeff"+strings.ReplaceAll(s, "\n", "\r\n")), 0o644)
}
