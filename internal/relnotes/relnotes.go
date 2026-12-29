// Package relnotes reads what CHANGELOG.md says about each version. The result
// is plain text and numbers of pull requests, never markup or an address, so a
// page can show it whoever wrote it.
package relnotes

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type Version struct {
	Version string `json:"version"`
	Lines   []Line `json:"lines"`
}

type Line struct {
	Item bool   `json:"item,omitempty"` // one change; else a remark about the version
	Name string `json:"name,omitempty"`
	Text string `json:"text"`
	PR   []int  `json:"pr,omitempty"`
}

const (
	maxVersions = 300
	maxLines    = 100
	maxText     = 1000
)

var (
	reVersion = regexp.MustCompile(`^(\d{1,4}\.\d{1,4}\.\d{1,4})(?:[^\d.].*)?$`)
	rePR      = regexp.MustCompile(`\[#(\d{1,6})\]\(https://github\.com/wartw/wolfnet-nas/pull/(\d{1,6})\)`)
	reLink    = regexp.MustCompile(`\[([^\[\]]*)\]\([^()]*\)`)
	reNamed   = regexp.MustCompile(`^\*\*([^*]+)\*\*(?:：|: ?)?`)
	reEmpty   = regexp.MustCompile(`（[、，,\s]*）|\([、，,\s]*\)`)
)

// Parse reads the parts of the file, newest first as they are written there.
func Parse(md string) []Version {
	out := []Version{}
	in := false
	for l := range strings.Lines(md) {
		l = strings.TrimSpace(l)
		if h, ok := strings.CutPrefix(l, "## "); ok {
			f := reVersion.FindStringSubmatch(h) // a date may follow
			in = f != nil && len(out) < maxVersions && !slices.ContainsFunc(out, func(v Version) bool { return v.Version == f[1] })
			if in {
				out = append(out, Version{Version: f[1], Lines: []Line{}})
			}
			continue
		}
		if !in || l == "" {
			continue
		}
		v := &out[len(out)-1]
		if x := line(l); x.Name+x.Text != "" && len(v.Lines) < maxLines {
			v.Lines = append(v.Lines, x)
		}
	}
	return out
}

func line(l string) (x Line) {
	l, x.Item = strings.CutPrefix(l, "- ")
	l = rePR.ReplaceAllStringFunc(l, func(s string) string {
		m := rePR.FindStringSubmatch(s)
		if n, _ := strconv.Atoi(m[1]); m[1] == m[2] && n > 0 {
			if !slices.Contains(x.PR, n) {
				x.PR = append(x.PR, n)
			}
			return ""
		}
		return "#" + m[1]
	})
	l = reLink.ReplaceAllString(l, "$1") // any other link is only its text
	l = reEmpty.ReplaceAllString(l, "")
	if m := reNamed.FindStringSubmatch(l); m != nil {
		x.Name, l = clean(m[1]), l[len(m[0]):]
	}
	x.Text = clean(strings.NewReplacer("**", "", "`", "").Replace(strings.TrimLeft(l, "# ")))
	return x
}

// clean drops control characters and those that change the direction of the
// text, which could make it look like something else.
func clean(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > maxText {
		s = string(r[:maxText]) + "…"
	}
	return s
}

// Cut keeps the newest versions of the file that fit in max bytes.
func Cut(md string, max int) string {
	i := strings.Index("\n"+md, "\n## ")
	if i < 0 {
		return ""
	}
	md = md[i:]
	end := 0
	for at := 0; ; {
		n := strings.Index(md[at:], "\n## ")
		if n < 0 {
			if len(md) <= max {
				end = len(md)
			}
			break
		}
		if at += n + 1; at > max {
			break
		}
		end = at
	}
	return strings.TrimSpace(md[:end])
}

// Signed is what the key of the updates signs, so that notes in an update file
// belong to exactly this file.
func Signed(version, sum, notes string) []byte {
	return fmt.Appendf(nil, "NASNOTES1\n%s\n%s\n%s", version, sum, notes)
}
