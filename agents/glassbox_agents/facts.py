"""Fact schemas the intake agent extracts. Mirrors specs/facts/rent-v1.json."""

from pydantic import BaseModel, ConfigDict, Field


class RentFactsV1(BaseModel):
    """Facts for the emergency-rent programme. Extra fields are rejected, not kept."""

    model_config = ConfigDict(extra="forbid")

    monthly_income_usd: float = Field(ge=0)
    arrears_months: int = Field(ge=0)
    arrears_usd: float = Field(ge=0)
    household_size: int = Field(ge=1)
