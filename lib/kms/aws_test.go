package kms_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awskms "github.com/aws/aws-sdk-go-v2/service/kms"

	"glassbox/lib/kms"
)

// TestAWSAdapterWireFormat points the real SDK client at a local httptest server (never AWS) and
// checks the identifiers and fields it puts on the wire for each call we make.
func TestAWSAdapterWireFormat(t *testing.T) {
	type seen struct {
		target string
		body   map[string]any
	}
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		target := strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "TrentService.")
		got = append(got, seen{target, m})
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		switch target {
		case "Sign":
			if m["KeyId"] == "alias/denied" {
				w.WriteHeader(400)
				io.WriteString(w, `{"__type":"AccessDeniedException","message":"not allowed"}`)
				return
			}
			io.WriteString(w, `{"Signature":"`+base64.StdEncoding.EncodeToString([]byte("sig"))+`"}`)
		case "GetPublicKey":
			io.WriteString(w, `{"KeyId":"arn:aws:kms:r:1:key/x","KeySpec":"ECC_NIST_EDWARDS25519","KeyUsage":"SIGN_VERIFY","SigningAlgorithms":["ED25519_SHA_512"],"PublicKey":"`+base64.StdEncoding.EncodeToString([]byte{1, 2, 3})+`"}`)
		case "Decrypt":
			io.WriteString(w, `{"Plaintext":"`+base64.StdEncoding.EncodeToString([]byte("plain"))+`"}`)
		case "GenerateDataKey":
			io.WriteString(w, `{"Plaintext":"`+base64.StdEncoding.EncodeToString([]byte("pt"))+`","CiphertextBlob":"`+base64.StdEncoding.EncodeToString([]byte("ct"))+`"}`)
		}
	}))
	defer srv.Close()
	c := kms.NewAWSFromConfig(aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("AKIATEST", "test-secret", "")},
		func(o *awskms.Options) { o.BaseEndpoint = aws.String(srv.URL) })
	ctx := context.Background()

	sig, err := c.Sign(ctx, kms.SignInput{KeyID: "alias/x", Algorithm: kms.AlgEd25519SHA512, MessageType: kms.MessageRaw, Message: []byte("m")})
	if err != nil || string(sig) != "sig" {
		t.Fatalf("sign: %q %v", sig, err)
	}
	info, err := c.GetPublicKey(ctx, "alias/x")
	if err != nil || info.KeySpec != kms.SpecEd25519 || info.KeyUsage != kms.UsageSignVerify || len(info.SPKI) != 3 || info.SigningAlgorithms[0] != kms.AlgEd25519SHA512 {
		t.Fatalf("getpublickey: %+v %v", info, err)
	}
	pt, err := c.Decrypt(ctx, "alias/v", []byte("ct"), map[string]string{"app": "glassbox", "purpose": "vault"})
	if err != nil || string(pt) != "plain" {
		t.Fatalf("decrypt: %v", err)
	}
	p, ct, err := c.GenerateDataKey(ctx, "alias/v", 32, map[string]string{"app": "glassbox"})
	if err != nil || string(p) != "pt" || string(ct) != "ct" {
		t.Fatalf("generate: %v", err)
	}
	if _, err := c.Sign(ctx, kms.SignInput{KeyID: "alias/denied", Algorithm: kms.AlgEd25519SHA512, MessageType: kms.MessageRaw, Message: []byte("m")}); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("access denied not propagated: %v", err)
	}

	want := []struct {
		target string
		check  func(m map[string]any) bool
	}{
		{"Sign", func(m map[string]any) bool {
			return m["KeyId"] == "alias/x" && m["MessageType"] == "RAW" && m["SigningAlgorithm"] == "ED25519_SHA_512" && m["Message"] == base64.StdEncoding.EncodeToString([]byte("m"))
		}},
		{"GetPublicKey", func(m map[string]any) bool { return m["KeyId"] == "alias/x" }},
		{"Decrypt", func(m map[string]any) bool {
			ec, _ := m["EncryptionContext"].(map[string]any)
			return m["KeyId"] == "alias/v" && ec["app"] == "glassbox" && ec["purpose"] == "vault"
		}},
		{"GenerateDataKey", func(m map[string]any) bool { return m["KeyId"] == "alias/v" && m["NumberOfBytes"] == float64(32) }},
	}
	for i, w := range want {
		if got[i].target != w.target || !w.check(got[i].body) {
			t.Errorf("request %d: %s %v", i, got[i].target, got[i].body)
		}
	}
}
