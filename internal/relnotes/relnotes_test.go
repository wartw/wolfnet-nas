package relnotes

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const pull = "https://github.com/wartw/wolfnet-nas/pull/"

func TestParse(t *testing.T) {
	md := `# 說明
開頭的字不算
## 0.7.10

一句說明，看 [別的網站](https://evil.example/x)。

- **名稱**：內容。（[#12](` + pull + `12)、[#13](` + pull + `13)）
- 沒有名稱 [#7](https://evil.example/pull/7) <b>x</b> [#8](` + pull + `9)
- **方向**：a` + "\u202e" + `b` + "\x07" + `c

## 0.7.9（日期）
- x
## 0.7.9
- again
## 沒有版本
- 不算
`
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.Encode(Parse(md))
	got := strings.TrimSpace(b.String())
	if w := `[{"version":"0.7.10","lines":[{"text":"一句說明，看 別的網站。"},{"item":true,"name":"名稱","text":"內容。","pr":[12,13]},{"item":true,"text":"沒有名稱 #7 <b>x</b> #8"},{"item":true,"name":"方向","text":"abc"}]},{"version":"0.7.9","lines":[{"item":true,"text":"x"}]}]`; got != w {
		t.Errorf("\n%s\n%s", got, w)
	}
	for _, x := range []string{"", "x", "## ", "## 1", "\x00\xff## 1.2.3", "- a"} {
		if l := Parse(x); len(l) > 0 || l == nil {
			t.Errorf("%q: %v", x, l)
		}
	}
	if l := Parse("## 1.2.3\n" + strings.Repeat("- "+strings.Repeat("字", 5000)+"\n", 500)); len(l[0].Lines) != maxLines || len([]rune(l[0].Lines[0].Text)) > maxText+1 {
		t.Error("no limit")
	}
}

func TestCut(t *testing.T) {
	md := "# head\n\n"
	for i := 10; i > 0; i-- {
		md += fmt.Sprintf("## 0.1.%d\n\n- **a**：%s\n\n", i, strings.Repeat("x", 100))
	}
	if c := Cut(md, len(md)); len(Parse(c)) != 10 || !strings.HasPrefix(c, "## 0.1.10") {
		t.Error(c)
	}
	for _, max := range []int{0, 50, 130, 300, 700, 1200} {
		c := Cut(md, max)
		if l := Parse(c); len(c) > max || len(l) > 0 && (l[0].Version != "0.1.10" || len(l[len(l)-1].Lines) != 1) || max >= 130 && len(l) == 0 {
			t.Error(max, len(c), len(l))
		}
	}
	if Cut("nothing", 100) != "" {
		t.Error("no versions")
	}
}
