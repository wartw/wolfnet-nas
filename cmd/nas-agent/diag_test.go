package main

import (
	"encoding/json"
	"strings"
	"testing"

	"nasos/internal/link"
)

func TestScrub(t *testing.T) {
	c := link.Code{Addrs: []string{"192.0.2.1:5510"}, Pin: "p", ID: "habc", Token: "secretsecret"}
	hide := scrubber(c)
	for in, want := range map[string]string{
		`NAS: Post "https://192.0.2.1:5510/call": dial tcp 192.0.2.1:5510: connect: connection refused`: "",
		"code " + c.String() + " and secretsecret.":                                                     "code （金鑰） and （金鑰）.",
		`backup: warning C:\Users\Amy\tax 2025.xlsx; D:\x`:                                              "backup: warning （檔案清單）",
		`backup: failed open C:\Users\Amy B\tax 2025.xlsx: Access is denied.`:                           "backup: failed open （路徑）: Access is denied.",
		`the command before the backup failed: password=hunter2`:                                        "the command before the backup failed: （輸出）",
		`open \\server\share\my file.txt: no`:                                                           "open （路徑）: no",
		`\\.\PhysicalDrive0: Access is denied.`:                                                         "",
		`read \\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy5\Users\Amy\a: bad`:                         `read \\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy5（路徑）: bad`,
		`drive C: has no room for a shadow copy`:                                                        "",
		`lstat /home/amy/secret plan.odt: no such file or directory`:                                    "lstat （路徑）: no such file or directory",
		`找不到 /srv/amy，其他的會照常備份。`:                                                                        "找不到 （路徑）",
		stateDir + "/restic: exec format error":                                                         "",
		"RESTIC_PASSWORD=abcdefghijklmnopqrstuvwxyz234567":                                              "（長字串）",
	} {
		if want == "" {
			want = in
		}
		if got := hide(in); got != want {
			t.Errorf("%s\n got %s\nwant %s", in, got, want)
		}
	}
}

// Whatever happened, the NAS takes it.
func TestDiagSize(t *testing.T) {
	r := newReport("測試")
	for range 100 {
		r.add(wrong, "名稱", "%s", strings.Repeat("字", 2000))
	}
	d := diagnose("asked", nil, "", r)
	b, _ := json.Marshal(d)
	if len(b) > link.DiagMax || len(d.Checks) != 40 || d.Name == "" || d.ID != "" {
		t.Error(len(b), len(d.Checks), d.Name, d.ID)
	}
	if s := d.Text(); !strings.Contains(s, "手動取得") {
		t.Error(s)
	}
}
