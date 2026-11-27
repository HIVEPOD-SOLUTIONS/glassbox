package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/smithy-go"
)

type fakeSNS struct {
	mu    sync.Mutex
	calls []*sns.PublishInput
	errs  []error // consumed one per call; nil entry means success
}

func (f *fakeSNS) Publish(_ context.Context, in *sns.PublishInput, _ ...func(*sns.Options)) (*sns.PublishOutput, error) {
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
	return &sns.PublishOutput{MessageId: aws.String("sns-msg-" + string(rune('a'+len(f.calls))))}, nil
}

func (f *fakeSNS) n() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

const (
	testTo   = "+254700123456"
	testBody = "Your case secret-body-7731 is approved"
)

func smsCall(t *testing.T, to, text string, extra map[string]any) Call {
	t.Helper()
	m := map[string]any{"to": to, "text": text}
	for k, v := range extra {
		m[k] = v
	}
	b, _ := json.Marshal(m)
	return Call{Tool: "sms.send", Args: b, Verified: Verified{DelegationID: "dlg_1"}}
}

func newTestSMS(t *testing.T, f *fakeSNS, cfg SMSConfig) *SNSSMS {
	t.Helper()
	if cfg.MaxSegments == 0 {
		cfg.MaxSegments = 3
	}
	s, err := NewSNSSMS(f, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func statusOf(err error) int {
	var te toolError
	if errors.As(err, &te) {
		return te.status
	}
	return 0
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

func TestSNSSendSuccess(t *testing.T) {
	f := &fakeSNS{}
	s := newTestSMS(t, f, SMSConfig{SenderID: "GlassBox"})
	out, err := s.Send(context.Background(), smsCall(t, testTo, testBody, nil))
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if m["queued"] != true || m["provider"] != "aws-sns" || m["message_id"] == "" || m["segments"] != 1 {
		t.Fatalf("%v", m)
	}
	in := f.calls[0]
	if aws.ToString(in.PhoneNumber) != testTo || aws.ToString(in.Message) != testBody {
		t.Fatal("wrong publish input")
	}
	if aws.ToString(in.MessageAttributes["AWS.SNS.SMS.SMSType"].StringValue) != "Transactional" ||
		aws.ToString(in.MessageAttributes["AWS.SNS.SMS.SenderID"].StringValue) != "GlassBox" {
		t.Fatalf("attributes %v", in.MessageAttributes)
	}
	// No sender id configured: attribute absent.
	f2 := &fakeSNS{}
	s2 := newTestSMS(t, f2, SMSConfig{})
	if _, err := s2.Send(context.Background(), smsCall(t, testTo, "hi", nil)); err != nil {
		t.Fatal(err)
	}
	if _, ok := f2.calls[0].MessageAttributes["AWS.SNS.SMS.SenderID"]; ok {
		t.Fatal("sender id should be absent")
	}
}

func TestSNSRetryDedupe(t *testing.T) {
	f := &fakeSNS{}
	s := newTestSMS(t, f, SMSConfig{})
	now := time.Now()
	s.now = func() time.Time { return now }
	first, err := s.Send(context.Background(), smsCall(t, testTo, "hello", nil))
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Send(context.Background(), smsCall(t, testTo, "hello", nil))
	if err != nil {
		t.Fatal(err)
	}
	if f.n() != 1 {
		t.Fatalf("SNS was called %d times", f.n())
	}
	d := second.(map[string]any)
	if d["duplicate"] != true || d["message_id"] != first.(map[string]any)["message_id"] {
		t.Fatalf("%v", d)
	}
	// A different delegation is a different sender: not deduped.
	c := smsCall(t, testTo, "hello", nil)
	c.Verified.DelegationID = "dlg_2"
	if _, err := s.Send(context.Background(), c); err != nil || f.n() != 2 {
		t.Fatalf("%v %d", err, f.n())
	}
	// After the window the same text can be sent again.
	now = now.Add(11 * time.Minute)
	if _, err := s.Send(context.Background(), smsCall(t, testTo, "hello", nil)); err != nil || f.n() != 3 {
		t.Fatalf("%v %d", err, f.n())
	}
	// An explicit idempotency key dedupes even if the text differs.
	if _, err := s.Send(context.Background(), smsCall(t, testTo, "v1", map[string]any{"idempotency_key": "k1"})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(context.Background(), smsCall(t, testTo, "v2", map[string]any{"idempotency_key": "k1"})); err != nil || f.n() != 4 {
		t.Fatalf("%v %d", err, f.n())
	}
}

func TestSNSConcurrentRetrySendsOnce(t *testing.T) {
	f := &fakeSNS{}
	s := newTestSMS(t, f, SMSConfig{})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = s.Send(context.Background(), smsCall(t, testTo, "once", nil)) }()
	}
	wg.Wait()
	if f.n() != 1 {
		t.Fatalf("SNS was called %d times", f.n())
	}
}

func TestSNSInvalidNumber(t *testing.T) {
	f := &fakeSNS{}
	s := newTestSMS(t, f, SMSConfig{})
	for _, to := range []string{"0700123456", "254700123456", "+0700123456", "+25470012345678901", "+254 700 123456", "+254700abc456", "+12345", "sip:foo", "+254700123456\n+254711111111"} {
		_, err := s.Send(context.Background(), smsCall(t, to, "hi", nil))
		if statusOf(err) != http.StatusBadRequest {
			t.Errorf("%q: %v", to, err)
		}
	}
	if f.n() != 0 {
		t.Fatal("SNS must not be called for invalid numbers")
	}
}

func TestSNSAllowedPrefixes(t *testing.T) {
	f := &fakeSNS{}
	s := newTestSMS(t, f, SMSConfig{AllowedPrefixes: []string{"+254", "+256"}})
	if _, err := s.Send(context.Background(), smsCall(t, "+15550100123", "hi", nil)); statusOf(err) != http.StatusForbidden {
		t.Fatalf("%v", err)
	}
	if _, err := s.Send(context.Background(), smsCall(t, "+256700123456", "hi", nil)); err != nil {
		t.Fatal(err)
	}
}

func TestSegments(t *testing.T) {
	for _, c := range []struct {
		text string
		n    int
		enc  string
	}{
		{"", 0, "GSM-7"},
		{strings.Repeat("a", 160), 1, "GSM-7"},
		{strings.Repeat("a", 161), 2, "GSM-7"},
		{strings.Repeat("a", 306), 2, "GSM-7"},
		{strings.Repeat("a", 307), 3, "GSM-7"},
		{strings.Repeat("€", 80), 1, "GSM-7"}, // extension chars count double: 160 septets
		{strings.Repeat("€", 81), 2, "GSM-7"},
		{"naïve", 1, "UCS-2"}, // ï is not in GSM-7
		{strings.Repeat("é", 70), 1, "GSM-7"},
		{strings.Repeat("中", 70), 1, "UCS-2"},
		{strings.Repeat("中", 71), 2, "UCS-2"},
		{strings.Repeat("中", 134), 2, "UCS-2"},
		{strings.Repeat("中", 135), 3, "UCS-2"},
		{strings.Repeat("\U0001F600", 35), 1, "UCS-2"}, // astral: two units each
		{strings.Repeat("\U0001F600", 36), 2, "UCS-2"},
	} {
		if n, enc := SMSSegments(c.text); n != c.n || enc != c.enc {
			t.Errorf("%.12q len %d: got %d %s want %d %s", c.text, len(c.text), n, enc, c.n, c.enc)
		}
	}
}

func TestSNSOverLength(t *testing.T) {
	f := &fakeSNS{}
	s := newTestSMS(t, f, SMSConfig{MaxSegments: 2})
	if _, err := s.Send(context.Background(), smsCall(t, testTo, strings.Repeat("a", 306), nil)); err != nil {
		t.Fatal(err)
	}
	// 2 segments allowed; 307 GSM-7 chars is 3.
	if _, err := s.Send(context.Background(), smsCall(t, testTo, strings.Repeat("a", 307), nil)); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("%v", err)
	}
	// The same length in UCS-2 is already too long at 135 characters.
	if _, err := s.Send(context.Background(), smsCall(t, testTo, strings.Repeat("中", 135), nil)); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("%v", err)
	}
	// Hard character cap regardless of segments.
	big := newTestSMS(t, &fakeSNS{}, SMSConfig{MaxSegments: 100})
	if _, err := big.Send(context.Background(), smsCall(t, testTo, strings.Repeat("a", 481), nil)); statusOf(err) != http.StatusBadRequest {
		t.Fatalf("%v", err)
	}
	if f.n() != 1 {
		t.Fatalf("SNS calls: %d", f.n())
	}
}

func TestSNSThrottleAndFailures(t *testing.T) {
	buf := captureLog(t)
	throttle := &smithy.GenericAPIError{Code: "Throttled", Message: "rate exceeded for " + testTo + " body " + testBody, Fault: smithy.FaultClient}
	f := &fakeSNS{errs: []error{throttle}}
	s := newTestSMS(t, f, SMSConfig{})
	_, err := s.Send(context.Background(), smsCall(t, testTo, testBody, nil))
	if statusOf(err) != http.StatusTooManyRequests {
		t.Fatalf("%v", err)
	}
	// Throttling is a definite non-send: the retry goes through and is not treated as a dup.
	if _, err := s.Send(context.Background(), smsCall(t, testTo, testBody, nil)); err != nil || f.n() != 2 {
		t.Fatalf("%v %d", err, f.n())
	}
	// A client-fault rejection is definite, with a generic message.
	f.errs = []error{&smithy.GenericAPIError{Code: "InvalidParameter", Message: "bad " + testTo, Fault: smithy.FaultClient}}
	_, err = s.Send(context.Background(), smsCall(t, testTo, "other", nil))
	if statusOf(err) != http.StatusBadGateway || strings.Contains(err.Error(), "InvalidParameter") {
		t.Fatalf("%v", err)
	}
	// A transport failure is uncertain: the retry must not text again.
	f.errs = []error{errors.New("dial tcp: i/o timeout to sns for " + testTo)}
	_, err = s.Send(context.Background(), smsCall(t, testTo, "third", nil))
	if statusOf(err) != http.StatusBadGateway || strings.Contains(err.Error(), "dial") {
		t.Fatalf("%v", err)
	}
	before := f.n()
	if _, err := s.Send(context.Background(), smsCall(t, testTo, "third", nil)); statusOf(err) != http.StatusConflict || f.n() != before {
		t.Fatalf("%v %d", err, f.n())
	}
	// A server-side fault is also uncertain.
	f.errs = []error{&smithy.GenericAPIError{Code: "InternalError", Message: "x", Fault: smithy.FaultServer}}
	if _, err := s.Send(context.Background(), smsCall(t, testTo, "fourth", nil)); statusOf(err) != http.StatusBadGateway {
		t.Fatalf("%v", err)
	}
	if _, err := s.Send(context.Background(), smsCall(t, testTo, "fourth", nil)); statusOf(err) != http.StatusConflict {
		t.Fatalf("%v", err)
	}
	assertNoSecrets(t, buf.String(), "log")
}

func assertNoSecrets(t *testing.T, s, what string) {
	t.Helper()
	for _, bad := range []string{testTo, "254700123456", "secret-body-7731", testBody} {
		if strings.Contains(s, bad) {
			t.Errorf("%s leaks %q: %s", what, bad, s)
		}
	}
}

func TestSNSNoNumbersOrBodiesInLogsOrErrors(t *testing.T) {
	buf := captureLog(t)
	f := &fakeSNS{errs: []error{nil, &smithy.GenericAPIError{Code: "Throttled", Message: testTo + testBody, Fault: smithy.FaultClient}}}
	s := newTestSMS(t, f, SMSConfig{MaxSegments: 1})
	var all strings.Builder
	record := func(out any, err error) {
		if err != nil {
			all.WriteString(err.Error())
		}
		if out != nil {
			b, _ := json.Marshal(out)
			all.Write(b)
		}
	}
	record(s.Send(context.Background(), smsCall(t, testTo, testBody, nil)))
	record(s.Send(context.Background(), smsCall(t, testTo, testBody, nil)))                    // dedupe
	record(s.Send(context.Background(), smsCall(t, testTo, testBody+" more", nil)))            // throttled
	record(s.Send(context.Background(), smsCall(t, "+254700123456x", testBody, nil)))          // invalid
	record(s.Send(context.Background(), smsCall(t, testTo, strings.Repeat(testBody, 5), nil))) // too long
	if !strings.Contains(buf.String(), "sns_message_id=") || !strings.Contains(buf.String(), "to=") {
		t.Fatalf("expected a log line, got %q", buf.String())
	}
	assertNoSecrets(t, buf.String(), "log")
	// Results and errors may echo nothing the caller did not send, but never the number or body.
	assertNoSecrets(t, strings.ReplaceAll(all.String(), testBody+" more", ""), "result/error")
	// The same number hashes the same within a process and differently across processes.
	s2 := newTestSMS(t, &fakeSNS{}, SMSConfig{})
	if s.maskNumber(testTo) != s.maskNumber(testTo) || s.maskNumber(testTo) == s2.maskNumber(testTo) {
		t.Fatal("mask should be stable per process and keyed per process")
	}
}

func TestSMSSenderFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	for _, p := range []string{"", "simulator"} {
		s, err := SMSSenderFromEnv(context.Background(), env(map[string]string{"SMS_PROVIDER": p}))
		if err != nil || s.Provider() != "simulator" {
			t.Fatalf("%q: %v", p, err)
		}
		out, err := s.Send(context.Background(), smsCall(t, "anything", "hi", nil))
		if err != nil || out.(map[string]any)["provider"] != "simulator" {
			t.Fatalf("%v %v", out, err)
		}
	}
	for name, m := range map[string]map[string]string{
		"unknown provider":       {"SMS_PROVIDER": "twilio"},
		"missing segments":       {"SMS_PROVIDER": "aws-sns"},
		"zero segments":          {"SMS_PROVIDER": "aws-sns", "SMS_MAX_SEGMENTS": "0"},
		"junk segments":          {"SMS_PROVIDER": "aws-sns", "SMS_MAX_SEGMENTS": "many"},
		"bad dedupe":             {"SMS_PROVIDER": "aws-sns", "SMS_MAX_SEGMENTS": "2", "SMS_DEDUPE_WINDOW_SECONDS": "-5"},
		"bad sender id (digits)": {"SMS_PROVIDER": "aws-sns", "SMS_MAX_SEGMENTS": "2", "SMS_SENDER_ID": "12345"},
	} {
		if _, err := SMSSenderFromEnv(context.Background(), env(m)); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if _, err := NewSNSSMS(&fakeSNS{}, SMSConfig{MaxSegments: 1, SenderID: "Way Too Long Name"}); err == nil {
		t.Error("sender id with spaces should fail")
	}
	if _, err := NewSNSSMS(&fakeSNS{}, SMSConfig{MaxSegments: 1, AllowedPrefixes: []string{"254"}}); err == nil {
		t.Error("prefix without + should fail")
	}
}
