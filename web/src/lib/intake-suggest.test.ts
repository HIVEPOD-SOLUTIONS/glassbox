import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError, suggestFacts } from "./api";
import { applySuggestions, readerFits, type FactField } from "./fact-fields";

const field = (key: string, integer = false): FactField => ({ key, label: key, hint: "", integer, required: true });
const fields = [field("monthly_income_usd"), field("arrears_months", true), field("arrears_usd"), field("household_size", true)];

describe("applySuggestions", () => {
  it("fills empty fields and lists them as suggested", () => {
    const r = applySuggestions({}, { monthly_income_usd: 200, arrears_months: 2 }, fields);
    expect(r.values).toEqual({ monthly_income_usd: "200", arrears_months: "2" });
    expect(r.suggested).toEqual(["monthly_income_usd", "arrears_months"]);
  });

  it("never overwrites what the applicant typed", () => {
    const r = applySuggestions({ monthly_income_usd: "350", arrears_usd: "0" }, { monthly_income_usd: 200, arrears_usd: 90 }, fields);
    expect(r.values).toEqual({ monthly_income_usd: "350", arrears_usd: "0" });
    expect(r.suggested).toEqual([]);
  });

  it("treats a blank or spaces-only entry as empty", () => {
    const r = applySuggestions({ household_size: "  " }, { household_size: 4 }, fields);
    expect(r.values.household_size).toBe("4");
  });

  it("ignores keys that are not fields the page shows", () => {
    const r = applySuggestions({}, { favourite_colour: 3, household_size: 5 }, [field("household_size", true)]);
    expect(r.values).toEqual({ household_size: "5" });
    expect(r.suggested).toEqual(["household_size"]);
    expect(applySuggestions({}, { arrears_usd: 10 }, [field("household_size", true)]).suggested).toEqual([]);
  });

  it("handles zero and decimals", () => {
    const r = applySuggestions({}, { arrears_usd: 0, monthly_income_usd: 199.5 }, fields);
    expect(r.values).toEqual({ arrears_usd: "0", monthly_income_usd: "199.5" });
    expect(r.suggested).toEqual(["monthly_income_usd", "arrears_usd"]);
  });

  it("does not change the object it was given", () => {
    const current = { household_size: "2" };
    applySuggestions(current, { arrears_months: 1 }, fields);
    expect(current).toEqual({ household_size: "2" });
  });
});

describe("suggestFacts", () => {
  afterEach(() => vi.unstubAllGlobals());
  const reply = (status: number, body: unknown) => vi.fn(async () => new Response(JSON.stringify(body), { status }));

  it("posts the text as JSON and returns the reader's answer", async () => {
    const answer = { facts: { monthly_income_usd: 200 }, missing: ["arrears_usd"], reader: "heuristic-extractor" };
    const f = reply(200, answer);
    vi.stubGlobal("fetch", f);
    expect(await suggestFacts("I earn 200 a month")).toEqual(answer);
    const [url, init] = f.mock.calls[0] as unknown as [string, RequestInit];
    expect(url.endsWith("/v1/intake/suggest")).toBe(true);
    expect(init.method).toBe("POST");
    expect(JSON.parse(init.body as string)).toEqual({ text: "I earn 200 a month" });
  });

  it("surfaces the service's own message as an ApiError", async () => {
    vi.stubGlobal("fetch", reply(429, { error: "Too many tries. Please wait a minute." }));
    const err = await suggestFacts("x").catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err.message).toBe("Too many tries. Please wait a minute.");
    expect(err.status).toBe(429);
  });
});

describe("applySuggestions after the applicant changed their words", () => {
  const f = fields;
  it("reads again the numbers it filled in earlier and the applicant left alone, and keeps the ones they edited or typed", () => {
    const first = { monthly_income_usd: 200, arrears_months: 2 };
    const afterFirst = applySuggestions({ household_size: "3" }, first, f);
    expect(afterFirst.suggested.sort()).toEqual(["arrears_months", "monthly_income_usd"]);
    // The applicant edits the income, leaves the months alone, then rewrites their story.
    const edited = { ...afterFirst.values, monthly_income_usd: "250" };
    const again = applySuggestions(edited, { arrears_months: 3, arrears_usd: 300 }, f, { facts: first, keys: afterFirst.suggested });
    expect(again.values.monthly_income_usd).toBe("250"); // theirs now
    expect(again.values.arrears_months).toBe("3"); // read again
    expect(again.values.arrears_usd).toBe("300");
    expect(again.values.household_size).toBe("3"); // typed by them, never touched
    expect(again.suggested.sort()).toEqual(["arrears_months", "arrears_usd", "monthly_income_usd"]);
  });

  it("clears an earlier number the new words no longer give, rather than leaving a stale one", () => {
    const first = { arrears_months: 2 };
    const afterFirst = applySuggestions({}, first, f);
    const again = applySuggestions(afterFirst.values, {}, f, { facts: first, keys: afterFirst.suggested });
    expect(again.values.arrears_months).toBe("");
    expect(again.suggested).toEqual([]);
  });
});

describe("readerFits", () => {
  it("is true for a programme that asks for any of the facts the reader reads, and false for one that asks for others", () => {
    expect(readerFits(fields)).toBe(true);
    expect(readerFits([field("household_size", true), field("weeks_saved", true)])).toBe(true);
    expect(readerFits([field("weeks_saved", true), field("has_shares_account", true), field("guarantor_form_done", true)])).toBe(false);
    expect(readerFits([])).toBe(false);
  });
});
