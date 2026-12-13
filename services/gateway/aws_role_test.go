package main

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	sesv2types "github.com/aws/aws-sdk-go-v2/service/sesv2/types"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	ststypes "github.com/aws/aws-sdk-go-v2/service/sts/types"
)

const testRoleARN = "arn:aws:iam::123456789012:role/glassbox-ses-sender"

type fakeSTS struct {
	mu    sync.Mutex
	calls []*sts.AssumeRoleInput
	err   error
}

func (f *fakeSTS) AssumeRole(_ context.Context, in *sts.AssumeRoleInput, _ ...func(*sts.Options)) (*sts.AssumeRoleOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in)
	if f.err != nil {
		return nil, f.err
	}
	exp := time.Now().Add(15 * time.Minute)
	return &sts.AssumeRoleOutput{Credentials: &ststypes.Credentials{
		AccessKeyId:     aws.String("ASIAFAKE"),
		SecretAccessKey: aws.String("fake-secret"),
		SessionToken:    aws.String("fake-token"),
		Expiration:      &exp,
	}}, nil
}

func awsTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv("AWS_REGION", "eu-west-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIASERVER")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "server-secret")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	t.Setenv("AWS_CONFIG_FILE", "/nonexistent")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "/nonexistent")
}

func mapEnv(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestSESConfigWithoutRoleUsesServerCredentials(t *testing.T) {
	awsTestEnv(t)
	f := &fakeSTS{}
	cfg, err := sesAWSConfig(context.Background(), mapEnv(nil), func(aws.Config) stscreds.AssumeRoleAPIClient { return f })
	if err != nil {
		t.Fatal(err)
	}
	creds, err := cfg.Credentials.Retrieve(context.Background())
	if err != nil || creds.AccessKeyID != "AKIASERVER" {
		t.Fatalf("%+v %v", creds, err)
	}
	if len(f.calls) != 0 || cfg.Region != "eu-west-1" {
		t.Fatalf("STS must not be called without a role; region %q, calls %d", cfg.Region, len(f.calls))
	}
}

func TestSESConfigAssumesTheOtherAccountsRole(t *testing.T) {
	awsTestEnv(t)
	f := &fakeSTS{}
	cfg, err := sesAWSConfig(context.Background(), mapEnv(map[string]string{
		"EMAIL_ASSUME_ROLE_ARN":         " " + testRoleARN + " ",
		"EMAIL_ASSUME_ROLE_EXTERNAL_ID": "ext-1",
		"EMAIL_AWS_REGION":              "us-east-1",
	}), func(aws.Config) stscreds.AssumeRoleAPIClient { return f })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Region != "us-east-1" {
		t.Fatalf("SES region %q", cfg.Region)
	}
	for i := 0; i < 3; i++ { // the cache must reuse one assumed session
		creds, err := cfg.Credentials.Retrieve(context.Background())
		if err != nil || creds.AccessKeyID != "ASIAFAKE" || creds.SessionToken != "fake-token" {
			t.Fatalf("%+v %v", creds, err)
		}
	}
	if len(f.calls) != 1 {
		t.Fatalf("expected one AssumeRole call, got %d", len(f.calls))
	}
	in := f.calls[0]
	if aws.ToString(in.RoleArn) != testRoleARN || aws.ToString(in.ExternalId) != "ext-1" ||
		aws.ToString(in.RoleSessionName) != awsRoleSessionPrefix+"email" {
		t.Fatalf("%+v", in)
	}
}

func TestSESConfigRoleWithoutExternalID(t *testing.T) {
	awsTestEnv(t)
	f := &fakeSTS{}
	cfg, err := sesAWSConfig(context.Background(), mapEnv(map[string]string{"EMAIL_ASSUME_ROLE_ARN": testRoleARN}),
		func(aws.Config) stscreds.AssumeRoleAPIClient { return f })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Credentials.Retrieve(context.Background()); err != nil {
		t.Fatal(err)
	}
	if f.calls[0].ExternalId != nil || cfg.Region != "eu-west-1" {
		t.Fatalf("%+v region %q", f.calls[0], cfg.Region)
	}
}

func TestSESConfigRefusesBadRoleSettings(t *testing.T) {
	awsTestEnv(t)
	noSTS := func(aws.Config) stscreds.AssumeRoleAPIClient { t.Fatal("STS must not be built"); return nil }
	for name, env := range map[string]map[string]string{
		"user, not role":    {"EMAIL_ASSUME_ROLE_ARN": "arn:aws:iam::123456789012:user/bob"},
		"short account id":  {"EMAIL_ASSUME_ROLE_ARN": "arn:aws:iam::1234:role/x"},
		"not an arn":        {"EMAIL_ASSUME_ROLE_ARN": "glassbox-ses-sender"},
		"role with newline": {"EMAIL_ASSUME_ROLE_ARN": "arn:aws:iam::123456789012:role/a\nb"},
		"external id alone": {"EMAIL_ASSUME_ROLE_EXTERNAL_ID": "ext-1"},
	} {
		if _, err := sesAWSConfig(context.Background(), mapEnv(env), noSTS); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, ok := range []string{
		"arn:aws:iam::123456789012:role/x",
		"arn:aws-us-gov:iam::123456789012:role/path/to/x",
		"arn:aws-cn:iam::123456789012:role/x.y_z+1=2,3@4-5",
	} {
		if !iamRoleARN.MatchString(ok) {
			t.Errorf("%s rejected", ok)
		}
	}
}

func TestSESConfigNeedsARegion(t *testing.T) {
	awsTestEnv(t)
	t.Setenv("AWS_REGION", "")
	_, err := sesAWSConfig(context.Background(), mapEnv(nil), func(aws.Config) stscreds.AssumeRoleAPIClient { return &fakeSTS{} })
	if err == nil || !strings.Contains(err.Error(), "AWS_REGION") {
		t.Fatalf("%v", err)
	}
}

func TestRefusedAssumeRoleSurfacesOnRetrieve(t *testing.T) {
	awsTestEnv(t)
	f := &fakeSTS{err: context.DeadlineExceeded}
	cfg, err := sesAWSConfig(context.Background(), mapEnv(map[string]string{"EMAIL_ASSUME_ROLE_ARN": testRoleARN}),
		func(aws.Config) stscreds.AssumeRoleAPIClient { return f })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.Credentials.Retrieve(context.Background()); err == nil {
		t.Fatal("a failed AssumeRole must be an error, not empty credentials")
	}
	checkChannelRole(context.Background(), cfg, "EMAIL_ASSUME_ROLE_ARN", testRoleARN) // must warn and return, never panic or stop the gateway
	checkChannelRole(context.Background(), cfg, "EMAIL_ASSUME_ROLE_ARN", "")          // no role: does nothing
}

func TestSNSConfigAssumesItsOwnRole(t *testing.T) {
	awsTestEnv(t)
	f := &fakeSTS{}
	cfg, err := snsAWSConfig(context.Background(), mapEnv(map[string]string{
		"SMS_ASSUME_ROLE_ARN":         testRoleARN,
		"SMS_ASSUME_ROLE_EXTERNAL_ID": "sms-ext",
		"SMS_AWS_REGION":              "eu-central-1",
	}), func(aws.Config) stscreds.AssumeRoleAPIClient { return f })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Region != "eu-central-1" {
		t.Fatalf("SNS region %q", cfg.Region)
	}
	creds, err := cfg.Credentials.Retrieve(context.Background())
	if err != nil || creds.AccessKeyID != "ASIAFAKE" {
		t.Fatalf("%+v %v", creds, err)
	}
	in := f.calls[0]
	if aws.ToString(in.RoleArn) != testRoleARN || aws.ToString(in.ExternalId) != "sms-ext" ||
		aws.ToString(in.RoleSessionName) != "glassbox-gateway-sms" {
		t.Fatalf("%+v", in)
	}
}

// The two channels are configured separately: email's role must not leak into texts, or the reverse.
func TestChannelRolesDoNotCrossOver(t *testing.T) {
	awsTestEnv(t)
	env := mapEnv(map[string]string{
		"EMAIL_ASSUME_ROLE_ARN": testRoleARN,
		"EMAIL_AWS_REGION":      "us-east-1",
	})
	f := &fakeSTS{}
	newSTS := func(aws.Config) stscreds.AssumeRoleAPIClient { return f }
	cfg, err := snsAWSConfig(context.Background(), env, newSTS)
	if err != nil {
		t.Fatal(err)
	}
	creds, err := cfg.Credentials.Retrieve(context.Background())
	if err != nil || creds.AccessKeyID != "AKIASERVER" || cfg.Region != "eu-west-1" || len(f.calls) != 0 {
		t.Fatalf("texts picked up the email settings: %+v region %q calls %d %v", creds, cfg.Region, len(f.calls), err)
	}
	sms := mapEnv(map[string]string{"SMS_ASSUME_ROLE_ARN": testRoleARN})
	cfg, err = sesAWSConfig(context.Background(), sms, newSTS)
	if err != nil {
		t.Fatal(err)
	}
	if creds, err = cfg.Credentials.Retrieve(context.Background()); err != nil || creds.AccessKeyID != "AKIASERVER" || len(f.calls) != 0 {
		t.Fatalf("email picked up the SMS role: %+v calls %d %v", creds, len(f.calls), err)
	}
}

func TestSNSConfigRefusesBadRoleSettings(t *testing.T) {
	awsTestEnv(t)
	noSTS := func(aws.Config) stscreds.AssumeRoleAPIClient { t.Fatal("STS must not be built"); return nil }
	for name, env := range map[string]map[string]string{
		"user, not role":    {"SMS_ASSUME_ROLE_ARN": "arn:aws:iam::123456789012:user/bob"},
		"not an arn":        {"SMS_ASSUME_ROLE_ARN": "sns-sender"},
		"external id alone": {"SMS_ASSUME_ROLE_EXTERNAL_ID": "x"},
	} {
		_, err := snsAWSConfig(context.Background(), mapEnv(env), noSTS)
		if err == nil || !strings.HasPrefix(err.Error(), "sms:") || !strings.Contains(err.Error(), "SMS_") {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Email's errors name email's variables.
	_, err := sesAWSConfig(context.Background(), mapEnv(map[string]string{"EMAIL_ASSUME_ROLE_ARN": "x"}), noSTS)
	if err == nil || !strings.HasPrefix(err.Error(), "email:") || !strings.Contains(err.Error(), "EMAIL_ASSUME_ROLE_ARN") {
		t.Fatal(err)
	}
}

// Through the real provider constructors: a bad role setting stops the gateway at start instead of sending nothing.
func TestProvidersRefuseBadRoleSettingsAtStart(t *testing.T) {
	awsTestEnv(t)
	if _, err := SMSSenderFromEnv(context.Background(), mapEnv(map[string]string{
		"SMS_PROVIDER": "aws-sns", "SMS_MAX_SEGMENTS": "3", "SMS_ASSUME_ROLE_ARN": "nope",
	})); err == nil || !strings.Contains(err.Error(), "SMS_ASSUME_ROLE_ARN") {
		t.Fatalf("%v", err)
	}
	if _, err := EmailSenderFromEnv(context.Background(), mapEnv(map[string]string{
		"EMAIL_PROVIDER": "aws-ses", "EMAIL_FROM": "a@example.org", "EMAIL_ASSUME_ROLE_ARN": "nope",
	})); err == nil || !strings.Contains(err.Error(), "EMAIL_ASSUME_ROLE_ARN") {
		t.Fatalf("%v", err)
	}
}

// signedBy records the headers of the request a real AWS client sent to a local stand-in endpoint.
func captureAWS(t *testing.T, body string) (*httptest.Server, func() http.Header) {
	t.Helper()
	var mu sync.Mutex
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = r.Header.Clone()
		mu.Unlock()
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, func() http.Header { mu.Lock(); defer mu.Unlock(); return got }
}

// The real SNS client, built from the channel config, signs with the borrowed credentials in the channel's region.
func TestSNSClientSignsWithAssumedRoleAndRegion(t *testing.T) {
	awsTestEnv(t)
	cfg, err := snsAWSConfig(context.Background(), mapEnv(map[string]string{
		"SMS_ASSUME_ROLE_ARN": testRoleARN, "SMS_AWS_REGION": "eu-central-1",
	}), func(aws.Config) stscreds.AssumeRoleAPIClient { return &fakeSTS{} })
	if err != nil {
		t.Fatal(err)
	}
	srv, headers := captureAWS(t, `<PublishResponse xmlns="http://sns.amazonaws.com/doc/2010-03-31/"><PublishResult><MessageId>m-1</MessageId></PublishResult></PublishResponse>`)
	c := sns.NewFromConfig(cfg, func(o *sns.Options) { o.BaseEndpoint = aws.String(srv.URL) })
	out, err := c.Publish(context.Background(), &sns.PublishInput{PhoneNumber: aws.String("+254700000000"), Message: aws.String("hi")})
	if err != nil || aws.ToString(out.MessageId) != "m-1" {
		t.Fatalf("%v %v", out, err)
	}
	h := headers()
	auth := h.Get("Authorization")
	if !strings.Contains(auth, "Credential=ASIAFAKE/") || !strings.Contains(auth, "/eu-central-1/sns/aws4_request") || h.Get("X-Amz-Security-Token") != "fake-token" {
		t.Fatalf("request not signed as the assumed role in the SNS region: %q token %q", auth, h.Get("X-Amz-Security-Token"))
	}
}

// The same for SES, and a channel without a role keeps signing with the server's own credentials.
func TestSESClientSignsWithAssumedRoleAndOwnCredentials(t *testing.T) {
	awsTestEnv(t)
	send := func(env map[string]string) string {
		cfg, err := sesAWSConfig(context.Background(), mapEnv(env), func(aws.Config) stscreds.AssumeRoleAPIClient { return &fakeSTS{} })
		if err != nil {
			t.Fatal(err)
		}
		srv, headers := captureAWS(t, `{"MessageId":"e-1"}`)
		c := sesv2.NewFromConfig(cfg, func(o *sesv2.Options) { o.BaseEndpoint = aws.String(srv.URL) })
		_, err = c.SendEmail(context.Background(), &sesv2.SendEmailInput{
			FromEmailAddress: aws.String("noreply@example.org"),
			Destination:      &sesv2types.Destination{ToAddresses: []string{"a@example.org"}},
			Content:          &sesv2types.EmailContent{Simple: &sesv2types.Message{Subject: &sesv2types.Content{Data: aws.String("s")}, Body: &sesv2types.Body{Text: &sesv2types.Content{Data: aws.String("b")}}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return headers().Get("Authorization")
	}
	if a := send(map[string]string{"EMAIL_ASSUME_ROLE_ARN": testRoleARN, "EMAIL_AWS_REGION": "us-east-1"}); !strings.Contains(a, "Credential=ASIAFAKE/") || !strings.Contains(a, "/us-east-1/ses/aws4_request") {
		t.Fatalf("assumed role not used: %q", a)
	}
	if a := send(nil); !strings.Contains(a, "Credential=AKIASERVER/") || !strings.Contains(a, "/eu-west-1/ses/aws4_request") {
		t.Fatalf("server credentials not used: %q", a)
	}
}

// The start-up warning names the right variable and never carries a credential.
func TestRoleWarningNamesTheChannel(t *testing.T) {
	awsTestEnv(t)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, v := range []string{"SMS", "EMAIL"} {
		cfg, err := channelAWSConfig(context.Background(), mapEnv(map[string]string{v + "_ASSUME_ROLE_ARN": testRoleARN}),
			v, func(aws.Config) stscreds.AssumeRoleAPIClient { return &fakeSTS{err: context.DeadlineExceeded} })
		if err != nil {
			t.Fatal(err)
		}
		checkChannelRole(context.Background(), cfg, v+"_ASSUME_ROLE_ARN", testRoleARN)
		want := strings.ToLower(v) + ": cannot assume " + v + "_ASSUME_ROLE_ARN"
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("missing %q in %q", want, buf.String())
		}
	}
	if strings.Contains(buf.String(), "server-secret") || strings.Contains(buf.String(), "fake-secret") {
		t.Fatal("a secret reached the log")
	}
}
