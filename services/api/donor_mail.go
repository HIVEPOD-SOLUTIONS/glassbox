package main

// The email a donor account sends: one-time codes, and a notice when an address is changed. It is the API's own small mailer, separate from the
// gateway's applicant messages, because these are sent by the account endpoints and carry a code that must never pass through an agent.
// DONOR_EMAIL selects how: "ses" (Amazon SES, with DONOR_EMAIL_FROM an address verified there), "simulator" (development only: nothing is sent,
// and the message is kept in memory for tests and logged), or unset (email sign-in is off).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/mail"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sesv2"
	sestypes "github.com/aws/aws-sdk-go-v2/service/sesv2/types"
)

type donorMailer interface {
	Send(ctx context.Context, to, subject, body string) error
}

func donorMailerFromEnv(getenv func(string) string, dev bool) (donorMailer, error) {
	switch p := strings.ToLower(strings.TrimSpace(getenv("DONOR_EMAIL"))); p {
	case "":
		return nil, nil
	case "simulator":
		if !dev {
			return nil, errors.New("DONOR_EMAIL=simulator sends nothing: it is for development only (GLASSBOX_DEV_KEYS=1). Use ses")
		}
		return &simMailer{log: true}, nil
	case "ses":
		from := strings.TrimSpace(getenv("DONOR_EMAIL_FROM"))
		a, err := mail.ParseAddress(from)
		if err != nil {
			return nil, errors.New("DONOR_EMAIL=ses needs DONOR_EMAIL_FROM, an address verified in SES like noreply@example.org or Glassbox <noreply@example.org>")
		}
		ctx := context.Background()
		opts := []func(*awsconfig.LoadOptions) error{}
		if r := strings.TrimSpace(getenv("DONOR_EMAIL_REGION")); r != "" {
			opts = append(opts, awsconfig.WithRegion(r))
		}
		cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
		if err != nil {
			return nil, fmt.Errorf("DONOR_EMAIL=ses: %w", err)
		}
		return &sesMailer{client: sesv2.NewFromConfig(cfg), from: a.String()}, nil
	default:
		return nil, fmt.Errorf("DONOR_EMAIL must be ses or simulator, not %q", p)
	}
}

type sesMailer struct {
	client *sesv2.Client
	from   string
}

func (m *sesMailer) Send(ctx context.Context, to, subject, body string) error {
	_, err := m.client.SendEmail(ctx, &sesv2.SendEmailInput{
		FromEmailAddress: aws.String(m.from),
		Destination:      &sestypes.Destination{ToAddresses: []string{to}},
		Content: &sestypes.EmailContent{Simple: &sestypes.Message{
			Subject: &sestypes.Content{Data: aws.String(subject), Charset: aws.String("UTF-8")},
			Body:    &sestypes.Body{Text: &sestypes.Content{Data: aws.String(body), Charset: aws.String("UTF-8")}},
		}},
	})
	return err
}

// simMailer keeps what it is asked to send. Development and tests only.
type simMailer struct {
	mu   sync.Mutex
	sent []simMail
	log  bool
	fail error
}

type simMail struct{ To, Subject, Body string }

func (m *simMailer) Send(_ context.Context, to, subject, body string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return m.fail
	}
	m.sent = append(m.sent, simMail{to, subject, body})
	if m.log {
		log.Printf("donor email (simulator) to %s: %s: %s", to, subject, body)
	}
	return nil
}

func (m *simMailer) last() simMail {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.sent) == 0 {
		return simMail{}
	}
	return m.sent[len(m.sent)-1]
}

func (m *simMailer) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}
