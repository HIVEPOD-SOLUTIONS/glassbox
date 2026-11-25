"""Glassbox agents.

Plain Python orchestration (a loop over model calls and tool calls), no heavy framework.
State lives in Postgres. Every tool call goes through the gateway with the agent's
Biscuit token; agents hold no DB credentials, wallet keys or API keys.

Hardening rules (spec section 9):
- Applicant text and documents go inside delimited data blocks, never into instructions.
- Fact extraction uses strict JSON-schema structured output; anything outside is dropped.
- Each agent's system prompt, model digest and tool list are versioned and logged.
- Every model call produces an inference receipt.
"""
