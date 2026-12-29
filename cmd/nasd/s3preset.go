package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

/*
Templates for S3 connections

For AWS, Cloudflare R2 and Vultr the person fills in what only they know: a
region or an account, and two keys. Everything else follows from that. What is
stored are the same rclone values as before, so nothing marks a connection as
made from a template: s3Show finds out, and only says so when the template
would write the very values that are there. All others are shown with every
field.
*/

type s3Place struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type s3Preset struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Key     string    `json:"key"` // the one value to fill in besides the keys
	Label   string    `json:"label"`
	Hint    string    `json:"hint"`
	Places  []s3Place `json:"places,omitempty"` // to choose from; another one can be typed
	More    string    `json:"more,omitempty"`   // how to type one that is not in Places
	Areas   []s3Place `json:"areas,omitempty"`  // R2 only: where the data has to stay
	KeyHint string    `json:"keyHint"`
}

var s3Presets = []s3Preset{
	// https://docs.aws.amazon.com/general/latest/gr/s3.html, 2026-12
	{ID: "aws", Name: "AWS S3", Key: "region", Label: "區域", Hint: "要和儲存桶所在的區域相同", More: "AWS 主控台顯示的區域代碼，例如 ap-northeast-1", KeyHint: "在 AWS 主控台的 IAM 選使用者，到「安全憑證」建立存取金鑰",
		Places: []s3Place{
			{"ap-east-2", "台北"}, {"ap-northeast-1", "東京"}, {"ap-northeast-3", "大阪"}, {"ap-northeast-2", "首爾"}, {"ap-east-1", "香港"}, {"ap-southeast-1", "新加坡"},
			{"ap-southeast-5", "馬來西亞"}, {"ap-southeast-7", "泰國"}, {"ap-southeast-3", "雅加達"}, {"ap-south-1", "孟買"}, {"ap-south-2", "海德拉巴"}, {"ap-southeast-2", "雪梨"}, {"ap-southeast-4", "墨爾本"}, {"ap-southeast-6", "紐西蘭"},
			{"us-east-1", "美國維吉尼亞北部"}, {"us-east-2", "美國俄亥俄"}, {"us-west-1", "美國加州北部"}, {"us-west-2", "美國奧勒岡"}, {"ca-central-1", "加拿大中部"}, {"ca-west-1", "加拿大卡加利"}, {"mx-central-1", "墨西哥"}, {"sa-east-1", "巴西聖保羅"},
			{"eu-central-1", "法蘭克福"}, {"eu-central-2", "蘇黎世"}, {"eu-west-1", "愛爾蘭"}, {"eu-west-2", "倫敦"}, {"eu-west-3", "巴黎"}, {"eu-north-1", "斯德哥爾摩"}, {"eu-south-1", "米蘭"}, {"eu-south-2", "西班牙"},
			{"il-central-1", "特拉維夫"}, {"me-south-1", "巴林"}, {"me-central-1", "阿拉伯聯合大公國"}, {"af-south-1", "開普敦"}}},
	// https://developers.cloudflare.com/r2/api/tokens/ and /r2/reference/data-location/, 2026-12
	{ID: "r2", Name: "Cloudflare R2", Key: "account", Label: "帳戶 ID", Hint: "在 Cloudflare 的 R2 Overview 頁可以找到。貼上整個 S3 API 網址也可以", KeyHint: "在 R2 Overview 頁的 API Tokens 按 Manage 建立，權限選 Object Read & Write",
		Areas: []s3Place{{"", "沒有指定（大多數人）"}, {"eu", "歐盟（EU）"}, {"us", "美國（US）"}, {"fedramp", "FedRAMP"}}},
	// https://docs.vultr.com/support/products/storage/object-storage/what-are-the-available-vultr-object-storage-locations, 2026-12
	{ID: "vultr", Name: "Vultr Object Storage", Key: "site", Label: "機房", Hint: "要和 Vultr 上顯示的 Hostname 開頭相同", More: "Hostname 開頭的代碼，例如 sgp1。貼上整個 Hostname 也可以", KeyHint: "在 Vultr 主控台的 Object Storage 點進你的儲存空間就能看到",
		Places: []s3Place{
			{"nrt1", "東京"}, {"sgp1", "新加坡"}, {"sgp2", "新加坡"}, {"blr1", "班加羅爾"}, {"blr2", "班加羅爾"}, {"del1", "德里"}, {"syd1", "雪梨"},
			{"lax1", "洛杉磯"}, {"sjc1", "矽谷"}, {"sea1", "西雅圖"}, {"chi3", "芝加哥"}, {"atl1", "亞特蘭大"}, {"atl2", "亞特蘭大"}, {"ewr1", "紐澤西"}, {"ewr2", "紐澤西"},
			{"ams1", "阿姆斯特丹"}, {"ams2", "阿姆斯特丹"}, {"lhr1", "倫敦"}}},
}

var (
	reAWSRegion = regexp.MustCompile(`^[a-z]{2,8}(-[a-z]+)+-[0-9]{1,2}$`)
	reR2Account = regexp.MustCompile(`(?:^|[^0-9a-z])([0-9a-f]{32})(?:$|[^0-9a-z])`)
	reR2Host    = regexp.MustCompile(`(?:^|[^0-9a-z])([0-9a-f]{32})(?:\.([a-z]+))?\.r2\.cloudflarestorage\.com`)
	reVultrSite = regexp.MustCompile(`^(?:.*[/.])?([a-z]{3}[0-9]{1,2})\.vultrobjects\.com(?:[:/].*)?$`)
	reVultrCode = regexp.MustCompile(`^[a-z]{3}[0-9]{1,2}$`)
)

// s3Fill turns what was filled in for a template into rclone values, without
// the keys. no_check_bucket: before a backup rclone would create the bucket,
// also when it is there. A key for some buckets only may not do that, and AWS
// refuses it outside us-east-1. So the bucket has to exist.
func s3Fill(preset string, in map[string]string) (map[string]string, error) {
	v := func(k string) string { return strings.ToLower(strings.TrimSpace(in[k])) }
	switch preset {
	case "aws":
		r := v("region")
		if r == "" {
			return nil, errors.New("請選擇區域")
		}
		if !reAWSRegion.MatchString(r) {
			return nil, errors.New("AWS 的區域代碼不正確，例如 ap-northeast-1")
		}
		return map[string]string{"provider": "AWS", "region": r, "no_check_bucket": "true"}, nil
	case "r2":
		id, area := v("account"), v("jurisdiction")
		if id == "" {
			return nil, errors.New("請填寫帳戶 ID")
		}
		if m := reR2Host.FindStringSubmatch(id); m != nil {
			id = m[1]
			if m[2] != "" {
				area = m[2] // the address says it
			}
		} else if m := reR2Account.FindStringSubmatch(id); m != nil {
			id = m[1]
		} else {
			return nil, errors.New("帳戶 ID 不正確，應該是 32 個字的英數字")
		}
		if id == v("access_key_id") {
			return nil, errors.New("帳戶 ID 和 Access Key 填成一樣了，請確認帳戶 ID")
		}
		if !slices.ContainsFunc(findS3Preset("r2").Areas, func(a s3Place) bool { return a.ID == area }) {
			return nil, errors.New("不支援的 R2 轄區")
		}
		if area != "" {
			area = "." + area
		}
		return map[string]string{"provider": "Cloudflare", "region": "auto", "endpoint": "https://" + id + area + ".r2.cloudflarestorage.com", "no_check_bucket": "true"}, nil
	case "vultr":
		s := v("site")
		if s == "" {
			return nil, errors.New("請選擇機房")
		}
		if m := reVultrSite.FindStringSubmatch(s); m != nil {
			s = m[1]
		}
		if !reVultrCode.MatchString(s) {
			return nil, errors.New("Vultr 的機房代碼不正確，例如 sgp1")
		}
		// rclone has no name for Vultr. Vultr itself says to leave the region empty.
		return map[string]string{"provider": "Other", "endpoint": "https://" + s + ".vultrobjects.com", "no_check_bucket": "true"}, nil
	}
	return nil, errors.New("不支援的服務商")
}

func findS3Preset(id string) *s3Preset {
	for i := range s3Presets {
		if s3Presets[i].ID == id {
			return &s3Presets[i]
		}
	}
	return nil
}

// s3Show is the way back: what to show for stored values.
func s3Show(p map[string]string) map[string]string {
	in := map[string]string{"preset": "other"}
	switch p["provider"] {
	case "AWS":
		in = map[string]string{"preset": "aws", "region": p["region"]}
	case "Cloudflare":
		if m := reR2Host.FindStringSubmatch(p["endpoint"]); m != nil {
			in = map[string]string{"preset": "r2", "account": m[1], "jurisdiction": m[2]}
		}
	case "Other":
		if m := reVultrSite.FindStringSubmatch(p["endpoint"]); m != nil {
			in = map[string]string{"preset": "vultr", "site": m[1]}
		}
	}
	out, err := s3Fill(in["preset"], in)
	have := maps.Clone(p)
	delete(have, "access_key_id")
	delete(have, "secret_access_key")
	if have["no_check_bucket"] == "" { // made before there were templates
		delete(out, "no_check_bucket")
	}
	if err != nil || !maps.Equal(out, have) {
		return map[string]string{"preset": "other"}
	}
	return in
}

// s3Params gives the values to store for an S3 connection. Callers that know
// nothing of templates send the rclone values themselves.
func s3Params(in, old map[string]string) (map[string]string, error) {
	if in["preset"] != "" && in["preset"] != "other" {
		out, err := s3Fill(in["preset"], in)
		if err != nil {
			return nil, err
		}
		if old["provider"] != "" && old["provider"] != out["provider"] && strings.TrimSpace(in["secret_access_key"]) == "" {
			return nil, errors.New("換了服務商，請重新輸入 Secret Key")
		}
		out["access_key_id"], out["secret_access_key"] = in["access_key_id"], in["secret_access_key"]
		return out, nil
	}
	out := maps.Clone(in)
	delete(out, "preset")
	delete(out, "no_check_bucket")
	prov, end := strings.TrimSpace(in["provider"]), strings.TrimSpace(in["endpoint"])
	if l := providers(); prov != "" && prov != old["provider"] && !slices.ContainsFunc(l, func(p map[string]string) bool { return p["id"] == prov }) {
		return nil, errors.New("不支援的服務商")
	}
	if end == "" {
		if prov == "Other" {
			return nil, errors.New("請填寫端點網址")
		}
		return out, nil
	}
	full := end
	if !strings.Contains(full, "://") {
		full = "https://" + full
	}
	if u, err := url.Parse(full); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || strings.ContainsAny(end, " \"'<>") {
		return nil, errors.New("端點網址不正確，例如 https://s3.example.com")
	}
	return out, nil
}

// ---- test ----

type s3Test struct {
	OK      bool   `json:"ok"`
	Limited bool   `json:"limited"` // the key works, but may not list the buckets
	Text    string `json:"text"`
}

// testS3 tries a connection with the values of the form. Nothing is stored: rclone gets them in its environment.
func testS3(r Remote, bucket string) (s3Test, error) {
	bucket = strings.Trim(strings.TrimSpace(bucket), "/")
	if r.Type != "s3" {
		return s3Test{}, errors.New("不支援的類型")
	}
	if err := checkRemotePath(bucket); err != nil {
		return s3Test{}, err
	}
	s := view()
	p, err := remoteParams(r, s.remote(r.ID))
	if err != nil {
		return s3Test{}, err
	}
	env := []string{"RCLONE_CONFIG_NASTEST_TYPE=s3"}
	for k, v := range p {
		env = append(env, "RCLONE_CONFIG_NASTEST_"+strings.ToUpper(k)+"="+v)
	}
	l, err := listRemote(cmdOpt{Env: env}, "", "nastest:"+bucket)
	return s3Result(p, bucket, len(l), err)
}

func s3Result(p map[string]string, bucket string, n int, err error) (s3Test, error) {
	r2 := s3Show(p)["preset"] == "r2"
	switch {
	case err != nil && bucket == "" && s3Code(err) == "AccessDenied":
		return s3Test{true, true, "連得上，但這組金鑰不能列出儲存桶。只開放給特定儲存桶的金鑰都是這樣。填上儲存桶名稱再測一次，就知道能不能用"}, nil
	case err != nil:
		return s3Test{}, s3Error(p, bucket, err)
	case bucket != "":
		return s3Test{OK: true, Text: "連線正常，可以讀取「" + bucket + "」"}, nil
	case n > 0:
		return s3Test{OK: true, Text: fmt.Sprintf("連線正常，看得到 %d 個儲存桶", n)}, nil
	case r2:
		return s3Test{OK: true, Text: "連線正常，但沒有看到儲存桶。還沒建立的話請先到 Cloudflare 建立；已經建立的話，請檢查進階選項的轄區"}, nil
	}
	return s3Test{OK: true, Text: "連線正常，但沒有看到儲存桶。請先到服務商那裡建立"}, nil
}

var (
	reS3Code = regexp.MustCompile(`api error (\w+)`)
	reS3Want = regexp.MustCompile(`expecting '([a-z0-9-]+)'`)
)

func s3Code(err error) string {
	if m := reS3Code.FindStringSubmatch(err.Error()); m != nil {
		return m[1]
	}
	return ""
}

// s3Error says in plain words what is wrong. The first part is for the person, the end keeps the code to look up.
func s3Error(p map[string]string, bucket string, err error) error {
	t, code := err.Error(), s3Code(err)
	kind := s3Show(p)["preset"]
	has := func(l ...string) bool {
		return slices.ContainsFunc(l, func(x string) bool { return strings.Contains(t, x) })
	}
	say := ""
	switch code {
	case "InvalidAccessKeyId", "InvalidClientTokenId":
		say = "Access Key 不正確，或已經被停用、刪除"
		if kind == "aws" {
			say += "。金鑰確定沒錯時，請檢查這個區域有沒有在 AWS 帳戶啟用"
		}
	case "SignatureDoesNotMatch":
		say = "Secret Key 不正確，請重新貼上"
		if kind == "r2" {
			say += "。R2 要用 Secret Access Key，不是 API token 的值"
		}
	case "Unauthorized":
		say = "金鑰不正確，或已經過期"
	case "ExpiredToken", "InvalidToken":
		say = "金鑰已經過期，或是需要額外權杖的臨時金鑰。請建立長期使用的金鑰"
	case "AccessDenied", "AllAccessDisabled", "Forbidden":
		say = "這組金鑰沒有權限列出儲存桶。只開放給特定儲存桶的金鑰都是這樣，請直接填儲存桶名稱"
		if bucket != "" {
			say = "這組金鑰沒有權限使用「" + bucket + "」，請到服務商那裡檢查金鑰的權限"
		}
	case "NotEntitled":
		say = "這個 Cloudflare 帳戶還沒有開通 R2"
	case "AuthorizationHeaderMalformed", "PermanentRedirect", "IllegalLocationConstraintException", "BucketRegionError", "InvalidRegion":
		say = "區域不對"
		if m := reS3Want.FindStringSubmatch(t); m != nil {
			say += "，應該是 " + m[1]
		}
	case "NoSuchBucket":
		say = "找不到儲存桶"
	case "InvalidBucketName":
		say = "儲存桶名稱不正確，只能用小寫英文、數字、- 和 ."
	case "RequestTimeTooSkewed":
		say = "NAS 的時間不準，請到「設定」校正時間"
	case "InvalidArgument":
		if has("access key has length") {
			say = "Access Key 的長度不對，請確認貼上的是 Access Key ID，不是 API token"
		}
	case "SlowDown", "TooManyRequests", "ServiceUnavailable", "InternalError":
		say = "服務商目前忙碌，請稍後再試"
	}
	switch {
	case say != "":
	case has("directory not found"):
		say = "找不到「" + bucket + "」，請檢查名稱"
		if kind == "r2" {
			say += "，以及進階選項的轄區"
		}
	case has("no such host"):
		say = "找不到這個網址，請檢查端點網址，以及 NAS 能不能上網"
		if kind == "aws" {
			say = "找不到這個區域的伺服器，請檢查區域代碼，以及 NAS 能不能上網"
		} else if kind == "vultr" {
			say = "找不到這個機房的伺服器，請檢查機房代碼，以及 NAS 能不能上網"
		}
	case has("handshake failure") && kind == "r2":
		say = "Cloudflare 不認得這個網址，請檢查帳戶 ID 和轄區"
	case has("gave HTTP response to HTTPS client"):
		say = "這個端點不是 HTTPS，請把網址開頭改成 http://"
	case has("HTTP request to an HTTPS server"):
		say = "這個端點要用 HTTPS，請把網址開頭改成 https://"
	case has("x509:", "certificate"):
		say = "端點的 HTTPS 憑證不受信任"
	case has("connection refused"):
		say = "對方拒絕連線，請檢查端點網址和連接埠"
	case has("執行逾時", "i/o timeout", "deadline exceeded", "Client.Timeout", "network is unreachable", "no route to host"):
		say = "連不上，對方沒有回應。請檢查網址，以及 NAS 能不能上網"
	default:
		return err
	}
	if code != "" {
		say += "（" + code + "）"
	}
	return errors.New(say)
}

// listRemote lists the folders at a place, "" as config when the environment says all.
func listRemote(o cmdOpt, conf, at string) ([]map[string]any, error) {
	o.Timeout = 45 * time.Second
	out, err := runOpt(o, "rclone", "--config", conf, "--contimeout", "10s", "--retries", "1", "--low-level-retries", "2", "lsjson", "--dirs-only", at)
	if err != nil {
		return nil, err
	}
	r := []map[string]any{}
	return r, json.Unmarshal([]byte(out), &r)
}
