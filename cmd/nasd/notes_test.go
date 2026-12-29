package main

import (
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

type notes struct {
	version string
	items   int
	text    []string
}

var reNote = regexp.MustCompile(`^- \*\*[^*]+\*\*：.+（\[#(\d+)\]\(https://github\.com/wartw/wolfnet-nas/pull/(\d+)\)）$`)

func parseNotes(md string) (out []notes) {
	for _, l := range strings.Split(md, "\n") {
		if v, ok := strings.CutPrefix(l, "## "); ok {
			out = append(out, notes{version: v})
		} else if len(out) > 0 && l != "" {
			n := &out[len(out)-1]
			if m := reNote.FindStringSubmatch(l); m != nil && m[1] == m[2] {
				n.items++
			} else {
				n.text = append(n.text, l)
			}
		}
	}
	return
}

// Every version says what changed and in which pull request, and no number is
// left out. Raise version in main.go and add its part to CHANGELOG.md together.
func TestChangelog(t *testing.T) {
	b, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	l := parseNotes(string(b))
	if len(l) == 0 || l[0].version != version {
		t.Fatalf("CHANGELOG.md 的第一段要是目前的版本 %s", version)
	}
	for i, n := range l {
		if !reSemver.MatchString(n.version) || n.items == 0 {
			t.Errorf("%s 沒有內容，或版本號不正確", n.version)
		}
		for _, x := range n.text {
			if strings.HasPrefix(x, "-") || strings.Contains(x, "**") || strings.Contains(x, "](") {
				t.Errorf("%s：每一條要寫成「- **名稱**：內容。（[#1](PR 的網址)）」：%s", n.version, x)
			}
		}
		if i+1 < len(l) && !follows(n.version, l[i+1].version) {
			t.Errorf("%s 不是接著 %s 的版本號", n.version, l[i+1].version)
		}
	}
	for v, want := range map[string]bool{"0.7.9": true, "0.7.10": false, "0.8.0": true, "0.8.1": false, "1.0.0": true, "0.7.8": false, "0.7.7": false} {
		if follows(v, "0.7.8") != want {
			t.Error(v, "after 0.7.8")
		}
	}
}

func follows(v, before string) bool {
	var a, b, c int
	fmt.Sscanf(before, "%d.%d.%d", &a, &b, &c)
	return v == fmt.Sprintf("%d.%d.%d", a, b, c+1) || v == fmt.Sprintf("%d.%d.0", a, b+1) || v == fmt.Sprintf("%d.0.0", a+1)
}

// The text of a release also covers the versions that had none of their own.
func TestReleaseNotes(t *testing.T) {
	notes := func(v string) string {
		out, err := exec.Command("../../.github/notes.sh", v).Output()
		if err != nil {
			t.Fatal(v, err)
		}
		return string(out)
	}
	for v, want := range map[string][]string{version: {"/pull/", "README"}, "0.7.8": {"/pull/11", "## 0.7.7", "/pull/6", "## 0.7.6", "/pull/5", "v0.7.8/README.md"}} {
		for _, w := range want {
			if n := notes(v); !strings.Contains(n, w) {
				t.Errorf("%s has no %s:\n%s", v, w, n)
			}
		}
	}
	if n := notes("0.7.8"); strings.Contains(n, "/pull/4)") || strings.Contains(n, "/pull/12)") {
		t.Error("parts of other versions:\n" + n)
	}
	if exec.Command("../../.github/notes.sh", "0.7.99").Run() == nil {
		t.Error("a version without a part must stop the release")
	}
}
