package main

import (
	"fmt"
	"slices"
	"strings"
)

// part is a volume of Windows as far as the choice of what to back up goes.
type part struct {
	letter string // C:, or "" for the small ones that Windows keeps to itself
	fs     string
	disk   int
}

type how int

const (
	leave  how = iota // its disk is not in the backup
	blank             // its disk is, but nobody asked for this drive: zeros
	frozen            // read from a shadow copy
	plain             // read as it is
)

// pick chooses the drives: always the one of the system, and those in want.
// The boot and recovery partitions beside them come along.
func pick(ps []part, want []string, system string) (hows []how, warn []string, err error) {
	want = append(slices.Clone(want), system)
	in := map[int]bool{}
	for _, p := range ps {
		if p.letter != "" && slices.Contains(want, p.letter) {
			if p.disk < 0 {
				return nil, nil, fmt.Errorf("drive %s lies on more than one disk", p.letter)
			}
			in[p.disk] = true
		}
	}
	for _, w := range want {
		if !slices.ContainsFunc(ps, func(p part) bool { return p.letter == w }) {
			if w == system {
				return nil, nil, fmt.Errorf("drive %s was not found", w)
			}
			warn = append(warn, "drive "+w+" was not found")
		}
	}
	for _, p := range ps {
		h := plain
		switch {
		case !in[p.disk]:
			h = leave
		case p.letter != "" && !slices.Contains(want, p.letter):
			h = blank
		case p.fs == "NTFS" || p.fs == "ReFS":
			h = frozen
		case p.letter != "":
			warn = append(warn, fmt.Sprintf("drive %s (%s) was read without a shadow copy", p.letter, p.fs))
		}
		hows = append(hows, h)
	}
	return hows, warn, nil
}

// The answers of Win32_ShadowCopy.Create.
const (
	shadowNoRoom = 6
	shadowBusy   = 9
)

// readable says whether a volume can be read without a shadow copy: a recovery
// partition is often too full for one, and nothing writes to it.
func readable(letter string, size int64, code int) bool {
	return code != 0 && letter == "" && size <= 8<<30
}

func shadowError(letter string, code int) error {
	switch code {
	case shadowNoRoom:
		return fmt.Errorf("drive %s has no room for a shadow copy", name(letter))
	default:
		return fmt.Errorf("no shadow copy of drive %s, code %d", name(letter), code)
	}
}

func name(letter string) string {
	if letter == "" {
		return "(hidden)"
	}
	return letter
}

// ---- the program that a person downloads and opens ----

const seal = "\nNASCODE1:"

// sealed finds the code that the NAS put behind the program.
func sealed(b []byte) (code string, at int) {
	from := max(0, len(b)-4096)
	i := strings.LastIndex(string(b[from:]), seal)
	if i < 0 {
		return "", len(b)
	}
	return strings.TrimSpace(string(b[from+i+len(seal):])), from + i
}
