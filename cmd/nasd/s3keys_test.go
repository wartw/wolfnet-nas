package main

import (
	"strings"
	"testing"
)

func TestBucketPolicy(t *testing.T) {
	keys := []S3Key{{Access: "A", Buckets: map[string]string{"one": "ro"}}, {Access: "B", Buckets: map[string]string{"one": "rw"}}, {Access: "C", Off: true, Buckets: map[string]string{"one": "rw"}}}
	p, err := bucketPolicy(`{"Statement":[{"Sid":"mine","Effect":"Allow"},{"Sid":"nasReadWrite","Effect":"Allow","Principal":{"AWS":["C"]}}]}`, "one", keys)
	if err != nil || !strings.Contains(p, `"mine"`) || !strings.Contains(p, `["A"]`) || !strings.Contains(p, `["B"]`) || strings.Contains(p, `"C"`) {
		t.Fatal(p, err)
	}
	if p, _ := bucketPolicy(p, "one", nil); strings.Contains(p, "nasRead") || !strings.Contains(p, "mine") {
		t.Fatal(p)
	}
	if p, _ := bucketPolicy("", "two", keys); p != "" {
		t.Fatal(p)
	}
}

func TestS3LoginFail(t *testing.T) {
	for r, want := range map[s3Request]string{
		{"203.0.113.9", "InvalidAccessKeyId"}: "203.0.113.9", {"203.0.113.9", "SignatureDoesNotMatch"}: "203.0.113.9",
		{"203.0.113.9", "AccessDenied"}: "", {"203.0.113.9", ""}: "", {"x\n1", "InvalidAccessKeyId"}: "",
	} {
		if s3LoginFail(r) != want {
			t.Error(r)
		}
	}
}
