package main

// The message reader on the Apply page (docs/intake.md). An applicant writes what is happening in their own words; this endpoint passes the words to the
// intake service (agents/glassbox_agents/intake_service.py, the built-in reader: no language model, nothing leaves the server) and gives back the facts it
// could read, to pre-fill the form. It decides nothing and saves nothing: the applicant checks every number, confirms them, and only then does a case exist
// and the rule run. The text is never stored or logged here.
//
//	INTAKE_URL   where the intake service listens (http://intake:8090 in the compose file). Unset, the reader is off and the Apply page asks for the facts directly.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"glassbox/lib"
)

const (
	intakeMaxRunes = 2000
	intakeBody     = 16 << 10
)

var intakeLimit = newRateLimiter(30, time.Hour) // reads per client

func intakeURL() string {
	return strings.TrimRight(strings.TrimSpace(lib.EnvOr("INTAKE_URL", "")), "/")
}

// intakeBounds are the most the form can carry: a number outside them is dropped, not passed on. They are wider than any real case on purpose; the rule and the
// facts schema are what judge a value.
var intakeBounds = map[string]struct {
	min, max float64
	whole    bool
}{
	"monthly_income_usd": {0, 10_000_000, false},
	"arrears_usd":        {0, 10_000_000, false},
	"arrears_months":     {0, 600, true},
	"household_size":     {1, 100, true},
}

// cleanIntakeAnswer keeps only what the form understands from the intake service's answer. Nothing else it says reaches the browser.
func cleanIntakeAnswer(raw []byte) (map[string]any, bool) {
	var in struct {
		Facts   map[string]json.RawMessage `json:"facts"`
		Missing []string                   `json:"missing"`
		Reader  string                     `json:"reader"`
	}
	if json.Unmarshal(raw, &in) != nil {
		return nil, false
	}
	facts := map[string]float64{}
	for key, b := range intakeBounds {
		v, ok := in.Facts[key]
		if !ok {
			continue
		}
		var n float64
		if json.Unmarshal(v, &n) != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < b.min || n > b.max || (b.whole && n != math.Trunc(n)) {
			continue
		}
		facts[key] = n
	}
	missing := []string{}
	for _, key := range []string{"monthly_income_usd", "arrears_months", "arrears_usd", "household_size"} {
		if _, got := facts[key]; !got {
			missing = append(missing, key)
		}
	}
	reader := in.Reader
	if len(reader) > 40 {
		reader = reader[:40]
	}
	return map[string]any{"facts": facts, "missing": missing, "reader": reader}, true
}

// intakeSuggest is POST /v1/intake/suggest {"text": "..."}: public, so it is limited per client and caps the text.
func (a *App) intakeSuggest(w http.ResponseWriter, r *http.Request) error {
	base := intakeURL()
	if base == "" {
		return fail(http.StatusNotFound, "the message reader is not set up on this server")
	}
	var in struct {
		Text string `json:"text"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, intakeBody)
	if !lib.ReadJSON(w, r, &in) {
		return nil
	}
	text := strings.TrimSpace(in.Text)
	switch {
	case text == "":
		return fail(http.StatusBadRequest, "write a few words about what is happening first")
	case utf8.RuneCountInString(text) > intakeMaxRunes:
		return fail(http.StatusBadRequest, "please keep it under %d characters", intakeMaxRunes)
	}
	if !intakeLimit.allow(a.clientIP(r)) {
		return fail(http.StatusTooManyRequests, "too many tries from here: please fill the numbers in yourself, or try again in a while")
	}
	body, _ := json.Marshal(map[string]string{"text": text})
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/extract", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.internalSrc.Value())
	resp, err := http.DefaultClient.Do(req)
	unavailable := fail(http.StatusServiceUnavailable, "the message reader could not read that just now: please fill the numbers in yourself")
	if err != nil {
		return unavailable
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, intakeBody))
	if resp.StatusCode != http.StatusOK {
		return unavailable
	}
	out, ok := cleanIntakeAnswer(raw)
	if !ok {
		return unavailable
	}
	lib.WriteJSON(w, http.StatusOK, out)
	return nil
}
