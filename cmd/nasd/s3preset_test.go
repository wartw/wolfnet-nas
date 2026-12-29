package main

import (
	"errors"
	"maps"
	"strings"
	"testing"
)

const testAccount = "0123456789abcdef0123456789abcdef"

func TestS3Fill(t *testing.T) {
	r2 := func(host string) map[string]string {
		return map[string]string{"provider": "Cloudflare", "region": "auto", "endpoint": "https://" + host + ".r2.cloudflarestorage.com", "no_check_bucket": "true"}
	}
	vultr := func(c string) map[string]string {
		return map[string]string{"provider": "Other", "endpoint": "https://" + c + ".vultrobjects.com", "no_check_bucket": "true"}
	}
	aws := func(r string) map[string]string {
		return map[string]string{"provider": "AWS", "region": r, "no_check_bucket": "true"}
	}
	for _, x := range []struct {
		preset string
		in     map[string]string
		want   map[string]string // nil: refused
	}{
		{"aws", map[string]string{"region": "ap-east-2"}, aws("ap-east-2")},
		{"aws", map[string]string{"region": " EU-West-1 "}, aws("eu-west-1")},
		{"aws", map[string]string{"region": "eusc-de-east-1"}, aws("eusc-de-east-1")},
		{"aws", map[string]string{"region": "us-gov-west-1"}, aws("us-gov-west-1")},
		{"aws", map[string]string{}, nil},
		{"aws", map[string]string{"region": "tokyo"}, nil},
		{"aws", map[string]string{"region": "ap-east-2.evil.example/"}, nil},
		{"aws", map[string]string{"region": "ap-east-2\nendpoint = x"}, nil},
		{"r2", map[string]string{"account": testAccount}, r2(testAccount)},
		{"r2", map[string]string{"account": strings.ToUpper(testAccount), "jurisdiction": "eu"}, r2(testAccount + ".eu")},
		{"r2", map[string]string{"account": "https://" + testAccount + ".r2.cloudflarestorage.com"}, r2(testAccount)},
		{"r2", map[string]string{"account": " https://" + testAccount + ".eu.r2.cloudflarestorage.com/photos/ "}, r2(testAccount + ".eu")},
		{"r2", map[string]string{"account": testAccount + ".us.r2.cloudflarestorage.com", "jurisdiction": "eu"}, r2(testAccount + ".us")},
		{"r2", map[string]string{"account": "https://dash.cloudflare.com/" + testAccount + "/r2/overview"}, r2(testAccount)},
		{"r2", map[string]string{"account": testAccount[:31]}, nil},
		{"r2", map[string]string{"account": testAccount + "0"}, nil},
		{"r2", map[string]string{}, nil},
		{"r2", map[string]string{"account": testAccount, "access_key_id": testAccount}, nil},
		{"r2", map[string]string{"account": testAccount, "jurisdiction": "mars"}, nil},
		{"r2", map[string]string{"account": testAccount + ".mars.r2.cloudflarestorage.com"}, nil},
		{"vultr", map[string]string{"site": "sgp1"}, vultr("sgp1")},
		{"vultr", map[string]string{"site": "https://EWR2.vultrobjects.com/"}, vultr("ewr2")},
		{"vultr", map[string]string{"site": "photos.ams1.vultrobjects.com"}, vultr("ams1")},
		{"vultr", map[string]string{"site": "fra12"}, vultr("fra12")},
		{"vultr", map[string]string{"site": "sgp"}, nil},
		{"vultr", map[string]string{"site": "sgp1.example.com"}, nil},
		{"vultr", map[string]string{}, nil},
		{"nope", map[string]string{}, nil},
	} {
		got, err := s3Fill(x.preset, x.in)
		if (err != nil) != (x.want == nil) || !maps.Equal(got, x.want) {
			t.Errorf("%s %v: got %v, %v", x.preset, x.in, got, err)
		}
	}
}

// Everything on the lists must pass its own check and come back as it was chosen.
func TestS3Lists(t *testing.T) {
	for _, p := range s3Presets {
		seen := map[string]bool{}
		for _, x := range p.Places {
			out, err := s3Fill(p.ID, map[string]string{p.Key: x.ID})
			if err != nil || seen[x.ID] || x.Name == "" {
				t.Errorf("%s %s: %v", p.ID, x.ID, err)
				continue
			}
			seen[x.ID] = true
			if in := s3Show(out); in["preset"] != p.ID || in[p.Key] != x.ID {
				t.Errorf("%s %s comes back as %v", p.ID, x.ID, in)
			}
		}
		for _, a := range p.Areas {
			out, err := s3Fill(p.ID, map[string]string{p.Key: testAccount, "jurisdiction": a.ID})
			if in := s3Show(out); err != nil || in["preset"] != p.ID || in[p.Key] != testAccount || in["jurisdiction"] != a.ID {
				t.Errorf("%s %q: %v %v", p.ID, a.ID, in, err)
			}
		}
	}
}

// A connection from before the templates: shown with one only when saving it again would change nothing that it says.
func TestS3Show(t *testing.T) {
	r2 := "https://" + testAccount + ".r2.cloudflarestorage.com"
	for _, x := range []struct {
		p    map[string]string
		want string
	}{
		{map[string]string{"provider": "AWS", "region": "ap-northeast-1"}, "aws"},
		{map[string]string{"provider": "AWS", "region": "xx-new-1"}, "aws"}, // not on the list
		{map[string]string{"provider": "AWS"}, "other"},
		{map[string]string{"provider": "AWS", "region": "AP-northeast-1"}, "other"},
		{map[string]string{"provider": "AWS", "region": "ap-northeast-1", "endpoint": "https://s3.ap-northeast-1.amazonaws.com"}, "other"},
		{map[string]string{"provider": "Cloudflare", "region": "auto", "endpoint": r2}, "r2"},
		{map[string]string{"provider": "Cloudflare", "region": "auto", "endpoint": r2 + "/"}, "other"},
		{map[string]string{"provider": "Cloudflare", "endpoint": r2}, "other"},
		{map[string]string{"provider": "Other", "region": "auto", "endpoint": r2}, "other"},
		{map[string]string{"provider": "Other", "endpoint": "https://sgp1.vultrobjects.com"}, "vultr"},
		{map[string]string{"provider": "Other", "endpoint": "https://sgp1.vultrobjects.com", "region": "sgp1"}, "other"},
		{map[string]string{"provider": "Other", "endpoint": "http://sgp1.vultrobjects.com"}, "other"},
		{map[string]string{"provider": "Minio", "endpoint": "http://192.0.2.7:9000", "region": "us-east-1"}, "other"},
		{map[string]string{}, "other"},
	} {
		x.p["access_key_id"], x.p["secret_access_key"] = "a", "s"
		before := maps.Clone(x.p)
		in := s3Show(x.p)
		if in["preset"] != x.want || !maps.Equal(before, x.p) {
			t.Errorf("%v: %v", x.p, in)
			continue
		}
		if x.want == "other" {
			continue
		}
		in["access_key_id"] = "a" // as the page sends it, with the secret left empty
		out, err := remoteParams(Remote{Type: "s3", Params: in}, &Remote{Type: "s3", Params: x.p})
		if out["no_check_bucket"] != "true" {
			t.Errorf("%v: rclone would create the bucket", out)
		}
		delete(out, "no_check_bucket")
		if err != nil || !maps.Equal(out, before) {
			t.Errorf("%v changed to %v, %v", before, out, err)
		}
	}
}

func TestS3ByHand(t *testing.T) {
	s3Providers = []map[string]string{{"id": "AWS"}, {"id": "Minio"}, {"id": "Other"}}
	defer func() { s3Providers = nil }()
	old := &Remote{Type: "s3", Params: map[string]string{"provider": "Gone", "endpoint": "s3.example.com", "access_key_id": "a", "secret_access_key": "s"}}
	for _, x := range []struct {
		in  map[string]string
		old *Remote
		bad string
	}{
		{map[string]string{"provider": "Other", "endpoint": "http://127.0.0.1:7070", "region": "us-east-1", "access_key_id": "a", "secret_access_key": "s"}, nil, ""},
		{map[string]string{"preset": "other", "provider": "Minio", "endpoint": "minio.example.com:9000", "access_key_id": "a", "secret_access_key": "s"}, nil, ""},
		{map[string]string{"provider": "AWS", "access_key_id": "a", "secret_access_key": "s"}, nil, ""},
		{map[string]string{"provider": "Gone", "endpoint": "s3.example.com", "access_key_id": "a"}, old, ""},
		{map[string]string{"provider": "Gone", "endpoint": "s3.example.com", "access_key_id": "a", "secret_access_key": "s"}, nil, "不支援的服務商"},
		{map[string]string{"provider": "Other", "access_key_id": "a", "secret_access_key": "s"}, nil, "端點"},
		{map[string]string{"provider": "Other", "endpoint": "ftp://x", "access_key_id": "a", "secret_access_key": "s"}, nil, "端點"},
		{map[string]string{"provider": "Other", "endpoint": "https://a b", "access_key_id": "a", "secret_access_key": "s"}, nil, "端點"},
		{map[string]string{"provider": "Other", "endpoint": "https://x.example\nregion = y", "access_key_id": "a", "secret_access_key": "s"}, nil, "端點"},
		{map[string]string{"provider": "Other", "endpoint": "https://x.example", "access_key_id": "a"}, nil, "Secret Key"},
		{map[string]string{"provider": "Other", "endpoint": "https://x.example", "secret_access_key": "s"}, nil, "Access Key"},
		{map[string]string{"preset": "aws", "region": "ap-east-2", "access_key_id": "a"}, old, "換了服務商"},
		{map[string]string{"access_key_id": "a", "secret_access_key": "s"}, nil, "服務商"},
	} {
		p, err := remoteParams(Remote{Type: "s3", Params: x.in}, x.old)
		if (err != nil) != (x.bad != "") || err != nil && !strings.Contains(err.Error(), x.bad) {
			t.Errorf("%v: %v", x.in, err)
		}
		if err == nil && (p["preset"] != "" || p["secret_access_key"] != "s") {
			t.Errorf("%v: stored %v", x.in, p)
		}
	}
	p, _ := remoteParams(Remote{Type: "s3", Params: map[string]string{"provider": "Other", "endpoint": "https://x.example", "access_key_id": "a", "secret_access_key": "s", "no_check_bucket": "x\ny", "env_auth": "true"}}, nil)
	if len(p) != 4 {
		t.Errorf("stored more than the fields: %v", p)
	}
}

func TestS3Error(t *testing.T) {
	aws := map[string]string{"provider": "AWS", "region": "ap-east-2"}
	r2, _ := s3Fill("r2", map[string]string{"account": testAccount})
	hand := map[string]string{"provider": "Other", "endpoint": "https://x.example"}
	pre := "rclone 失敗（exit status 1）：[\n2026/12/29 17:17:24 NOTICE: Failed to lsjson with 2 errors: last error was: error in ListJSON: "
	for _, x := range []struct {
		p            map[string]string
		bucket, text string
		want         []string
	}{
		{hand, "", "operation error S3: ListBuckets, https response error StatusCode: 403, RequestID: x, api error InvalidAccessKeyId: The AWS Access Key Id you provided does not exist in our records.", []string{"Access Key 不正確", "InvalidAccessKeyId"}},
		{aws, "", "api error InvalidAccessKeyId: x", []string{"有沒有在 AWS 帳戶啟用"}},
		{hand, "", "api error SignatureDoesNotMatch: x", []string{"Secret Key 不正確"}},
		{r2, "", "api error SignatureDoesNotMatch: x", []string{"不是 API token"}},
		{r2, "", "api error Unauthorized: Unauthorized", []string{"金鑰不正確"}},
		{hand, "", "api error AuthorizationHeaderMalformed: The authorization header is malformed; the region 'ap-east-2' is wrong; expecting 'us-east-1'", []string{"區域不對，應該是 us-east-1"}},
		{hand, "photos", "api error AccessDenied: Access Denied.", []string{"沒有權限使用「photos」"}},
		{hand, "photos", "directory not found", []string{"找不到「photos」"}},
		{r2, "photos", "directory not found", []string{"轄區"}},
		{aws, "", `Get "https://s3.xx-nope-1.amazonaws.com/?x-id=ListBuckets": dial tcp: lookup s3.xx-nope-1.amazonaws.com: no such host`, []string{"區域代碼"}},
		{hand, "", `dial tcp: lookup x.example: no such host`, []string{"端點網址"}},
		{r2, "", `remote error: tls: handshake failure`, []string{"帳戶 ID"}},
		{hand, "", "http: server gave HTTP response to HTTPS client", []string{"http://"}},
		{hand, "", "dial tcp 127.0.0.1:1: connect: connection refused", []string{"拒絕連線"}},
		{hand, "", "tls: failed to verify certificate: x509: certificate signed by unknown authority", []string{"憑證"}},
	} {
		got := s3Error(x.p, x.bucket, errors.New(pre+x.text)).Error()
		for _, w := range x.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", x.text, got, w)
			}
		}
		if strings.Contains(got, "rclone") {
			t.Errorf("not in plain words: %s", got)
		}
	}
	if e := errors.New("rclone 失敗：something new"); s3Error(hand, "", e) != e {
		t.Error("an unknown error must be shown as it is")
	}
	r, err := s3Result(aws, "", 0, errors.New("api error AccessDenied: Access Denied"))
	if err != nil || !r.OK || !r.Limited {
		t.Error("a key for some buckets only is a good key", r, err)
	}
	if _, err := s3Result(aws, "photos", 0, errors.New("api error AccessDenied: Access Denied")); err == nil {
		t.Error("a bucket that is not allowed must fail")
	}
}

func TestS3Rclone(t *testing.T) {
	p, err := remoteParams(Remote{Type: "s3", Params: map[string]string{"preset": "r2", "account": testAccount, "access_key_id": "a", "secret_access_key": "s"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "[r1]\ntype = s3\naccess_key_id = a\nendpoint = https://" + testAccount + ".r2.cloudflarestorage.com\nno_check_bucket = true\nprovider = Cloudflare\nregion = auto\nsecret_access_key = s\n\n"
	if got := rcloneText([]Remote{{ID: "r1", Type: "s3", Params: p}}, nil); got != want {
		t.Error(got)
	}
}
