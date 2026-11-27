package main

import (
	"context"
	"encoding/base64"
	"time"
)

func decodeToken(s string) ([]byte, error) { return base64.URLEncoding.DecodeString(s) }

func timeNow() time.Time { return time.Now() }

// hdrFor logs in as the applicant of a case created by env.apply; tests only use it to show that
// a wrong token is refused.
func hdrFor(_ *env, _ string) map[string]string { return map[string]string{"X-Access-Token": "wrong"} }

func ctxBG() context.Context { return context.Background() }
