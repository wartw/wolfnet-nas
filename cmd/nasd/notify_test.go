package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestNotifyChannels(t *testing.T) {
	var mu sync.Mutex
	got := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := map[string]any{"auth": r.Header.Get("Authorization")}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &m)
		mu.Lock()
		got[r.URL.Path] = m
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/getUpdates"):
			io.WriteString(w, `{"ok":true,"result":[{"message":{"chat":{"id":77,"first_name":"Amy","last_name":"Lin"}}},{"my_chat_member":{"chat":{"id":-1005,"title":"家裡"}}},{"message":{"chat":{"id":77,"first_name":"Amy"}}}]}`)
		case strings.Contains(r.URL.Path, "message/push"):
			w.WriteHeader(401)
			io.WriteString(w, `{"message":"Authentication failed"}`)
		}
	}))
	defer srv.Close()
	telegramAPI, lineAPI = srv.URL, srv.URL
	tok := "123456789:" + strings.Repeat("Ab", 17)
	n := Notify{TgToken: tok, TgChat: "77", LineToken: strings.Repeat("x", 80), LineTo: "U" + strings.Repeat("0a", 16), Discord: srv.URL + "/d", Slack: srv.URL + "/s"}
	err := notify(n, Event{T: time.Now(), Level: "warn", Msg: "硬碟壞了"}, "")
	if err == nil || !strings.Contains(err.Error(), "LINE：回應 401") || strings.Contains(err.Error(), "Telegram") {
		t.Fatal(err)
	}
	if m := got["/bot"+tok+"/sendMessage"]; m["chat_id"] != "77" || !strings.HasSuffix(m["text"].(string), "硬碟壞了") {
		t.Fatal(m)
	}
	if m := got["/v2/bot/message/push"]; m["to"] != n.LineTo || m["auth"] != "Bearer "+n.LineToken {
		t.Fatal(m)
	}
	if got["/d"]["content"] == nil || got["/s"]["text"] == nil {
		t.Fatal(got)
	}
	if l, err := telegramChats(tok); err != nil || len(l) != 2 || l[0] != (tgChat{"77", "Amy"}) || l[1] != (tgChat{"-1005", "家裡"}) {
		t.Fatal(l, err)
	}
	// A failing connection must not print the token into the log.
	telegramAPI = "http://127.0.0.1:1"
	if err := notify(n, Event{}, "tg"); err == nil || strings.Contains(err.Error(), tok) {
		t.Fatal(err)
	}
}

func TestNotifyCheck(t *testing.T) {
	old := Notify{TgToken: "123456789:" + strings.Repeat("Ab", 17), TgChat: "7", SMTPPass: "p"}
	n, err := Notify{TgChat: "8"}.check(old)
	if err != nil || n.TgToken != old.TgToken || n.SMTPPass != "p" {
		t.Fatal(n, err)
	}
	if n, err := (Notify{}).check(old); err != nil || n.TgToken != "" {
		t.Fatal("clearing the chat must forget the token", n, err)
	}
	for _, bad := range []Notify{{Discord: "https://evil.example/api/webhooks/1"}, {Slack: "http://hooks.slack.com/services/x"}, {TgChat: "7", TgToken: "x"}, {LineTo: "mylineid", LineToken: strings.Repeat("x", 80)}, {Webhook: "ftp://x"}} {
		if _, err := bad.check(Notify{}); err == nil {
			t.Error("accepted", bad)
		}
	}
	b, _ := json.Marshal(old.shown())
	if strings.Contains(string(b), old.TgToken) || !strings.Contains(string(b), `"tg":true`) {
		t.Fatal(string(b))
	}
}
