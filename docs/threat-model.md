# Threat model

To be written (spec section 13). Cover, for each: assets at risk, attack paths, controls, residual risk.

Planned bounties for log equivocation and vulnerability reports: [rewards.md](rewards.md) (not built).

## Compromised agent
<!-- Prompt injection, poisoned tool output. Controls: gateway approval match, Biscuit caps, contract caps. -->

## Compromised server
<!-- Attacker controls API/gateway host. Controls: contract-level caps and once-per-case, offline root key. -->

## Malicious insider
<!-- Staff publishes a bad rule or approves fraud. Controls: named signer on rule.publish, human review threshold, public log. -->

## Malicious applicant
<!-- Duplicate identities, false facts, injection in documents. Controls: duplicate detection, confirmation step, red-team suite. -->

## Chain outage
<!-- ME Network unavailable. Controls: log keeps working, anchoring retries, payouts queue. -->
