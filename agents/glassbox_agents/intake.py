"""Intake agent.

Tools (through the gateway): sms.send, application.read, facts.save_draft.
Cannot: decide, pay, or read other cases.
"""

from .facts import RentFactsV1


def wrap_applicant_data(text: str) -> str:
    """Put applicant-supplied text in a delimited data block. Never concatenate into instructions."""
    return f"<applicant_data>\n{text}\n</applicant_data>"


def extract_facts(application_text: str) -> RentFactsV1:
    """Call the model with strict structured output, validate, and return draft facts.

    The applicant must confirm these before the rules engine runs.
    """
    raise NotImplementedError
