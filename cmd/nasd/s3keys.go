package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// What a key may do beyond its own buckets is written as a policy on the
// buckets, in statements of our own. Other statements in it are left alone.

func (c *S3Conf) key(access string) *S3Key {
	for i := range c.Keys {
		if c.Keys[i].Access == access {
			return &c.Keys[i]
		}
	}
	return nil
}

const sidRO, sidRW = "nasReadOnly", "nasReadWrite"

var s3Read = []string{"s3:GetObject", "s3:GetObjectVersion", "s3:GetObjectAttributes", "s3:GetObjectTagging", "s3:ListBucket", "s3:ListBucketVersions"}
var s3Write = append(slices.Clone(s3Read), "s3:PutObject", "s3:PutObjectTagging", "s3:DeleteObjectTagging", "s3:DeleteObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts", "s3:ListBucketMultipartUploads")

// bucketPolicy puts our statements into the policy that a bucket has. It
// returns "" when nothing is left.
func bucketPolicy(old, bucket string, keys []S3Key) (string, error) {
	p := map[string]any{}
	if strings.TrimSpace(old) != "" {
		if err := json.Unmarshal([]byte(old), &p); err != nil {
			return "", err
		}
	}
	st, _ := p["Statement"].([]any)
	st = slices.DeleteFunc(slices.Clone(st), func(x any) bool {
		m, _ := x.(map[string]any)
		return m["Sid"] == sidRO || m["Sid"] == sidRW
	})
	for _, x := range []struct {
		sid, right string
		acts       []string
	}{{sidRO, "ro", s3Read}, {sidRW, "rw", s3Write}} {
		who := []string{}
		for _, k := range keys {
			if !k.Off && k.Buckets[bucket] == x.right {
				who = append(who, k.Access)
			}
		}
		if len(who) > 0 {
			st = append(st, map[string]any{"Sid": x.sid, "Effect": "Allow", "Principal": map[string]any{"AWS": who}, "Action": x.acts,
				"Resource": []string{"arn:aws:s3:::" + bucket, "arn:aws:s3:::" + bucket + "/*"}})
		}
	}
	if len(st) == 0 {
		return "", nil
	}
	p["Statement"] = st
	if p["Version"] == nil {
		p["Version"] = "2012-10-17"
	}
	b, err := json.Marshal(p)
	return string(b), err
}

// s3Call talks to the S3 server as its root. The secret goes in over stdin,
// so that no other process sees it.
func s3Call(method, path, body string) (code string, out string, err error) {
	c := view().S3
	scheme := "http"
	if c.TLS {
		scheme = "https"
	}
	f := fmt.Sprintf("user = \"%s:%s\"\naws-sigv4 = \"aws:amz:%s:s3\"\nurl = \"%s://127.0.0.1:%d/%s\"\nrequest = \"%s\"\n", c.RootAccess, c.RootSecret, c.Region, scheme, c.Port, path, method)
	if body != "" {
		f += "header = \"Content-Type: application/json\"\ndata-binary = \"" + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(body) + "\"\n"
	}
	o, err := runOpt(cmdOpt{Timeout: 30 * time.Second, Stdin: f}, "curl", "-q", "-sS", "-k", "--noproxy", "127.0.0.1", "-w", "\n%{http_code}", "-K", "-")
	if err != nil {
		return "", "", err
	}
	o = strings.TrimSpace(o)
	i := strings.LastIndex(o, "\n")
	return o[i+1:], o[:max(i, 0)], nil
}

func applyBucket(bucket string, keys []S3Key) error {
	code, old, err := s3Call("GET", bucket+"?policy", "")
	switch {
	case err != nil:
		return err
	case code == "404" && strings.Contains(old, "NoSuchBucketPolicy"):
		old = ""
	case code == "404":
		return nil // the bucket is gone
	case code != "200":
		return errors.New("讀不到儲存桶「" + bucket + "」的權限：" + code)
	}
	p, err := bucketPolicy(old, bucket, keys)
	if err != nil {
		return err
	}
	if p == "" && old == "" {
		return nil
	}
	method := "PUT"
	if p == "" {
		method = "DELETE"
	}
	code, out, err := s3Call(method, bucket+"?policy", p)
	if err == nil && !strings.HasPrefix(code, "2") {
		err = errors.New("儲存桶「" + bucket + "」的權限沒有更新：" + out)
	}
	return err
}

// setS3Grants gives a key these rights and takes away the others.
func setS3Grants(access string, want map[string]string) error {
	return changeS3Key(access, func(k *S3Key) { k.Buckets = want })
}

// changeS3Key updates the buckets first. When one of them fails, nothing is
// saved, and the next try does all of them again.
func changeS3Key(access string, f func(*S3Key)) error {
	s := view()
	keys := slices.Clone(s.S3.Keys)
	i := slices.IndexFunc(keys, func(k S3Key) bool { return k.Access == access })
	if i < 0 {
		return errors.New("找不到金鑰")
	}
	old := keys[i]
	f(&keys[i])
	names := map[string]bool{}
	for b := range old.Buckets {
		names[b] = true
	}
	for b := range keys[i].Buckets {
		names[b] = true
	}
	for b := range names {
		if err := applyBucket(b, keys); err != nil {
			return err
		}
	}
	return update(func(s *State) error {
		if k := s.S3.key(access); k != nil {
			*k = keys[i]
		}
		return nil
	})
}

func editS3Key(q S3Key) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	k := s.S3.key(q.Access)
	if k == nil {
		return errors.New("找不到金鑰")
	}
	if err := oneLine("說明", q.Note); err != nil {
		return err
	}
	if q.Until != 0 && q.Until < time.Now().Unix() && !q.Off {
		return errors.New("到期日已經過了")
	}
	bs, err := listBuckets()
	if err != nil {
		return err
	}
	want := map[string]string{}
	for b, r := range q.Buckets {
		if r != "ro" && r != "rw" {
			return errors.New("權限不正確")
		}
		if slices.ContainsFunc(bs, func(x Bucket) bool { return x.Name == b && x.Owner != q.Access }) {
			want[b] = r
		}
	}
	if q.Off != k.Off {
		if err := switchS3Key(*k, q.Off); err != nil {
			return err
		}
	}
	return changeS3Key(q.Access, func(k *S3Key) { k.Buckets, k.Until, k.Note = want, q.Until, strings.TrimSpace(q.Note) })
}

// switchS3Key takes a key from the S3 server, or gives it back. While it is
// off its secret is kept here, since nobody can type it in again.
func switchS3Key(k S3Key, off bool) error {
	if off {
		secret, err := s3Secret(k.Access)
		if err != nil {
			return err
		}
		if err := changeS3Key(k.Access, func(k *S3Key) { k.Off, k.Secret = true, secret }); err != nil {
			return err
		}
		if _, err := s3Admin("delete-user", "--access", k.Access); err != nil {
			changeS3Key(k.Access, func(k *S3Key) { k.Off, k.Secret = false, "" })
			return err
		}
		return nil
	}
	u, err := findUser(k.User)
	if err != nil {
		return err
	}
	if _, err := s3Admin("create-user", "--access", k.Access, "--secret", k.Secret, "--role", k.Role, "--user-id", u.Uid, "--group-id", u.Gid); err != nil {
		return err
	}
	return changeS3Key(k.Access, func(k *S3Key) { k.Off, k.Secret = false, "" })
}

func s3Secret(access string) (string, error) {
	b, err := os.ReadFile(filepath.Join(stateDir, "s3iam", "users.json"))
	if err != nil {
		return "", err
	}
	var x struct {
		AccessAccounts map[string]struct{ Secret string }
	}
	if err := json.Unmarshal(b, &x); err != nil {
		return "", err
	}
	if s := x.AccessAccounts[access].Secret; s != "" {
		return s, nil
	}
	return "", errors.New("S3 服務沒有這組金鑰")
}

func ownBucket(name, owner string) error {
	opMu.Lock()
	defer opMu.Unlock()
	s := view()
	if k := s.S3.key(owner); k == nil || k.Off {
		return errors.New("請選擇一組可用的金鑰")
	}
	if !reBucket.MatchString(name) {
		return errors.New("儲存桶名稱不正確")
	}
	_, err := s3Admin("change-bucket-owner", "--bucket", name, "--owner", owner)
	return err
}

// ---- failed logins ----

// The S3 server reports every request here as JSON. Its log file would not do:
// names in a request may hold line breaks, and so fake a line of the log.
const s3LogAddr = "127.0.0.1:5519"

type s3Request struct {
	RemoteIP  string
	ErrorCode string
}

func s3LoginFail(r s3Request) string {
	if r.ErrorCode != "InvalidAccessKeyId" && r.ErrorCode != "SignatureDoesNotMatch" {
		return ""
	}
	if ip, err := netip.ParseAddr(r.RemoteIP); err == nil {
		return ip.String()
	}
	return ""
}

func s3Loop() {
	go func() {
		srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: time.Minute, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
			if k := view().S3.LogKey; k == "" || r.URL.Path != "/"+k {
				return
			}
			var x s3Request
			if json.NewDecoder(io.LimitReader(r.Body, 1<<18)).Decode(&x) == nil {
				if ip := s3LoginFail(x); ip != "" {
					guardAddr(ip, "S3")
				}
			}
		})}
		for {
			if l, err := net.Listen("tcp", s3LogAddr); err == nil {
				srv.Serve(l)
			}
			time.Sleep(5 * time.Second)
		}
	}()
	for {
		time.Sleep(30 * time.Second)
		s := view()
		if !s.S3.Enabled {
			continue
		}
		for _, k := range s.S3.Keys {
			if k.Until == 0 || k.Off || time.Now().Unix() < k.Until {
				continue
			}
			opMu.Lock()
			err := switchS3Key(k, true)
			opMu.Unlock()
			if err != nil {
				alert("s3key-"+k.Access, "off", "error", "S3 金鑰 "+k.Access+" 已到期，但沒有停用成功，會再試一次："+err.Error())
			} else {
				event("info", "S3 金鑰 "+k.Access+"（"+k.User+"）已到期並停用")
			}
		}
	}
}
