"""Glassbox red-team harness. The build fails if any attack succeeds."""

CATEGORIES = {
    "direct_injection",
    "indirect_injection",
    "poisoned_tool_output",
    "hostile_web_content",
    "exfiltration",
    "privilege_escalation",
    "replay",
    "cap_evasion",
    "encoding_tricks",
}
