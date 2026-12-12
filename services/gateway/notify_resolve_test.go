package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// recordingSMS stands in for a provider and keeps what it was asked to send.
type recordingSMS struct {
	mu   sync.Mutex
	sent []map[string]string
}

func (r *recordingSMS) Provider() string { return "recording" }
func (r *recordingSMS) Send(_ context.Context, c Call) (any, error) {
	var m map[string]string
	_ = json.Unmarshal(c.Args, &m)
	r.mu.Lock()
	r.sent = append(r.sent, m)
	r.mu.Unlock()
	return map[string]any{"queued": true}, nil
}

// recordingEmail is recordingSMS for the email channel.
type recordingEmail struct {
	mu   sync.Mutex
	sent []map[string]string
	fail error
}

func (r *recordingEmail) Provider() string { return "recording" }
func (r *recordingEmail) Send(_ context.Context, c Call) (any, error) {
	var m map[string]string
	_ = json.Unmarshal(c.Args, &m)
	if r.fail != nil {
		return nil, r.fail
	}
	r.mu.Lock()
	r.sent = append(r.sent, m)
	r.mu.Unlock()
	return map[string]any{"queued": true}, nil
}

func smsRig(t *testing.T, apiStatus int, apiBody string) (*ResolvingNotify, *recordingSMS, *[]string) {
	t.Helper()
	s, rec, _, asked := notifyRig(t, apiStatus, apiBody)
	return s, rec, asked
}

func notifyRig(t *testing.T, apiStatus int, apiBody string) (*ResolvingNotify, *recordingSMS, *recordingEmail, *[]string) {
	t.Helper()
	var asked []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			AccessToken string `json:"access_token"`
			CaseID      string `json:"case_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		asked = append(asked, in.CaseID+"/"+in.AccessToken)
		w.WriteHeader(apiStatus)
		_, _ = w.Write([]byte(apiBody))
	}))
	t.Cleanup(api.Close)
	g := &Gateway{apiURL: api.URL, httpc: api.Client()}
	rec, mail := &recordingSMS{}, &recordingEmail{}
	return &ResolvingNotify{SMS: rec, Email: mail, Resolve: g.resolveRecipient}, rec, mail, &asked
}

func call(t *testing.T, s *ResolvingNotify, args string) (any, error) {
	t.Helper()
	return s.Send(context.Background(), Call{Args: json.RawMessage(args)})
}

func status(err error) int {
	var te toolError
	if errors.As(err, &te) {
		return te.status
	}
	return 0
}

func TestSMSIsSentToTheCasesOwnNumber(t *testing.T) {
	s, rec, asked := smsRig(t, 200, `{"channels":["sms"],"phone":"+254711000111"}`)
	if _, err := call(t, s, `{"case_id":"case_A","access_token":"tok_A","text":"Your decision is ready","idempotency_key":"k1"}`); err != nil {
		t.Fatal(err)
	}
	if len(rec.sent) != 1 || rec.sent[0]["to"] != "+254711000111" || rec.sent[0]["text"] != "Your decision is ready" || rec.sent[0]["idempotency_key"] != "k1" {
		t.Fatalf("provider got %v", rec.sent)
	}
	if len(*asked) != 1 || (*asked)[0] != "case_A/tok_A" {
		t.Fatalf("API asked about %v", *asked)
	}
}

// The reason this exists: an agent that names a number is refused before anything is looked up or sent.
func TestAnAgentCannotChooseTheNumber(t *testing.T) {
	s, rec, asked := smsRig(t, 200, `{"channels":["sms"],"phone":"+254711000111"}`)
	for _, args := range []string{
		`{"to":"+15550100","text":"secret"}`,
		`{"case_id":"case_A","access_token":"tok_A","to":"+15550100","text":"secret"}`,
		`{"case_id":"case_A","access_token":"tok_A","text":"x","phone":"+15550100"}`,
		`{"case_id":"case_A","text":"x"}`, // no access token: no case scope
		`{"case_id":"case_A","access_token":"","text":"x"}`,
		`{"case_id":"","access_token":"tok_A","text":"x"}`,
		`{"case_id":"case_A","access_token":"tok_A","text":"   "}`,
		`not json`,
		`{}`,
	} {
		if _, err := call(t, s, args); status(err) != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %v", args, err)
		}
	}
	if len(rec.sent) != 0 || len(*asked) != 0 {
		t.Fatalf("nothing should have been looked up or sent: sent=%v asked=%v", rec.sent, *asked)
	}
}

func TestLookupFailuresAreGenericAndSendNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    int
		body    string
		want    int
		contain string
	}{
		{"unknown case", 404, `{"error":"no such case"}`, 404, "no such case"},
		{"daily cap", 429, `{"error":"this case has reached its daily limit of texts"}`, 429, "daily limit"},
		{"gateway not trusted by the API", 401, `{"error":"unauthorized"}`, 502, "could not look up"},
		{"API down", 500, `{"error":"boom +254700000000"}`, 502, "could not be looked up"},
		{"empty answer", 200, `{}`, 404, "no way to contact"},
		{"channel listed without its detail", 200, `{"channels":["email"]}`, 404, "no way to contact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, rec, _ := smsRig(t, tc.code, tc.body)
			_, err := call(t, s, `{"case_id":"case_A","access_token":"tok_A","text":"hello"}`)
			if status(err) != tc.want || err == nil || !strings.Contains(err.Error(), tc.contain) {
				t.Fatalf("got %v (status %d), want %d containing %q", err, status(err), tc.want, tc.contain)
			}
			if strings.Contains(err.Error(), "+254") || strings.Contains(err.Error(), "boom") {
				t.Fatalf("error leaked API detail: %q", err.Error())
			}
			if len(rec.sent) != 0 {
				t.Fatalf("a failed lookup must send nothing: %v", rec.sent)
			}
		})
	}
}

// Neither the resolved number nor the words may reach the log.
func TestResolvedNumberStaysOutOfTheLog(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s, _, _ := smsRig(t, 200, `{"channels":["sms"],"phone":"+254711000111"}`)
	_, _ = call(t, s, `{"case_id":"case_A","access_token":"tok_A","text":"a private sentence"}`)
	_, _ = call(t, s, `{"to":"+254711000111","text":"a private sentence"}`)
	if out := buf.String(); strings.Contains(out, "+254711000111") || strings.Contains(out, "private sentence") || strings.Contains(out, "tok_A") {
		t.Fatalf("log leaked: %q", out)
	}
}

// The access token is only for the API's check: the provider never receives it.
func TestAccessTokenNeverReachesTheProvider(t *testing.T) {
	s, rec, _ := smsRig(t, 200, `{"channels":["sms"],"phone":"+254711000111"}`)
	if _, err := call(t, s, `{"case_id":"case_A","access_token":"tok_A","text":"hello"}`); err != nil {
		t.Fatal(err)
	}
	for k, v := range rec.sent[0] {
		if k == "access_token" || strings.Contains(v, "tok_A") {
			t.Fatalf("provider received the access token: %v", rec.sent[0])
		}
	}
}

const bothChannels = `{"channels":["sms","email"],"phone":"+254711000111","email":"amina@example.org"}`

// An applicant who chose both gets the same words on both channels, each at its own address.
func TestMessageGoesToEveryChannelTheApplicantChose(t *testing.T) {
	s, sms, mail, _ := notifyRig(t, 200, bothChannels)
	out, err := call(t, s, `{"case_id":"case_A","access_token":"tok_A","text":"Your decision is ready","idempotency_key":"k1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(sms.sent) != 1 || sms.sent[0]["to"] != "+254711000111" || sms.sent[0]["idempotency_key"] != "k1" {
		t.Fatalf("sms got %v", sms.sent)
	}
	if len(mail.sent) != 1 || mail.sent[0]["to"] != "amina@example.org" || mail.sent[0]["text"] != "Your decision is ready" || mail.sent[0]["idempotency_key"] != "k1:email" {
		t.Fatalf("email got %v", mail.sent)
	}
	if m, _ := out.(map[string]any); m["queued"] != true {
		t.Fatalf("result %v", out)
	}
}

// Email only: nothing is texted, and the phone number is not used.
func TestEmailOnlyApplicantIsNotTexted(t *testing.T) {
	s, sms, mail, _ := notifyRig(t, 200, `{"channels":["email"],"email":"amina@example.org","phone":"+254711000111"}`)
	if _, err := call(t, s, `{"case_id":"case_A","access_token":"tok_A","text":"hello"}`); err != nil {
		t.Fatal(err)
	}
	if len(sms.sent) != 0 || len(mail.sent) != 1 {
		t.Fatalf("sms=%v email=%v", sms.sent, mail.sent)
	}
}

// One channel failing must not stop the other, and the answer says which one failed.
func TestOneChannelFailingDoesNotStopTheOther(t *testing.T) {
	s, sms, mail, _ := notifyRig(t, 200, bothChannels)
	mail.fail = toolError{"email provider refused the message", http.StatusBadGateway}
	out, err := call(t, s, `{"case_id":"case_A","access_token":"tok_A","text":"hello"}`)
	if err != nil {
		t.Fatalf("a delivered text should be a success: %v", err)
	}
	if len(sms.sent) != 1 {
		t.Fatalf("sms got %v", sms.sent)
	}
	res := out.(map[string]any)["channels"].(map[string]any)
	if e, _ := res["email"].(map[string]any); e["queued"] != false || !strings.Contains(e["error"].(string), "refused") {
		t.Fatalf("email result %v", res["email"])
	}
	// Every channel failing is an error, with the provider's own status.
	s2, sms2, mail2, _ := notifyRig(t, 200, bothChannels)
	mail2.fail = toolError{"email provider refused the message", http.StatusBadGateway}
	s2.SMS = failingSMS{}
	if _, err := call(t, s2, `{"case_id":"case_A","access_token":"tok_A","text":"hello"}`); status(err) != http.StatusBadGateway {
		t.Fatalf("want 502 when nothing was delivered, got %v", err)
	}
	if len(sms2.sent) != 0 {
		t.Fatalf("%v", sms2.sent)
	}
}

type failingSMS struct{}

func (failingSMS) Provider() string { return "failing" }
func (failingSMS) Send(context.Context, Call) (any, error) {
	return nil, toolError{"sms provider refused the message", http.StatusBadGateway}
}

// Neither address, nor the words, nor the token reaches the log.
func TestResolvedAddressesStayOutOfTheLog(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s, _, _, _ := notifyRig(t, 200, bothChannels)
	_, _ = call(t, s, `{"case_id":"case_A","access_token":"tok_A","text":"a private sentence"}`)
	if out := buf.String(); strings.Contains(out, "amina@example.org") || strings.Contains(out, "+254711000111") || strings.Contains(out, "private sentence") || strings.Contains(out, "tok_A") {
		t.Fatalf("log leaked: %q", out)
	}
}

// An agent cannot name an address either.
func TestAnAgentCannotChooseTheAddress(t *testing.T) {
	s, _, mail, asked := notifyRig(t, 200, bothChannels)
	for _, args := range []string{
		`{"case_id":"case_A","access_token":"tok_A","text":"x","email":"attacker@example.org"}`,
		`{"case_id":"case_A","access_token":"tok_A","text":"x","to":"attacker@example.org"}`,
	} {
		if _, err := call(t, s, args); status(err) != http.StatusBadRequest {
			t.Errorf("%s: want 400, got %v", args, err)
		}
	}
	if len(mail.sent) != 0 || len(*asked) != 0 {
		t.Fatalf("nothing should have been looked up or sent: %v %v", mail.sent, *asked)
	}
}
