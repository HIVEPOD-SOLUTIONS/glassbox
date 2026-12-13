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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	"github.com/aws/aws-sdk-go-v2/service/sns/types"
	"github.com/aws/smithy-go"
)

// Trust model for sms.send (unchanged by this file): the destination number is an ARGUMENT the
// calling agent supplies, not something the gateway resolves from a case. The gateway authorises
// the call (a valid Biscuit token whose delegation grants sms.send) and logs args/result hashes, but
// it does not check that the number belongs to the case. With a real provider that means a
// compromised intake or support agent can text any number it names, at the charity's cost. The
// controls this file adds around that are: strict E.164 validation, an optional country-prefix
// allowlist (SMS_ALLOWED_PREFIXES), a segment cap (SMS_MAX_SEGMENTS), dedupe so a retry cannot text
// twice, and never logging numbers or bodies. Resolving the recipient server side from the case
// (so the agent cannot choose the number) would be the stronger design; it needs an API endpoint
// that releases the decrypted phone to the gateway and is not done here.

// SMSSender is an sms.send implementation. The simulator (SMSOutbox) and AWS SNS both fit it.
type SMSSender interface {
	Provider() string
	Send(ctx context.Context, c Call) (any, error)
}

// SNSPublisher is the slice of the SNS client the provider uses; tests supply a fake.
type SNSPublisher interface {
	Publish(ctx context.Context, in *sns.PublishInput, opts ...func(*sns.Options)) (*sns.PublishOutput, error)
}

// SMSConfig configures the AWS SNS provider.
type SMSConfig struct {
	SenderID        string        // optional; 1-11 alphanumerics with at least one letter
	MaxSegments     int           // required, > 0
	AllowedPrefixes []string      // optional E.164 prefixes such as "+254"; empty means any
	DedupeWindow    time.Duration // how long a send is remembered; 0 selects 10 minutes
}

var (
	e164Re     = regexp.MustCompile(`^\+[1-9][0-9]{6,14}$`)
	senderIDRe = regexp.MustCompile(`^[A-Za-z0-9]{1,11}$`)
	letterRe   = regexp.MustCompile(`[A-Za-z]`)
)

const (
	smsMaxChars       = 480 // same ceiling the simulator has always enforced
	smsMaxIdemKeyLen  = 128
	smsDedupeMaxItems = 10000
)

// SNSSMS sends through AWS SNS Publish with PhoneNumber (direct SMS, no topic).
type SNSSMS struct {
	client SNSPublisher
	cfg    SMSConfig
	now    func() time.Time
	salt   []byte // per-process key so logged number hashes cannot be brute-forced offline

	mu   sync.Mutex
	seen map[string]*smsEntry
}

type smsState int

const (
	smsPending smsState = iota
	smsSent
	smsUncertain // the provider call failed in a way that may still have delivered
)

type smsEntry struct {
	state     smsState
	expires   time.Time
	messageID string
	segments  int
}

// NewSNSSMS builds the provider around any SNSPublisher.
func NewSNSSMS(client SNSPublisher, cfg SMSConfig) (*SNSSMS, error) {
	if client == nil {
		return nil, errors.New("sms: no SNS client")
	}
	if cfg.MaxSegments <= 0 {
		return nil, errors.New("sms: SMS_MAX_SEGMENTS must be a positive integer (there is no default)")
	}
	if cfg.SenderID != "" && (!senderIDRe.MatchString(cfg.SenderID) || !letterRe.MatchString(cfg.SenderID)) {
		return nil, errors.New("sms: SMS_SENDER_ID must be 1-11 letters or digits with at least one letter")
	}
	for _, p := range cfg.AllowedPrefixes {
		if !regexp.MustCompile(`^\+[1-9][0-9]{0,5}$`).MatchString(p) {
			return nil, fmt.Errorf("sms: SMS_ALLOWED_PREFIXES entry %q is not like +254", p)
		}
	}
	if cfg.DedupeWindow <= 0 {
		cfg.DedupeWindow = 10 * time.Minute
	}
	salt := make([]byte, 32)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	return &SNSSMS{client: client, cfg: cfg, now: time.Now, salt: salt, seen: map[string]*smsEntry{}}, nil
}

// SMSSenderFromEnv returns the configured provider. SMS_PROVIDER unset or "simulator" gives the
// in-memory simulator; "aws-sns" gives SNS using the default AWS credential chain (so IRSA roles
// work) and the region the SDK resolves, or another account's SNS through SMS_ASSUME_ROLE_ARN
// (aws_role.go). Any other value is an error, so a typo cannot fall back
// to pretending messages were sent.
func SMSSenderFromEnv(ctx context.Context, getenv func(string) string) (SMSSender, error) {
	switch p := getenv("SMS_PROVIDER"); p {
	case "", "simulator":
		return &SimulatorSMS{Outbox: &SMSOutbox{}}, nil
	case "aws-sns":
		cfg := SMSConfig{SenderID: getenv("SMS_SENDER_ID")}
		n, err := strconv.Atoi(strings.TrimSpace(getenv("SMS_MAX_SEGMENTS")))
		if err != nil || n <= 0 {
			return nil, errors.New("sms: SMS_PROVIDER=aws-sns requires SMS_MAX_SEGMENTS, a positive integer (there is no default)")
		}
		cfg.MaxSegments = n
		for _, s := range strings.Split(getenv("SMS_ALLOWED_PREFIXES"), ",") {
			if s = strings.TrimSpace(s); s != "" {
				cfg.AllowedPrefixes = append(cfg.AllowedPrefixes, s)
			}
		}
		if w := strings.TrimSpace(getenv("SMS_DEDUPE_WINDOW_SECONDS")); w != "" {
			secs, err := strconv.Atoi(w)
			if err != nil || secs <= 0 {
				return nil, errors.New("sms: SMS_DEDUPE_WINDOW_SECONDS must be a positive integer")
			}
			cfg.DedupeWindow = time.Duration(secs) * time.Second
		}
		awsCfg, err := snsAWSConfig(ctx, getenv, realSTS)
		if err != nil {
			return nil, err
		}
		checkChannelRole(ctx, awsCfg, "SMS_ASSUME_ROLE_ARN", strings.TrimSpace(getenv("SMS_ASSUME_ROLE_ARN")))
		return NewSNSSMS(sns.NewFromConfig(awsCfg), cfg)
	default:
		return nil, fmt.Errorf("sms: unknown SMS_PROVIDER %q (use simulator or aws-sns)", p)
	}
}

// SimulatorSMS adapts the in-memory outbox to SMSSender, unchanged in behaviour.
type SimulatorSMS struct{ Outbox *SMSOutbox }

func (s *SimulatorSMS) Provider() string                              { return "simulator" }
func (s *SimulatorSMS) Send(ctx context.Context, c Call) (any, error) { return s.Outbox.send(ctx, c) }

func (s *SNSSMS) Provider() string { return "aws-sns" }

// maskNumber is what appears in logs in place of a number: a keyed hash, never the digits.
func (s *SNSSMS) maskNumber(to string) string {
	m := hmac.New(sha256.New, s.salt)
	m.Write([]byte(to))
	return hex.EncodeToString(m.Sum(nil))[:12]
}

func (s *SNSSMS) Send(ctx context.Context, c Call) (any, error) {
	var a struct {
		To             string `json:"to"`
		Text           string `json:"text"`
		IdempotencyKey string `json:"idempotency_key"`
	}
	if err := json.Unmarshal(c.Args, &a); err != nil || a.To == "" || strings.TrimSpace(a.Text) == "" {
		return nil, toolError{"sms.send needs to (E.164, like +254700000000) and text", http.StatusBadRequest}
	}
	if !e164Re.MatchString(a.To) {
		return nil, toolError{"sms.send: to must be an E.164 number like +254700000000", http.StatusBadRequest}
	}
	if len(s.cfg.AllowedPrefixes) > 0 {
		ok := false
		for _, p := range s.cfg.AllowedPrefixes {
			if strings.HasPrefix(a.To, p) {
				ok = true
				break
			}
		}
		if !ok {
			return nil, toolError{"sms.send: that country is not enabled for this deployment", http.StatusForbidden}
		}
	}
	if !utf8.ValidString(a.Text) || strings.ContainsRune(a.Text, 0) || utf8.RuneCountInString(a.Text) > smsMaxChars {
		return nil, toolError{fmt.Sprintf("sms.send: text must be valid UTF-8 of at most %d characters", smsMaxChars), http.StatusBadRequest}
	}
	if len(a.IdempotencyKey) > smsMaxIdemKeyLen {
		return nil, toolError{"sms.send: idempotency_key is too long", http.StatusBadRequest}
	}
	segs, _ := SMSSegments(a.Text)
	if segs > s.cfg.MaxSegments {
		return nil, toolError{fmt.Sprintf("sms.send: message would use %d segments; the limit is %d", segs, s.cfg.MaxSegments), http.StatusBadRequest}
	}

	// Dedupe. SNS direct SMS has no idempotency token (FIFO topics do not deliver to phone
	// numbers), so a retried tool call is remembered here. The key is the caller's own
	// idempotency_key if given, else the content; both are scoped to the delegation.
	var key string
	if a.IdempotencyKey != "" {
		key = sha256Hex("k", c.Verified.DelegationID, a.IdempotencyKey)
	} else {
		key = sha256Hex("c", c.Verified.DelegationID, a.To, a.Text)
	}
	now := s.now()
	s.mu.Lock()
	s.expireLocked(now)
	if e, ok := s.seen[key]; ok {
		defer s.mu.Unlock()
		switch e.state {
		case smsSent:
			return map[string]any{"queued": true, "provider": "aws-sns", "message_id": e.messageID, "segments": e.segments, "duplicate": true}, nil
		case smsPending:
			return nil, toolError{"sms.send: this message is already being sent", http.StatusConflict}
		default:
			return nil, toolError{"sms.send: an earlier attempt of this message may already have been delivered; not sending again", http.StatusConflict}
		}
	}
	if len(s.seen) >= smsDedupeMaxItems {
		s.mu.Unlock()
		return nil, toolError{"sms.send: too many recent messages, try again later", http.StatusTooManyRequests}
	}
	entry := &smsEntry{state: smsPending, expires: now.Add(s.cfg.DedupeWindow)}
	s.seen[key] = entry
	s.mu.Unlock()

	attrs := map[string]types.MessageAttributeValue{
		"AWS.SNS.SMS.SMSType": {DataType: aws.String("String"), StringValue: aws.String("Transactional")},
	}
	if s.cfg.SenderID != "" {
		attrs["AWS.SNS.SMS.SenderID"] = types.MessageAttributeValue{DataType: aws.String("String"), StringValue: aws.String(s.cfg.SenderID)}
	}
	out, err := s.client.Publish(ctx, &sns.PublishInput{PhoneNumber: aws.String(a.To), Message: aws.String(a.Text), MessageAttributes: attrs})
	masked := s.maskNumber(a.To)
	if err != nil {
		code, definite := classifySNSError(err)
		s.mu.Lock()
		if definite {
			delete(s.seen, key) // the provider refused it; a retry is safe
		} else {
			entry.state = smsUncertain
		}
		s.mu.Unlock()
		// Log the error class only: provider messages can echo the number or the body.
		log.Printf("gateway: sms send failed to=%s code=%s", masked, code)
		if code == "throttled" {
			return nil, toolError{"sms provider is busy, retry later", http.StatusTooManyRequests}
		}
		if definite {
			return nil, toolError{"sms provider refused the message", http.StatusBadGateway}
		}
		return nil, toolError{"sms provider did not confirm the send; it may have been delivered", http.StatusBadGateway}
	}
	id := aws.ToString(out.MessageId)
	s.mu.Lock()
	entry.state, entry.messageID, entry.segments = smsSent, id, segs
	s.mu.Unlock()
	log.Printf("gateway: sms sent to=%s sns_message_id=%s segments=%d", masked, id, segs)
	return map[string]any{"queued": true, "provider": "aws-sns", "message_id": id, "segments": segs}, nil
}

func (s *SNSSMS) expireLocked(now time.Time) {
	for k, e := range s.seen {
		if e.state != smsPending && now.After(e.expires) {
			delete(s.seen, k)
		}
	}
}

// classifySNSError returns a short code safe to log and whether the provider definitely did not
// send. Only an error response from SNS is definite; transport errors and timeouts are not.
func classifySNSError(err error) (code string, definite bool) {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		c := ae.ErrorCode()
		if strings.Contains(strings.ToLower(c), "throttl") {
			return "throttled", true
		}
		// Server-side faults can follow a partial success; treat only client faults as definite.
		if ae.ErrorFault() == smithy.FaultClient {
			return "rejected", true
		}
		return "provider_error", false
	}
	return "transport", false
}

func sha256Hex(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		fmt.Fprintf(h, "%d:%s|", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ---- segment counting ----

const gsm7Basic = "@£$¥èéùìòÇ\nØø\rÅåΔ_ΦΓΛΩΠΨΣΘΞÆæßÉ !\"#¤%&'()*+,-./0123456789:;<=>?¡ABCDEFGHIJKLMNOPQRSTUVWXYZÄÖÑÜ§¿abcdefghijklmnopqrstuvwxyzäöñüà"
const gsm7Ext = "\f^{}\\[~]|€"

var gsm7Set, gsm7ExtSet = func() (map[rune]bool, map[rune]bool) {
	b, e := map[rune]bool{}, map[rune]bool{}
	for _, r := range gsm7Basic {
		b[r] = true
	}
	for _, r := range gsm7Ext {
		e[r] = true
	}
	return b, e
}()

// SMSSegments counts the SMS segments text needs and the encoding used. GSM-7 holds 160 septets in
// one segment or 153 each when concatenated; characters in the extension table cost two septets.
// Any other character forces UCS-2: 70 UTF-16 code units, or 67 each when concatenated (characters
// beyond the BMP take two units).
func SMSSegments(text string) (segments int, encoding string) {
	septets := 0
	gsm := true
	for _, r := range text {
		switch {
		case gsm7Set[r]:
			septets++
		case gsm7ExtSet[r]:
			septets += 2
		default:
			gsm = false
		}
		if !gsm {
			break
		}
	}
	if gsm {
		if septets == 0 {
			return 0, "GSM-7"
		}
		if septets <= 160 {
			return 1, "GSM-7"
		}
		return (septets + 152) / 153, "GSM-7"
	}
	units := 0
	for _, r := range text {
		if r > 0xFFFF {
			units += 2
		} else {
			units++
		}
	}
	if units <= 70 {
		return 1, "UCS-2"
	}
	return (units + 66) / 67, "UCS-2"
}
