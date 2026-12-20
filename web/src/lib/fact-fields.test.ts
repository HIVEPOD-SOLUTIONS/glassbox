import { describe, expect, it } from "vitest";
import { schemaFields } from "./fact-fields";

describe("schemaFields", () => {
  it("asks questions in the order of the schema's required list, not the key order the API sends", () => {
    const schema = {
      type: "object",
      required: ["weeks", "months", "loan"],
      properties: {
        extra: { type: "number" },
        loan: { type: "number" },
        months: { type: "integer" },
        weeks: { type: "integer" },
      },
    };
    expect(schemaFields(schema as never).map((f) => f.key)).toEqual(["weeks", "months", "loan", "extra"]);
  });
});
