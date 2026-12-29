package main

import (
	"errors"
	"log"
	"slices"
	"time"

	"nasos"
	"nasos/internal/relnotes"
)

/*
What an update changes

The program carries CHANGELOG.md, and an update file carries the one of its own
version. So the page can tell what a new version changes before it is installed
and what the last update changed. Each account sees each of these windows once;
that is kept with the account, so another browser does not show them again.
*/

const selfName = "NAS 主程式"

// Seen is what one account has been told.
type Seen struct {
	Read  string    `json:"read,omitempty"`  // the changes up to this version
	Offer string    `json:"offer,omitempty"` // that this version can be installed
	Fail  time.Time `json:"fail,omitzero"`   // the update that failed at this time
}

// NextSelf is a version of the NAS software that the source has.
type NextSelf struct {
	Version string `json:"version"`
	Notes   string `json:"notes,omitempty"`
}

// setNext keeps what the source has; it forgets a version that runs already.
func setNext(h updHead) {
	var n *NextSelf
	if h.Version != "" && newer(h.Version, version) {
		n = &NextSelf{h.Version, h.Notes}
	}
	updates.Lock()
	o := updates.st.Next
	updates.Unlock()
	if n == o || n != nil && o != nil && *n == *o {
		return
	}
	setUpdates(func(s *UpdateStatus) { s.Next = n })
}

// nextSelf is the version that can be installed, with its notes.
func nextSelf() *NextSelf {
	updates.Lock()
	defer updates.Unlock()
	if n := updates.st.Next; n != nil && newer(n.Version, version) {
		c := *n
		return &c
	}
	return nil
}

// failedSelf is the last update of the NAS software, if it did not work and
// nothing newer runs since.
func failedSelf() *UpdateItem {
	updates.Lock()
	defer updates.Unlock()
	for _, i := range slices.Backward(updates.st.History) {
		if i.Name == selfName {
			if i.Err != "" && newer(i.To, version) {
				return &i
			}
			return nil
		}
	}
	return nil
}

// afterUpdate runs at the start. ran is the version that ran before. Accounts
// that have not been told anything yet, because their version did not know
// these windows, get to see what changed since then.
func afterUpdate(ran string) {
	s := view()
	if !reSemver.MatchString(ran) || !newer(version, ran) || !slices.ContainsFunc(s.Users, func(u User) bool { return u.Seen.Read == "" }) {
		return
	}
	if err := update(func(s *State) error {
		for i := range s.Users {
			if s.Users[i].Seen.Read == "" {
				s.Users[i].Seen.Read = ran
			}
		}
		return nil
	}); err != nil {
		log.Print("更新說明：", err)
	}
}

type newsDone struct {
	From  string             `json:"from"`
	Notes []relnotes.Version `json:"notes"`
}

type newsNext struct {
	Version string             `json:"version"`
	Notes   []relnotes.Version `json:"notes"`
	Bad     bool               `json:"bad"`  // tried or removed here before
	Auto    bool               `json:"auto"` // the NAS installs it by itself
	Show    bool               `json:"show"`
}

type newsView struct {
	Version string             `json:"version"`
	Notes   []relnotes.Version `json:"notes"` // this version and those before
	Done    *newsDone          `json:"done"`  // window: what the update changed
	// Only for administrators:
	Next *newsNext   `json:"next"`
	Fail *UpdateItem `json:"fail"` // window: why an update went back
	Busy bool        `json:"busy"` // an update is on its way
}

// news is what the page shows to u. Everybody may know what changed. Only
// administrators can install, so only they hear of new versions and failures.
func news(u *User) newsView {
	all := relnotes.Parse(nasos.Changelog)
	upTo := func(l []relnotes.Version, from, to string) []relnotes.Version {
		return slices.DeleteFunc(slices.Clone(l), func(v relnotes.Version) bool { return newer(v.Version, to) || from != "" && !newer(v.Version, from) })
	}
	n := newsView{Version: version, Notes: upTo(all, "", version)}
	if r := u.Seen.Read; r != "" && newer(version, r) {
		n.Done = &newsDone{r, upTo(all, r, version)}
	}
	if !u.Admin {
		return n
	}
	n.Busy = selfBusy.Load()
	if f := failedSelf(); f != nil && !f.Time.Equal(u.Seen.Fail) {
		n.Fail = f
	}
	if x := nextSelf(); x != nil {
		c := view().Updates
		bad := c.Bad["nasd"] == x.Version
		n.Next = &newsNext{Version: x.Version, Notes: upTo(relnotes.Parse(x.Notes), version, x.Version), Bad: bad, Auto: !c.NoSelf && !bad,
			// One that failed or was removed has been looked at already.
			Show: c.NoSelf && !bad && !n.Busy && u.Seen.Offer != x.Version}
	}
	return n
}

// closeNews notes which windows the person has closed.
func closeNews(name string, q Seen) error {
	for _, v := range []string{q.Read, q.Offer} {
		if v != "" && !reSemver.MatchString(v) {
			return errors.New("版本號不正確")
		}
	}
	return update(func(s *State) error {
		u := s.user(name)
		if u == nil {
			return errors.New("找不到帳號")
		}
		// Another update can come while the window is open.
		if q.Read != "" && !newer(q.Read, version) {
			u.Seen.Read = q.Read
		}
		if q.Offer != "" {
			u.Seen.Offer = q.Offer
		}
		if !q.Fail.IsZero() {
			u.Seen.Fail = q.Fail
		}
		return nil
	})
}
