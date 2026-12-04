package secrets_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"glassbox/lib/secrets"
)

// TestAWSAdapterWireFormat points the real SDK client at a local httptest server (never AWS).
func TestAWSAdapterWireFormat(t *testing.T) {
	var targets []string
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		targets = append(targets, r.Header.Get("X-Amz-Target"))
		bodies = append(bodies, m)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		switch m["SecretId"] {
		case "denied":
			w.WriteHeader(400)
			io.WriteString(w, `{"__type":"AccessDeniedException","message":"not allowed"}`)
		case "binary":
			io.WriteString(w, `{"Name":"binary","SecretBinary":"AQID"}`)
		default:
			io.WriteString(w, `{"Name":"x","SecretString":"s3cret\n","VersionStages":["AWSCURRENT"]}`)
		}
	}))
	defer srv.Close()
	st := secrets.NewAWSFromConfig(aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("AKIATEST", "test-secret", "")},
		func(o *secretsmanager.Options) { o.BaseEndpoint = aws.String(srv.URL) })
	ctx := context.Background()
	v, err := st.GetSecretString(ctx, "arn:aws:secretsmanager:eu-west-1:111122223333:secret:glassbox/internal-token-AbCdEf")
	if err != nil || v != "s3cret\n" {
		t.Fatalf("%q %v", v, err)
	}
	if targets[0] != "secretsmanager.GetSecretValue" || bodies[0]["SecretId"] == nil {
		t.Fatalf("request: %v %v", targets, bodies)
	}
	if _, has := bodies[0]["VersionStage"]; has {
		t.Fatal("must not pin a version stage (AWSCURRENT is the default)")
	}
	if _, err := st.GetSecretString(ctx, "denied"); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("access denied not propagated: %v", err)
	}
	if _, err := st.GetSecretString(ctx, "binary"); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("binary secret accepted: %v", err)
	}
}
