package main

import "strings"

// stackStatus says which parts of this deployment are still simulated, so the web app can show an honest label
// instead of a fixed one. It reads the same variables the other services read (they share one .env.vm) and
// returns names only, never a value: the answer is public, on GET /v1/charity.
//
// An empty list means nothing is simulated. The list is not a security check; each service refuses unsafe
// settings itself. It only tells a visitor what they are looking at.
func stackStatus(getenv func(string) string) []string {
	simulated := []string{}
	if getenv("GLASSBOX_DEV_KEYS") == "1" {
		simulated = append(simulated, "signing keys")
	}
	if rail := strings.TrimSpace(getenv("PAYOUT_RAIL")); rail == "" || rail == "simulated" || rail == "simulated-async" {
		simulated = append(simulated, "payouts")
	}
	if chain := strings.TrimSpace(getenv("ANCHOR_CHAIN")); chain == "" || chain == "mock" {
		simulated = append(simulated, "anchoring")
	}
	if strings.TrimSpace(getenv("DONATION_MODE")) == "demo" {
		simulated = append(simulated, "donations")
	}
	// A channel that is switched off sends nothing, so it is not "simulated".
	if channelOn("SMS_ENABLED") && isSimulatedProvider(getenv("SMS_PROVIDER")) {
		simulated = append(simulated, "text messages")
	}
	if channelOn("EMAIL_ENABLED") && isSimulatedProvider(getenv("EMAIL_PROVIDER")) {
		simulated = append(simulated, "email")
	}
	return simulated
}

func isSimulatedProvider(p string) bool {
	p = strings.TrimSpace(p)
	return p == "" || p == "simulator"
}
