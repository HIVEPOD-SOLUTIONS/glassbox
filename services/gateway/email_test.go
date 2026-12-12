package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	"github.com/aws/smithy-go"
)

const (
	testEmailTo   = "amina@example.org"
	testEmailBody = "Your decision is ready"
)

type fakeSES struct {
	mu    sync.Mutex
	calls []*sesv2.SendEmailInput
	errs  []error
}

func (f *fakeSES) SendEmail(_ context.Context, in *sesv2.SendEmailInput, _ ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in)
	if len(f.errs) > 0 {
		e := f.errs[0]
		f.errs = f.errs[1:]
		if e != nil {
			return nil, e
		}
	}
	id := "ses-1"
	return &sesv2.SendEmailOutput{MessageId: &id}, nil
}

func newEmail(t *testing.T, f *fakeSES) *SESEmail {
	t.Helper()
	s, err := NewSESEmail(f, EmailConfig{From: "Glassbox <noreply@example.org>", ReplyTo: "help@example.org", Footer: defaultEmailFooter})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func emailCall(args string) Call {
	return Call{Args: json.RawMessage(args), Verified: Verified{DelegationID: "dlg_1"}}
}

func TestSESEmailSendsToTheResolvedAddress(t *testing.T) {
	f := &fakeSES{}
	s := newEmail(t, f)
	out, err := s.Send(context.Background(), emailCall(`{"to":"`+testEmailTo+`","text":"`+testEmailBody+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if m := out.(map[string]any); m["queued"] != true || m["provider"] != "aws-ses" {
		t.Fatalf("result %v", out)
	}
	if len(f.calls) != 1 {
		t.Fatalf("%d calls", len(f.calls))
	}
	in := f.calls[0]
	if *in.FromEmailAddress != `"Glassbox" <noreply@example.org>` && *in.FromEmailAddress != "Glassbox <noreply@example.org>" {
		t.Fatalf("from %q", *in.FromEmailAddress)
	}
	if len(in.Destination.ToAddresses) != 1 || in.Destination.ToAddresses[0] != testEmailTo {
		t.Fatalf("to %v", in.Destination.ToAddresses)
	}
	if *in.Content.Simple.Subject.Data != defaultEmailSubject {
		t.Fatalf("subject %q", *in.Content.Simple.Subject.Data)
	}
	body := *in.Content.Simple.Body.Text.Data
	if !strings.HasPrefix(body, testEmailBody) || !strings.Contains(body, "change how we contact you") {
		t.Fatalf("body %q", body)
	}
	if len(in.ReplyToAddresses) != 1 || in.ReplyToAddresses[0] != "help@example.org" {
		t.Fatalf("reply-to %v", in.ReplyToAddresses)
	}
}

// Header injection: an address that carries a second header, a list or a display name is refused before SES.
func TestSESEmailRefusesAnythingButOnePlainAddress(t *testing.T) {
	f := &fakeSES{}
	s := newEmail(t, f)
	for _, to := range []string{
		"a@example.org\\r\\nBcc: x@example.org",
		"a@example.org, b@example.org",
		"Amina <a@example.org>",
		"a@example.org;b@example.org",
		"no-at-sign",
		"a@nodot",
		"",
	} {
		_, err := s.Send(context.Background(), emailCall(`{"to":"`+to+`","text":"hi"}`))
		if status(err) != http.StatusBadRequest {
			t.Errorf("%q: want 400, got %v", to, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("nothing should reach SES: %d calls", len(f.calls))
	}
}

func TestSESEmailRefusesBadBodies(t *testing.T) {
	f := &fakeSES{}
	s := newEmail(t, f)
	long := strings.Repeat("x", emailMaxChars+1)
	for name, args := range map[string]string{
		"empty":    `{"to":"` + testEmailTo + `","text":"   "}`,
		"too long": `{"to":"` + testEmailTo + `","text":"` + long + `"}`,
		"no to":    `{"text":"hi"}`,
		"bad key":  `{"to":"` + testEmailTo + `","text":"hi","idempotency_key":"` + strings.Repeat("k", smsMaxIdemKeyLen+1) + `"}`,
	} {
		if _, err := s.Send(context.Background(), emailCall(args)); status(err) != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %v", name, err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("%d calls", len(f.calls))
	}
}

// A retried call must not email twice.
func TestSESEmailDedupesRetries(t *testing.T) {
	f := &fakeSES{}
	s := newEmail(t, f)
	args := `{"to":"` + testEmailTo + `","text":"` + testEmailBody + `","idempotency_key":"k1"}`
	if _, err := s.Send(context.Background(), emailCall(args)); err != nil {
		t.Fatal(err)
	}
	out, err := s.Send(context.Background(), emailCall(args))
	if err != nil || out.(map[string]any)["duplicate"] != true {
		t.Fatalf("second call: %v %v", out, err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("%d SES calls for one message", len(f.calls))
	}
}

// A definite refusal can be retried; an unclear failure must not be (it may have been delivered). Neither
// the address nor the words may reach the log or the error.
func TestSESEmailFailuresAreHandledAndDoNotLeak(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	f := &fakeSES{errs: []error{
		&smithy.GenericAPIError{Code: "MessageRejected", Message: "bad " + testEmailTo + " " + testEmailBody, Fault: smithy.FaultClient},
		&smithy.GenericAPIError{Code: "InternalFailure", Message: testEmailTo, Fault: smithy.FaultServer},
	}}
	s := newEmail(t, f)
	args := `{"to":"` + testEmailTo + `","text":"` + testEmailBody + `","idempotency_key":"k"}`
	_, err := s.Send(context.Background(), emailCall(args))
	if status(err) != http.StatusBadGateway || strings.Contains(err.Error(), testEmailTo) || strings.Contains(err.Error(), "bad") {
		t.Fatalf("refusal: %v", err)
	}
	// The refusal was definite, so the same message may be tried again; this attempt fails unclearly.
	if _, err := s.Send(context.Background(), emailCall(args)); status(err) != http.StatusBadGateway || !strings.Contains(err.Error(), "may have been delivered") {
		t.Fatalf("unclear failure: %v", err)
	}
	// Now it is remembered as possibly delivered, so a third try is refused rather than sent again.
	if _, err := s.Send(context.Background(), emailCall(args)); status(err) != http.StatusConflict {
		t.Fatalf("third try: %v", err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("%d SES calls, want 2", len(f.calls))
	}
	if out := buf.String(); strings.Contains(out, testEmailTo) || strings.Contains(out, testEmailBody) {
		t.Fatalf("log leaked: %q", out)
	}
}

func TestNewSESEmailChecksItsConfig(t *testing.T) {
	f := &fakeSES{}
	for name, cfg := range map[string]EmailConfig{
		"no from":            {},
		"from not address":   {From: "not an address"},
		"bad reply-to":       {From: "noreply@example.org", ReplyTo: "A <a@example.org>"},
		"multi-line subject": {From: "noreply@example.org", Subject: "a\nBcc: x@example.org"},
	} {
		if _, err := NewSESEmail(f, cfg); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, err := NewSESEmail(nil, EmailConfig{From: "noreply@example.org"}); err == nil {
		t.Error("nil client: want an error")
	}
	if _, err := NewSESEmail(f, EmailConfig{From: "noreply@example.org"}); err != nil {
		t.Errorf("minimal config: %v", err)
	}
}

func TestEmailProviderSelection(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, p := range []string{"", "simulator"} {
		s, err := EmailSenderFromEnv(context.Background(), env(map[string]string{"EMAIL_PROVIDER": p}))
		if err != nil || s.Provider() != "simulator" {
			t.Fatalf("%q: %v %v", p, s, err)
		}
	}
	if _, err := EmailSenderFromEnv(context.Background(), env(map[string]string{"EMAIL_PROVIDER": "aws-sns"})); err == nil {
		t.Fatal("a typo must not fall back to the simulator")
	}
	if _, err := EmailSenderFromEnv(context.Background(), env(map[string]string{"EMAIL_PROVIDER": "aws-ses", "EMAIL_MAX_CHARS": "x"})); err == nil {
		t.Fatal("a bad EMAIL_MAX_CHARS must stop the gateway")
	}
}

func TestSimulatorEmailKeepsMessages(t *testing.T) {
	s := &SimulatorEmail{Outbox: &EmailOutbox{}}
	if _, err := s.Send(context.Background(), emailCall(`{"to":"`+testEmailTo+`","text":"hello"}`)); err != nil {
		t.Fatal(err)
	}
	if len(s.Outbox.msgs) != 1 || s.Outbox.msgs[0]["to"] != testEmailTo {
		t.Fatalf("%v", s.Outbox.msgs)
	}
	if _, err := s.Send(context.Background(), emailCall(`{"to":"nope","text":"hello"}`)); status(err) != http.StatusBadRequest {
		t.Fatalf("%v", err)
	}
}
