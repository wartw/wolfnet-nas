package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func ata(attrs, status string) string {
	return `{"rotation_rate":7200,"smart_status":{"passed":true},"temperature":{"current":35},"power_on_time":{"hours":1000},
	"ata_smart_data":{"self_test":{"status":{"value":` + status + `,"string":"x"}}},"ata_smart_attributes":{"table":[` + attrs + `]}}`
}

func attr(id, value, raw string) string {
	return `{"id":` + id + `,"name":"A` + id + `","value":` + value + `,"when_failed":"","raw":{"value":` + raw + `}}`
}

func TestJudge(t *testing.T) {
	c := HealthConf{}.orDefault()
	for name, x := range map[string]struct{ json, want, why string }{
		"healthy":       {ata(attr("5", "100", "0"), "0"), "ok", ""},
		"few replaced":  {ata(attr("5", "100", "3"), "0"), "watch", "3 個壞磁區"},
		"many replaced": {ata(attr("5", "100", "10"), "0"), "bad", "門檻 10"},
		"pending":       {ata(attr("197", "100", "1"), "0"), "bad", "讀不出來"},
		"offline":       {ata(attr("198", "100", "1"), "0"), "bad", "無法修正"},
		"reported":      {ata(attr("187", "100", "2"), "0"), "bad", "讀取錯誤"},
		"test failed":   {ata(attr("5", "100", "0"), "121"), "bad", "自我檢測"},
		"test stopped":  {ata(attr("5", "100", "0"), "25"), "ok", ""},
		"test running":  {ata(attr("5", "100", "0"), "249"), "ok", ""},
		"packed 188":    {ata(attr("188", "100", "4295032833"), "0"), "ok", ""},
		"below maker":   {ata(`{"id":3,"name":"Spin_Up","value":1,"when_failed":"now","raw":{"value":0}}`, "0"), "bad", "Spin_Up"},
		"no smart":      {`{}`, "unknown", ""},
		"ssd worn": {`{"rotation_rate":0,"smart_status":{"passed":true},"ata_smart_attributes":{"table":[` + attr("177", "8", "900") + `]}}`,
			"watch", "92%"},
		"nvme spare": {`{"smart_status":{"passed":true},"nvme_smart_health_information_log":{"available_spare":5,"available_spare_threshold":10}}`,
			"bad", "嚴重警告"},
		"nvme media": {`{"smart_status":{"passed":true},"nvme_smart_health_information_log":{"available_spare":100,"available_spare_threshold":10,"media_errors":1}}`,
			"bad", "資料錯誤"},
		"sas defects": {`{"smart_status":{"passed":true},"scsi_grown_defect_list":12}`, "bad", "12"},
	} {
		v := judge(parseSmart([]byte(x.json)), nil, c)
		if v.Level != x.want || !strings.Contains(strings.Join(v.Why, "、"), x.why) {
			t.Errorf("%s: %+v", name, v)
		}
	}
	if !parseSmart([]byte(ata("", "249"))).Testing {
		t.Error("running test not seen")
	}
	ok := true
	if v := judge(Smart{OK: &ok, Temp: 66}, nil, c); v.Level != "bad" {
		t.Error("hot", v)
	}
	if v := judge(Smart{OK: &ok, Temp: 56}, nil, c); v.Level != "watch" {
		t.Error("warm", v)
	}
	past := []counts{{Day: "2026-12-01", Realloc: 2}}
	if v := judge(Smart{OK: &ok, Reallocated: 4}, past, c); v.Level != "bad" {
		t.Error("growing", v)
	}
	if v := judge(Smart{OK: &ok, Reallocated: 2}, past, c); v.Level != "watch" {
		t.Error("steady", v)
	}
	if v := judge(Smart{OK: &ok, CRC: 9}, past, c); v.Level != "watch" {
		t.Error("cable", v)
	}
}

func TestRemember(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	l := []counts{{Day: "2026-11-01"}, {Day: "2026-12-10"}, {Day: "2027-05-01"}}
	l = remember(l, counts{Day: "2026-12-28", Realloc: 1}, now)
	if len(l) != 2 || l[0].Day != "2026-12-10" || l[1].Realloc != 1 {
		t.Fatal(l)
	}
	if n := remember(l, counts{Day: "2026-12-28", Realloc: 5}, now); !slices.Equal(n, l) {
		t.Fatal("first reading of the day must stay", n)
	}
}

func TestHealthConf(t *testing.T) {
	if (HealthConf{}).orDefault().check() != nil {
		t.Error("defaults refused")
	}
	if (HealthConf{Realloc: 0, Temp: 55, Wear: 90}).check() == nil {
		t.Error("0 accepted")
	}
}
