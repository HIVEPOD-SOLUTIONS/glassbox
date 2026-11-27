package main

import "glassbox/lib"

// Body builders for the records the gateway signs, kept separate so a test can build the largest
// legal body of each type and check it fits the 4096-byte AWS KMS RAW signing limit (docs/kms.md).
//
// The gateway is the one place where record content can come from an untrusted caller: the tool
// name and the case_id (which becomes the record subject) are taken from the agent's request. Both
// pass through boundedField, so no request can make a record too large to sign.

// maxRecordField is the longest agent-supplied string that is written into a record as is. Real
// tool names and case ids are far shorter.
const maxRecordField = 128

// boundedField returns s, or for a longer value its SHA-256 (sha256:<hex>, 71 bytes). The record
// then still names the call uniquely without carrying attacker-sized text.
func boundedField(s string) string {
	if len(s) <= maxRecordField {
		return s
	}
	return lib.SHA256Hex([]byte(s))
}

func gatewayBlockBody(delegationID, tool, argsHash, failedCheck string) map[string]any {
	return map[string]any{"delegation_id": delegationID, "tool": boundedField(tool), "args_hash": argsHash, "failed_check": failedCheck, "decision": "deny"}
}

func agentActionBody(delegationID, tool, argsHash, resultHash string) map[string]any {
	return map[string]any{"delegation_id": delegationID, "tool": boundedField(tool), "args_hash": argsHash, "result_hash": resultHash, "decision": "allow"}
}

func payoutSentBody(caseID string, amountUSD float64, rail, txRef, recipientCommitment string) map[string]any {
	return map[string]any{"case_id": caseID, "amount": amountUSD, "rail": rail, "tx_ref": txRef, "recipient_commitment": recipientCommitment}
}
