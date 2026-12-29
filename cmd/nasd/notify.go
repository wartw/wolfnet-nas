package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/smtp"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Where the services answer. Tests put their own server here.
var (
	telegramAPI = "https://api.telegram.org"
	lineAPI     = "https://api.line.me"
)

var (
	reTgToken  = regexp.MustCompile(`^[0-9]{5,20}:[A-Za-z0-9_-]{30,60}$`)
	reTgChat   = regexp.MustCompile(`^(-?[0-9]{1,20}|@[A-Za-z0-9_]{4,40})$`)
	reLineTo   = regexp.MustCompile(`^[UCR][0-9a-f]{32}$`)
	reLineCode = regexp.MustCompile(`^[A-Za-z0-9+/=_.-]{40,400}$`)
)

// shown is what the browser gets: no password and no token, only that there is one.
func (n Notify) shown() map[string]any {
	has := map[string]bool{"smtp": n.SMTPPass != "", "tg": n.TgToken != "", "line": n.LineToken != ""}
	n.SMTPPass, n.TgToken, n.LineToken = "", "", ""
	b, _ := json.Marshal(n)
	m := map[string]any{}
	json.Unmarshal(b, &m)
	m["has"] = has
	return m
}

// check takes over the secrets of old that were left empty.
func (n Notify) check(old Notify) (Notify, error) {
	if err := oneLine("通知設定", n.Webhook+n.SMTPHost+n.SMTPUser+n.From+n.To); err != nil {
		return n, err
	}
	n.SMTPPass = firstOf(n.SMTPPass, old.SMTPPass)
	if n.TgChat == "" {
		n.TgToken = ""
	} else if n.TgToken = firstOf(n.TgToken, old.TgToken); !reTgToken.MatchString(n.TgToken) {
		return n, errors.New("Telegram 的權杖不正確，它長得像 123456789:ABC…")
	} else if !reTgChat.MatchString(n.TgChat) {
		return n, errors.New("Telegram 的聊天室 ID 不正確")
	}
	if n.LineTo == "" {
		n.LineToken = ""
	} else if n.LineToken = firstOf(n.LineToken, old.LineToken); !reLineCode.MatchString(n.LineToken) {
		return n, errors.New("LINE 的 Channel access token 不正確")
	} else if !reLineTo.MatchString(n.LineTo) {
		return n, errors.New("LINE 的使用者 ID 不正確，它是 U 開頭加 32 個字，不是你平常的 LINE ID")
	}
	for _, x := range []struct{ name, val, host, path string }{{"Discord", n.Discord, "discord.com", "/api/webhooks/"}, {"Slack", n.Slack, "hooks.slack.com", "/services/"}, {"Webhook", n.Webhook, "", ""}} {
		if x.val == "" {
			continue
		}
		u, err := url.Parse(x.val)
		if err != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || x.host != "") {
			return n, errors.New(x.name + " 網址不正確")
		}
		if x.name == "Discord" { // the old name still works
			u.Host = strings.Replace(u.Host, "discordapp.com", "discord.com", 1)
		}
		if x.host != "" && (u.Host != x.host && !strings.HasSuffix(u.Host, "."+x.host) || !strings.HasPrefix(u.Path, x.path)) {
			return n, errors.New(x.name + " 網址不正確，要以 https://" + x.host + x.path + " 開頭")
		}
	}
	return n, nil
}

// cutText keeps a message within the limits of the services.
func cutText(s string) string {
	if r := []rune(s); len(r) > 1800 {
		return string(r[:1800]) + "…"
	}
	return s
}

// post sends JSON. An error never holds the address, which can be a secret.
func postJSON(to, bearer string, body any) error {
	b, _ := json.Marshal(body)
	r, err := http.NewRequest("POST", to, bytes.NewReader(b))
	if err != nil {
		return errors.New("網址不正確")
	}
	r.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	c := http.Client{Timeout: 15 * time.Second}
	a, err := c.Do(r)
	if err != nil {
		return bareErr(err)
	}
	defer a.Body.Close()
	if a.StatusCode < 300 {
		return nil
	}
	return answerErr(a)
}

// bareErr leaves out the address. The rest is for the log.
func bareErr(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		err = u.Err
	}
	fmt.Println("notify:", err)
	return errors.New("連不上它的伺服器，請檢查 NAS 的網路")
}

// answerErr reads the reason that Telegram, LINE and Discord give.
func answerErr(a *http.Response) error {
	var m struct{ Description, Message string }
	b, _ := io.ReadAll(io.LimitReader(a.Body, 4096))
	json.Unmarshal(b, &m)
	t := firstOf(m.Description, m.Message)
	switch {
	case a.StatusCode == 401:
		t = "權杖不正確或已經失效"
	case strings.Contains(t, "chat not found"):
		t = "找不到這個聊天室，請先在 Telegram 對機器人按「開始」"
	case strings.Contains(t, "bot was blocked"):
		t = "你封鎖了這個機器人"
	case a.StatusCode == 429:
		t = "超過這個服務的則數限制"
	}
	return fmt.Errorf("回應 %d %s", a.StatusCode, t)
}

// notify sends to every channel at once. only is empty or one channel for a test.
func notify(n Notify, e Event, only string) error {
	host, _ := os.Hostname()
	text := cutText(fmt.Sprintf("[%s] %s", host, e.Msg))
	type way struct {
		id, name string
		on       bool
		send     func() error
	}
	ways := []way{
		{"tg", "Telegram", n.TgToken != "", func() error {
			return postJSON(telegramAPI+"/bot"+n.TgToken+"/sendMessage", "", map[string]any{"chat_id": n.TgChat, "text": text})
		}},
		{"line", "LINE", n.LineToken != "", func() error {
			return postJSON(lineAPI+"/v2/bot/message/push", n.LineToken, map[string]any{"to": n.LineTo, "messages": []any{map[string]string{"type": "text", "text": text}}})
		}},
		{"discord", "Discord", n.Discord != "", func() error {
			return postJSON(n.Discord, "", map[string]any{"content": text, "allowed_mentions": map[string]any{"parse": []string{}}})
		}},
		{"slack", "Slack", n.Slack != "", func() error { return postJSON(n.Slack, "", map[string]any{"text": text}) }},
		// "text" and "content" cover Mattermost and what copies Slack or Discord.
		{"webhook", "Webhook", n.Webhook != "", func() error {
			return postJSON(n.Webhook, "", map[string]any{"text": text, "content": text, "level": e.Level, "time": e.T})
		}},
		{"mail", "電子郵件", n.SMTPHost != "" && n.To != "", func() error { return n.mail(text) }},
	}
	ways = slices.DeleteFunc(ways, func(w way) bool { return !w.on || only != "" && only != "all" && w.id != only })
	if len(ways) == 0 && only != "" {
		return errors.New("還沒填好要測試的通知")
	}
	errs := make([]error, len(ways))
	var wg sync.WaitGroup
	for i, w := range ways {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := w.send(); err != nil {
				errs[i] = fmt.Errorf("%s：%w", w.name, err)
			}
		}()
	}
	wg.Wait()
	return errors.Join(errs...)
}

func (n Notify) mail(text string) error {
	var auth smtp.Auth
	if n.SMTPUser != "" {
		auth = smtp.PlainAuth("", n.SMTPUser, n.SMTPPass, n.SMTPHost)
	}
	msg := "From: " + n.From + "\r\nTo: " + n.To + "\r\nSubject: =?UTF-8?B?" + b64(text) + "?=\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n" + text + "\r\n"
	return smtp.SendMail(fmt.Sprintf("%s:%d", n.SMTPHost, n.SMTPPort), auth, n.From, []string{n.To}, []byte(msg))
}

type tgChat struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// telegramChats lists who wrote to the bot lately, so nobody has to look up an ID.
func telegramChats(token string) ([]tgChat, error) {
	if !reTgToken.MatchString(token) {
		return nil, errors.New("Telegram 的權杖不正確，它長得像 123456789:ABC…")
	}
	c := http.Client{Timeout: 15 * time.Second}
	a, err := c.Get(telegramAPI + "/bot" + token + "/getUpdates")
	if err != nil {
		return nil, fmt.Errorf("Telegram：%w", bareErr(err))
	}
	defer a.Body.Close()
	if a.StatusCode != 200 {
		return nil, fmt.Errorf("Telegram：%w", answerErr(a))
	}
	type chat struct {
		ID              int64
		Title, Username string
		First           string `json:"first_name"`
		Last            string `json:"last_name"`
	}
	type msg struct{ Chat chat }
	var m struct {
		Result []struct {
			Message     *msg
			ChannelPost *msg `json:"channel_post"`
			Member      *msg `json:"my_chat_member"`
		}
	}
	if err := json.NewDecoder(io.LimitReader(a.Body, 8<<20)).Decode(&m); err != nil {
		return nil, errors.New("看不懂 Telegram 的回應")
	}
	out := []tgChat{}
	for _, r := range slices.Backward(m.Result) {
		for _, x := range []*msg{r.Message, r.ChannelPost, r.Member} {
			if x == nil {
				continue
			}
			id := strconv.FormatInt(x.Chat.ID, 10)
			if !slices.ContainsFunc(out, func(c tgChat) bool { return c.ID == id }) {
				out = append(out, tgChat{id, firstOf(x.Chat.Title, strings.TrimSpace(x.Chat.First+" "+x.Chat.Last), x.Chat.Username, id)})
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("還沒有人傳訊息給這個機器人。請先在 Telegram 打開它，按「開始」或傳一句話，再按一次")
	}
	return out, nil
}

// quietLog drops the handshakes that scanners and browsers without the
// certificate break off. They say nothing about the NAS and fill the log.
func quietLog() *log.Logger { return log.New(quiet{}, "", log.LstdFlags) }

type quiet struct{}

func (quiet) Write(p []byte) (int, error) {
	if !bytes.Contains(p, []byte("TLS handshake error")) {
		os.Stderr.Write(p)
	}
	return len(p), nil
}
