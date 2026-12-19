package main

// The two channels the API sends itself besides email: text (Amazon SNS) and browser push (the Web Push protocol with VAPID). Email goes through the
// donor mailer (donor_mail.go), which is the API's one SES sender.
//
//	NOTIFY_SMS=sns          send texts with SNS (the API's AWS role needs sns:Publish); NOTIFY_SMS_SENDER_ID (optional alphanumeric sender id, where the
//	                        country allows it), NOTIFY_SMS_REGION (optional)
//	NOTIFY_SMS=simulator    development only: nothing is sent, the text is kept in memory and logged
//	VAPID_PUBLIC_KEY, VAPID_PRIVATE_KEY, VAPID_SUBJECT
//	                        turn push on: the key pair from `go run ./cmd/vapid-keys`, and a contact for the push services ("mailto:ops@example.org")
//	NOTIFY_PUSH=simulator   development only
//
// Unset, a channel is simply unavailable: the settings screens say so and nobody can switch it on.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"

	"github.com/SherClockHolmes/webpush-go"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	snstypes "github.com/aws/aws-sdk-go-v2/service/sns/types"
)

type smsSender interface {
	Send(ctx context.Context, phone, text string) error
}

type pushTarget struct{ Endpoint, P256dh, Auth string }

// errPushGone is what a push sender returns when the browser has unsubscribed or the subscription expired: the row is then deleted.
var errPushGone = errors.New("the push subscription is gone")

type pushSender interface {
	Send(ctx context.Context, to pushTarget, payload []byte) error
}

// notifier holds the channels that are configured. A nil sender means the channel is unavailable on this server.
type notifier struct {
	mail     donorMailer
	sms      smsSender
	push     pushSender
	vapidPub string
	siteURL  string
	smsMax   int // texts one person can get in 24 hours
}

// available says whether a channel can be used at all on this server. It never says a person wants it: that is their own switch.
func (n *notifier) available(ch string) bool {
	if n == nil {
		return false
	}
	switch ch {
	case "email":
		return n.mail != nil && channelOn("EMAIL_ENABLED")
	case "sms":
		return n.sms != nil && channelOn("SMS_ENABLED")
	case "push":
		return n.push != nil
	}
	return false
}

func notifierFromEnv(getenv func(string) string, dev bool, mail donorMailer, site string) (*notifier, error) {
	n := &notifier{mail: mail, siteURL: strings.TrimRight(site, "/"), smsMax: 10}
	if v := strings.TrimSpace(getenv("NOTIFY_SMS_MAX_PER_DAY")); v != "" {
		m, err := strconv.Atoi(v)
		if err != nil || m < 1 {
			return nil, errors.New("NOTIFY_SMS_MAX_PER_DAY must be a positive whole number")
		}
		n.smsMax = m
	}
	switch p := strings.ToLower(strings.TrimSpace(getenv("NOTIFY_SMS"))); p {
	case "":
	case "simulator":
		if !dev {
			return nil, errors.New("NOTIFY_SMS=simulator sends nothing: it is for development only (GLASSBOX_DEV_KEYS=1). Use sns")
		}
		n.sms = &simSMS{}
	case "sns":
		var opts []func(*awsconfig.LoadOptions) error
		if r := strings.TrimSpace(getenv("NOTIFY_SMS_REGION")); r != "" {
			opts = append(opts, awsconfig.WithRegion(r))
		}
		cfg, err := awsconfig.LoadDefaultConfig(context.Background(), opts...)
		if err != nil {
			return nil, fmt.Errorf("NOTIFY_SMS=sns: %w", err)
		}
		n.sms = &snsSMS{client: sns.NewFromConfig(cfg), senderID: strings.TrimSpace(getenv("NOTIFY_SMS_SENDER_ID"))}
	default:
		return nil, fmt.Errorf("NOTIFY_SMS must be sns or simulator, not %q", p)
	}

	pub, priv, subj := strings.TrimSpace(getenv("VAPID_PUBLIC_KEY")), strings.TrimSpace(getenv("VAPID_PRIVATE_KEY")), strings.TrimSpace(getenv("VAPID_SUBJECT"))
	switch {
	case strings.EqualFold(strings.TrimSpace(getenv("NOTIFY_PUSH")), "simulator"):
		if !dev {
			return nil, errors.New("NOTIFY_PUSH=simulator sends nothing: it is for development only (GLASSBOX_DEV_KEYS=1)")
		}
		n.push, n.vapidPub = &simPush{}, "simulator-public-key"
	case pub != "" || priv != "" || subj != "":
		if pub == "" || priv == "" || subj == "" {
			return nil, errors.New("push needs all of VAPID_PUBLIC_KEY, VAPID_PRIVATE_KEY and VAPID_SUBJECT (a mailto: or https: contact); run `go run ./cmd/vapid-keys` for the key pair")
		}
		if !strings.HasPrefix(subj, "mailto:") && !strings.HasPrefix(subj, "https://") {
			return nil, errors.New("VAPID_SUBJECT must start with mailto: or https://")
		}
		n.push, n.vapidPub = &webPush{pub: pub, priv: priv, subject: subj}, pub
	}
	return n, nil
}

type snsSMS struct {
	client   *sns.Client
	senderID string
}

func (s *snsSMS) Send(ctx context.Context, phone, text string) error {
	attrs := map[string]snstypes.MessageAttributeValue{
		"AWS.SNS.SMS.SMSType": {DataType: aws.String("String"), StringValue: aws.String("Transactional")},
	}
	if s.senderID != "" {
		attrs["AWS.SNS.SMS.SenderID"] = snstypes.MessageAttributeValue{DataType: aws.String("String"), StringValue: aws.String(s.senderID)}
	}
	_, err := s.client.Publish(ctx, &sns.PublishInput{PhoneNumber: aws.String(phone), Message: aws.String(text), MessageAttributes: attrs})
	return err
}

type webPush struct{ pub, priv, subject string }

func (w *webPush) Send(ctx context.Context, to pushTarget, payload []byte) error {
	resp, err := webpush.SendNotificationWithContext(ctx, payload, &webpush.Subscription{Endpoint: to.Endpoint, Keys: webpush.Keys{P256dh: to.P256dh, Auth: to.Auth}},
		&webpush.Options{Subscriber: w.subject, VAPIDPublicKey: w.pub, VAPIDPrivateKey: w.priv, TTL: 24 * 3600, Urgency: webpush.UrgencyNormal})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 404 || resp.StatusCode == 410:
		return errPushGone
	case resp.StatusCode >= 300:
		return fmt.Errorf("the push service answered %d", resp.StatusCode)
	}
	return nil
}

// Simulators: nothing leaves the process. Tests read what was "sent".
type simSMS struct {
	mu   sync.Mutex
	Sent []struct{ To, Text string }
	Fail error
}

func (s *simSMS) Send(_ context.Context, phone, text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Fail != nil {
		return s.Fail
	}
	s.Sent = append(s.Sent, struct{ To, Text string }{phone, text})
	log.Printf("notify (simulated text): %d characters to a number ending %s", len(text), phone[max(0, len(phone)-2):])
	return nil
}

type simPush struct {
	mu   sync.Mutex
	Sent []struct {
		To      pushTarget
		Payload string
	}
	Gone map[string]bool // endpoints that answer "gone"
	Fail error
}

func (s *simPush) Send(_ context.Context, to pushTarget, payload []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Gone[to.Endpoint] {
		return errPushGone
	}
	if s.Fail != nil {
		return s.Fail
	}
	s.Sent = append(s.Sent, struct {
		To      pushTarget
		Payload string
	}{to, string(payload)})
	log.Printf("notify (simulated push): %d bytes", len(payload))
	return nil
}
