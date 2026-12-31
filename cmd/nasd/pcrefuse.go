package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"nasos/internal/link"
)

/*
Keys that no longer work

A computer keeps calling with its old key after it was deleted here, or after
a new program was made for it. That says nothing about the other computers
behind the same address, so:

  - The right key always works, whatever else comes from that address. A key
    has 200 random bits; nobody finds one by trying.
  - The same wrong key over and over is a forgotten program, not an attack. It
    is refused each time, and the person is told once what to do.
  - Many different wrong keys from one address are somebody trying. Then all
    wrong keys from there get "try later" for a while.

What the other side says about itself is unproved. Only a key that once worked
shows which computer it is.
*/

const (
	refusedKeys  = 30 // different wrong keys of one address in refusedIn
	refusedIn    = 10 * time.Minute
	refusedFor   = 30 * time.Minute
	refusedAfter = 10 * time.Minute    // somebody may be installing the new program right now
	refusedShow  = 2 * time.Hour       // on the page; an agent tries at least every 30 minutes
	refusedKeep  = 30 * 24 * time.Hour // without a call, then it may be told again
	refusedMax   = 200                 // entries that nobody has proved
	refusedTold  = 5                   // messages about those in a day
)

// GonePC is a computer that was deleted here. Its keys tell which one it was
// when its program still calls.
type GonePC struct {
	ID   string    `json:"id"`
	Name string    `json:"name"`
	Keys []string  `json:"keys"` // hashes
	At   time.Time `json:"at"`
}

// lastOf keeps the newest n.
func lastOf[T any](l []T, n int) []T { return l[max(0, len(l)-n):] }

// forgetPC takes a computer off the list and remembers its keys.
func (s *State) forgetPC(id string) {
	h := s.pc(id)
	if h == nil {
		return
	}
	if h.Site == nil {
		s.GonePCs = lastOf(append(s.GonePCs, GonePC{h.ID, h.Name, append(slices.Clone(h.Old), h.Token), time.Now()}), 100)
	}
	s.PCs = slices.DeleteFunc(s.PCs, func(o PC) bool { return o.ID == id })
}

// badKey is a key that does not work, and who uses it.
type badKey struct {
	// Why: "old" a newer program was made, "gone" the computer was deleted,
	// "wrong" the computer is here but never had this key, "hook" the address
	// that starts a backup, "unknown" anything else.
	Why   string    `json:"why"`
	PC    string    `json:"pc"`    // id, if it is still here
	Name  string    `json:"name"`  // as the NAS knows it
	Claim string    `json:"claim"` // its name, as the other side says, unproved
	LAN   string    `json:"lan"`   // same, its address at home
	IP    string    `json:"ip"`
	First time.Time `json:"first"`
	Last  time.Time `json:"last"`
	N     int       `json:"n"`
	Told  time.Time `json:"told"`
	Said  said      `json:"said"` // unproved
	Used  string    `json:"used"` // print of the key it uses
	Want  string    `json:"want"` // print of the good one
}

// proved: the key was once good.
func (x *badKey) proved() bool { return x.Why == "old" || x.Why == "gone" }

type refusedAddr struct {
	at    []time.Time // when each different key came
	until time.Time
}

var refused = struct {
	sync.Mutex
	loaded bool
	saved  time.Time
	told   []time.Time        // messages about keys that nobody has proved
	m      map[string]*badKey // by the hash of name and key
	addrs  map[string]*refusedAddr
}{m: map[string]*badKey{}, addrs: map[string]*refusedAddr{}}

func refusedFile() string { return filepath.Join(stateDir, "backup-refused.json") }

// The caller holds the lock for these two.
func refusedLoad() {
	if refused.loaded {
		return
	}
	refused.loaded = true
	if b, err := os.ReadFile(refusedFile()); err == nil {
		m := map[string]*badKey{}
		if json.Unmarshal(b, &m) == nil {
			for k, x := range m {
				if x != nil {
					refused.m[k] = x
				}
			}
		}
	}
}

func refusedSave(now time.Time) {
	refused.saved = now
	b, _ := json.Marshal(refused.m)
	if err := writeFile(refusedFile(), string(b), 0o600); err != nil {
		fmt.Println("backup-refused.json:", err)
	}
}

// claimName is a computer's own name for itself, or "" if it does not look
// like one. It ends up in messages, so it must not hold a link or a sentence.
func claimName(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), ".")
	if len([]rune(s)) > 40 || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_' }) {
		return ""
	}
	return s
}

// claimIP is the address a computer says it has at home, or "".
func claimIP(s string) string {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return ""
	}
	return a.Unmap().WithZone("").String()
}

// knownPC looks a computer up without copying all the settings, because
// anybody can call. What it returns is only for reading.
func knownPC(id string) (h *PC, gone *GonePC) {
	stMu.RLock()
	defer stMu.RUnlock()
	if x := st.pc(id); x != nil {
		c := *x
		return &c, nil
	}
	for i := range st.GonePCs {
		if st.GonePCs[i].ID == id {
			c := st.GonePCs[i]
			return nil, &c
		}
	}
	return nil, nil
}

// refuseKey counts a wrong key. wait > 0: the address tried too many, and has to
// wait that long. why is one of badKey.Why.
func refuseKey(ip, id, key string, says link.Report, hook bool, now time.Time) (why string, wait time.Duration) {
	h, gone := knownPC(id)
	n := badKey{Why: "unknown", Claim: claimName(says.Name), LAN: claimIP(says.IP), IP: ip, First: now, Said: saidOf(says), Used: link.KeyPrint(key)}
	switch hash := tokenHash(key); {
	case h != nil && hook:
		n.Why, n.PC, n.Name = "hook", h.ID, h.Name
	case h != nil && h.Site == nil:
		n.Why, n.PC, n.Name = "wrong", h.ID, h.Name
		if slices.Contains(h.Old, hash) {
			n.Why = "old"
		}
	case gone != nil && !hook && slices.Contains(gone.Keys, hash):
		n.Why, n.Name = "gone", gone.Name
	}

	var msgs []string
	defer func() {
		for _, m := range msgs {
			event("warn", m)
		}
	}()
	refused.Lock()
	defer refused.Unlock()
	refusedLoad()
	k := tokenHash(fmt.Sprint(hook, "\x00", id, "\x00", key))
	x := refused.m[k]
	if x != nil && (x.Why != n.Why || now.Sub(x.Last) > refusedKeep) {
		x = nil // it is something else now
	} else if x == nil && !n.proved() {
		// A key that was not seen before.
		if wait, hit := refusedTry(ip, now); wait > 0 {
			if hit {
				msgs = append(msgs, fmt.Sprintf("%s 在 %d 分鐘內用了 %d 組不同的錯誤備份金鑰，可能有人在猜，已暫停接受它的錯誤金鑰 %d 分鐘。已經設定好的電腦照常備份。", ip, int(refusedIn.Minutes()), refusedKeys, int(refusedFor.Minutes())))
			}
			return n.Why, wait
		}
	}
	fresh := x == nil
	if fresh {
		refusedTrim(now)
		x = &n
		refused.m[k] = x
	}
	x.PC, x.Name, x.IP, x.Claim, x.LAN, x.Last = n.PC, n.Name, ip, cmp.Or(n.Claim, x.Claim), cmp.Or(n.LAN, x.LAN), now
	if x.Used = n.Used; says.Version != "" { // a test of the agent says nothing about itself
		x.Said = n.Said
	}
	x.N++
	tell := x.Told.IsZero() && x.N >= 3 && now.Sub(x.First) >= refusedAfter
	if tell && !x.proved() {
		// Counted apart from the entries, which make room for each other.
		refused.told = slices.DeleteFunc(refused.told, func(t time.Time) bool { return now.Sub(t) > 24*time.Hour })
		if tell = len(refused.told) < refusedTold; tell {
			refused.told = append(refused.told, now)
		}
	}
	if tell {
		x.Told = now
		msgs = append(msgs, x.message())
	}
	// Strangers can't keep the disk busy.
	if tell || fresh && (x.proved() || now.Sub(refused.saved) > time.Minute) || now.Sub(refused.saved) > time.Hour {
		refusedSave(now)
	}
	return x.Why, 0
}

// refusedTry counts a different wrong key of an address; hit is true for the
// one that is too many. The caller holds the lock.
func refusedTry(ip string, now time.Time) (wait time.Duration, hit bool) {
	for k, a := range refused.addrs {
		if now.After(a.until) && now.Sub(a.at[len(a.at)-1]) > refusedIn {
			delete(refused.addrs, k)
		}
	}
	a := refused.addrs[ip]
	if a == nil {
		if len(refused.addrs) > 20000 {
			clear(refused.addrs)
		}
		a = &refusedAddr{}
		refused.addrs[ip] = a
	}
	if now.Before(a.until) {
		return a.until.Sub(now), false
	}
	a.at = append(slices.DeleteFunc(a.at, func(t time.Time) bool { return now.Sub(t) > refusedIn }), now)
	if len(a.at) < refusedKeys {
		return 0, false
	}
	a.until = now.Add(refusedFor)
	return refusedFor, true
}

// refusedTrim makes room for one more. The caller holds the lock.
func refusedTrim(now time.Time) {
	n, oldest := 0, ""
	for k, x := range refused.m {
		if now.Sub(x.Last) > refusedKeep {
			delete(refused.m, k)
		} else if !x.proved() {
			if n++; oldest == "" || x.Last.Before(refused.m[oldest].Last) {
				oldest = k
			}
		}
	}
	if n >= refusedMax {
		delete(refused.m, oldest)
	}
}

// message says which computer it is, why, and what to do.
func (x *badKey) message() string {
	from := "來自 " + x.IP
	if x.LAN != "" && x.LAN != x.IP {
		from = "內網 IP " + x.LAN + "，" + from
	}
	if x.Claim != "" {
		from = "自稱「" + x.Claim + "」，" + from
	}
	if x.Said.System != "" {
		from += "，" + x.Said.System
	}
	if x.Said.Version != "" {
		from += "，備份程式 " + x.Said.Version
	}
	const again = "要繼續備份，請在「其他電腦」按它的「更多」，選「重新安裝備份程式」，再到那台電腦安裝新的。"
	switch x.Why {
	case "old":
		return "電腦「" + x.Name + "」上的備份程式還在用舊金鑰，連不上 NAS（" + from + "）。原因是重新產生過安裝程式，但那台電腦還沒裝新的。" + again
	case "gone":
		return "電腦「" + x.Name + "」已經從 NAS 刪除，但它的備份程式還在連線（" + from + "）。不備份了，請到那台電腦移除「NAS 備份」；要繼續備份，請在「其他電腦」按「新增」，再安裝一次。"
	case "wrong":
		return "有電腦用「" + x.Name + "」的代號連接備份，但金鑰不對（" + from + "）。多半是重新產生安裝程式後，那台電腦還沒裝新的。" + again
	case "hook":
		return "有程式用失效的網址要求備份電腦「" + x.Name + "」（" + from + "）。請在「其他電腦」按它的「更多」，選「用網址啟動備份」，產生新的網址再換上。"
	}
	return "有一台 NAS 不認得的電腦（" + from + "），一直用失效的金鑰連接備份。多半是已經從「其他電腦」刪除，但備份程式還沒移除。不備份了，請到那台電腦移除「NAS 備份」；要繼續備份，請在「其他電腦」按「新增」，再安裝一次。"
}

// accepted ends what was wrong with a computer that now has a key that works.
func accepted(id, name, ip string) {
	name = claimName(name)
	refused.Lock()
	defer refused.Unlock()
	refusedLoad()
	n := len(refused.m)
	for k, x := range refused.m {
		if x.Why == "hook" {
			continue
		}
		same := name != "" && x.Claim == name && (x.PC == id || x.IP == ip)
		if same || x.Claim == "" && x.PC == id && x.IP == ip {
			delete(refused.m, k)
		}
	}
	if len(refused.m) != n {
		refusedSave(time.Now())
	}
}

// refusedNow is for the page: who still tries.
func refusedNow(now time.Time) []badKey {
	refused.Lock()
	defer refused.Unlock()
	refusedLoad()
	r := []badKey{}
	for _, x := range refused.m {
		if now.Sub(x.Last) > refusedShow {
			continue
		}
		c := *x
		if c.PC != "" {
			if h, _ := knownPC(c.PC); h == nil {
				continue // deleted since; its next call says so
			} else if h.Token != "" {
				c.Want = h.Token[:8]
			}
		}
		r = append(r, c)
	}
	slices.SortFunc(r, func(a, b badKey) int { return b.Last.Compare(a.Last) })
	return r[:min(len(r), 50)]
}

func pcWait(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	http.Error(w, "too many tries", http.StatusTooManyRequests)
}
