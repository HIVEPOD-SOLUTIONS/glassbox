package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	sestypes "github.com/aws/aws-sdk-go-v2/service/sesv2/types"

	"glassbox/lib"
)

// Email is the second channel of the applicant message tool (sms.send): the same words, sent to the applicant's
// own address when they switched email on. The trust model is the one in sms.go: the address is resolved by the
// case API from the case's access token (see ResolvingNotify), never supplied by an agent, and neither an address
// nor a body is ever logged.

// EmailSender delivers one message. The simulator and AWS SES both fit it.
type EmailSender interface {
	Provider() string
	Send(ctx context.Context, c Call) (any, error)
}

// SESClient is the slice of the SES v2 client the provider uses; tests supply a fake.
type SESClient interface {
	SendEmail(ctx context.Context, in *sesv2.SendEmailInput, opts ...func(*sesv2.Options)) (*sesv2.SendEmailOutput, error)
}

// EmailConfig configures the AWS SES provider.
type EmailConfig struct {
	From         string        // required: an address (or domain) verified in SES, "Name <addr>" allowed
	ReplyTo      string        // optional
	Subject      string        // optional; every message has this subject, so an agent cannot put its own in a header
	Footer       string        // optional; appended to every body
	MaxChars     int           // body limit; 0 selects 2000
	DedupeWindow time.Duration // how long a send is remembered; 0 selects 10 minutes
}

const (
	defaultEmailSubject = "An update on your Glassbox application"
	defaultEmailFooter  = "You can change how we contact you from your case page on the Glassbox website."
	emailMaxChars       = 2000
	emailMaxAddrLen     = 254
)

// validEmailAddress accepts one plain address: no display name, no list, no control characters.
func validEmailAddress(s string) bool {
	if s == "" || len(s) > emailMaxAddrLen {
		return false
	}
	for _, r := range s {
		if r < 0x21 || r == 0x7f || r == ',' || r == ';' || r == '<' || r == '>' {
			return false
		}
	}
	a, err := mail.ParseAddress(s)
	if err != nil || a.Name != "" || a.Address != s {
		return false
	}
	at := strings.LastIndexByte(s, '@')
	return at > 0 && strings.Contains(s[at+1:], ".")
}

// SESEmail sends through Amazon SES v2 SendEmail.
type SESEmail struct {
	client SESClient
	cfg    EmailConfig
	now    func() time.Time
	salt   []byte // per-process key so logged address hashes cannot be brute-forced offline

	mu   sync.Mutex
	seen map[string]*smsEntry
}

// NewSESEmail builds the provider around any SESClient.
func NewSESEmail(client SESClient, cfg EmailConfig) (*SESEmail, error) {
	if client == nil {
		return nil, errors.New("email: no SES client")
	}
	if strings.TrimSpace(cfg.From) == "" {
		return nil, errors.New("email: EMAIL_FROM is required with EMAIL_PROVIDER=aws-ses (an address verified in SES)")
	}
	from, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return nil, fmt.Errorf("email: EMAIL_FROM is not an address like noreply@example.org or Glassbox <noreply@example.org>: %w", err)
	}
	cfg.From = from.String()
	if cfg.ReplyTo != "" {
		if !validEmailAddress(cfg.ReplyTo) {
			return nil, errors.New("email: EMAIL_REPLY_TO must be a plain address like help@example.org")
		}
	}
	if cfg.Subject == "" {
		cfg.Subject = defaultEmailSubject
	}
	if strings.ContainsAny(cfg.Subject, "\r\n") || utf8.RuneCountInString(cfg.Subject) > 150 {
		return nil, errors.New("email: EMAIL_SUBJECT must be one line of at most 150 characters")
	}
	if cfg.MaxChars <= 0 {
		cfg.MaxChars = emailMaxChars
	}
	if cfg.DedupeWindow <= 0 {
		cfg.DedupeWindow = 10 * time.Minute
	}
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return &SESEmail{client: client, cfg: cfg, now: time.Now, salt: salt, seen: map[string]*smsEntry{}}, nil
}

func (s *SESEmail) Provider() string { return "aws-ses" }

func (s *SESEmail) maskAddress(to string) string {
	m := hmac.New(sha256.New, s.salt)
	m.Write([]byte(to))
	return hex.EncodeToString(m.Sum(nil))[:12]
}

func (s *SESEmail) Send(ctx context.Context, c Call) (any, error) {
	var a struct {
		To             string `json:"to"`
		Text           string `json:"text"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := json.Unmarshal(c.Args, &a); err != nil || a.To == "" || strings.TrimSpace(a.Text) == "" {
		return nil, toolError{"email send needs to and text", http.StatusBadRequest}
	}
	if !validEmailAddress(a.To) {
		return nil, toolError{"email send: to must be a plain email address", http.StatusBadRequest}
	}
	if !utf8.ValidString(a.Text) || strings.ContainsRune(a.Text, 0) || utf8.RuneCountInString(a.Text) > s.cfg.MaxChars {
		return nil, toolError{fmt.Sprintf("email send: text must be valid UTF-8 of at most %d characters", s.cfg.MaxChars), http.StatusBadRequest}
	}
	if len(a.IdempotencyKey) > smsMaxIdemKeyLen {
		return nil, toolError{"email send: idempotency_key is too long", http.StatusBadRequest}
	}

	// Dedupe: SES has no idempotency token for SendEmail, so a retried tool call is remembered here. Same rules as
	// the SMS provider: the caller's idempotency_key if given, else the content, scoped to the delegation.
	var key string
	if a.IdempotencyKey != "" {
		key = sha256Hex("ek", c.Verified.DelegationID, a.IdempotencyKey)
	} else {
		key = sha256Hex("ec", c.Verified.DelegationID, a.To, a.Text)
	}
	now := s.now()
	s.mu.Lock()
	for k, e := range s.seen {
		if e.state != smsPending && now.After(e.expires) {
			delete(s.seen, k)
		}
	}
	if e, ok := s.seen[key]; ok {
		defer s.mu.Unlock()
		switch e.state {
		case smsSent:
			return map[string]any{"queued": true, "provider": "aws-ses", "message_id": e.messageID, "duplicate": true}, nil
		case smsPending:
			return nil, toolError{"email send: this message is already being sent", http.StatusConflict}
		default:
			return nil, toolError{"email send: an earlier attempt of this message may already have been delivered; not sending again", http.StatusConflict}
		}
	}
	if len(s.seen) >= smsDedupeMaxItems {
		s.mu.Unlock()
		return nil, toolError{"email send: too many recent messages, try again later", http.StatusTooManyRequests}
	}
	entry := &smsEntry{state: smsPending, expires: now.Add(s.cfg.DedupeWindow)}
	s.seen[key] = entry
	s.mu.Unlock()

	body := a.Text
	if s.cfg.Footer != "" {
		body += "\n\n-- \n" + s.cfg.Footer
	}
	in := &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(s.cfg.From),
		Destination:      &sestypes.Destination{ToAddresses: []string{a.To}},
		Content: &sestypes.EmailContent{Simple: &sestypes.Message{
			Subject: &sestypes.Content{Data: aws.String(s.cfg.Subject), Charset: aws.String("UTF-8")},
			Body:    &sestypes.Body{Text: &sestypes.Content{Data: aws.String(body), Charset: aws.String("UTF-8")}},
		}},
	}
	if s.cfg.ReplyTo != "" {
		in.ReplyToAddresses = []string{s.cfg.ReplyTo}
	}
	out, err := s.client.SendEmail(ctx, in)
	masked := s.maskAddress(a.To)
	if err != nil {
		code, definite := classifySNSError(err) // generic: it only reads the smithy error code and fault
		s.mu.Lock()
		if definite {
			delete(s.seen, key) // the provider refused it; a retry is safe
		} else {
			entry.state = smsUncertain
		}
		s.mu.Unlock()
		// The error class only: provider messages can echo the address or the body.
		log.Printf("gateway: email send failed to=%s code=%s", masked, code)
		if code == "throttled" {
			return nil, toolError{"email provider is busy, retry later", http.StatusTooManyRequests}
		}
		if definite {
			return nil, toolError{"email provider refused the message", http.StatusBadGateway}
		}
		return nil, toolError{"email provider did not confirm the send; it may have been delivered", http.StatusBadGateway}
	}
	id := aws.ToString(out.MessageId)
	s.mu.Lock()
	entry.state, entry.messageID = smsSent, id
	s.mu.Unlock()
	log.Printf("gateway: email sent to=%s ses_message_id=%s", masked, id)
	return map[string]any{"queued": true, "provider": "aws-ses", "message_id": id}, nil
}

// EmailOutbox is the simulator: messages stay in memory so a developer can read them (GET /email/outbox).
type EmailOutbox struct {
	mu   sync.Mutex
	msgs []map[string]any
}

// SimulatorEmail adapts the in-memory outbox to EmailSender.
type SimulatorEmail struct{ Outbox *EmailOutbox }

func (s *SimulatorEmail) Provider() string { return "simulator" }

func (s *SimulatorEmail) Send(_ context.Context, c Call) (any, error) {
	var a struct{ To, Text string }
	if err := json.Unmarshal(c.Args, &a); err != nil || !validEmailAddress(a.To) || strings.TrimSpace(a.Text) == "" || utf8.RuneCountInString(a.Text) > emailMaxChars {
		return nil, toolError{fmt.Sprintf("email send needs a plain address and text (max %d characters)", emailMaxChars), http.StatusBadRequest}
	}
	s.Outbox.mu.Lock()
	defer s.Outbox.mu.Unlock()
	s.Outbox.msgs = append(s.Outbox.msgs, map[string]any{"to": a.To, "text": a.Text, "at": time.Now().UTC().Format(time.RFC3339)})
	return map[string]any{"queued": true, "provider": "simulator"}, nil
}

func (o *EmailOutbox) handle(w http.ResponseWriter, _ *http.Request) {
	o.mu.Lock()
	defer o.mu.Unlock()
	lib.WriteJSON(w, http.StatusOK, o.msgs)
}

// EmailSenderFromEnv returns the configured provider. EMAIL_PROVIDER unset or "simulator" gives the in-memory
// simulator; "aws-ses" gives SES using the default AWS credential chain and AWS_REGION, or another account's SES
// through EMAIL_ASSUME_ROLE_ARN (email_role.go). Any other value is an error, so a typo cannot fall back to
// pretending messages were sent.
func EmailSenderFromEnv(ctx context.Context, getenv func(string) string) (EmailSender, error) {
	switch p := getenv("EMAIL_PROVIDER"); p {
	case "", "simulator":
		return &SimulatorEmail{Outbox: &EmailOutbox{}}, nil
	case "aws-ses":
		cfg := EmailConfig{
			From:    getenv("EMAIL_FROM"),
			ReplyTo: strings.TrimSpace(getenv("EMAIL_REPLY_TO")),
			Subject: strings.TrimSpace(getenv("EMAIL_SUBJECT")),
			Footer:  defaultEmailFooter,
		}
		if f := strings.TrimSpace(getenv("EMAIL_FOOTER")); f != "" {
			cfg.Footer = f
		}
		if v := strings.TrimSpace(getenv("EMAIL_MAX_CHARS")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 {
				return nil, errors.New("email: EMAIL_MAX_CHARS must be a positive integer")
			}
			cfg.MaxChars = n
		}
		if w := strings.TrimSpace(getenv("EMAIL_DEDUPE_WINDOW_SECONDS")); w != "" {
			secs, err := strconv.Atoi(w)
			if err != nil || secs <= 0 {
				return nil, errors.New("email: EMAIL_DEDUPE_WINDOW_SECONDS must be a positive integer")
			}
			cfg.DedupeWindow = time.Duration(secs) * time.Second
		}
		awsCfg, err := sesAWSConfig(ctx, getenv, realSTS)
		if err != nil {
			return nil, err
		}
		checkChannelRole(ctx, awsCfg, "EMAIL_ASSUME_ROLE_ARN", strings.TrimSpace(getenv("EMAIL_ASSUME_ROLE_ARN")))
		return NewSESEmail(sesv2.NewFromConfig(awsCfg), cfg)
	default:
		return nil, fmt.Errorf("email: unknown EMAIL_PROVIDER %q (use simulator or aws-ses)", p)
	}
}
