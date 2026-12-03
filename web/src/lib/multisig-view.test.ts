import { describe, expect, it } from "vitest";
import { describeThreshold, proposalCommands, proposalsOf, shortAddr, votersOf } from "./multisig-view";

describe("multisig view", () => {
  it("reads the chain's own shapes", () => {
    expect(describeThreshold({ absolute_count: { weight: 2, total_weight: 3 } })).toBe("2 of 3");
    expect(votersOf({ voters: [{ addr: "me1a", weight: 1 }, { addr: "me1b", weight: 2 }] })).toEqual([{ addr: "me1a", weight: 1 }, { addr: "me1b", weight: 2 }]);
    expect(proposalsOf({ proposals: [{ id: 2, title: "No-op migrate", status: "executed" }, { id: 1, title: "Accept", status: "passed" }] })).toEqual([
      { id: 2, title: "No-op migrate", status: "executed" },
      { id: 1, title: "Accept", status: "passed" },
    ]);
  });

  it("never invents what it cannot read", () => {
    for (const bad of [undefined, null, 5, "x", [], {}, { absolute_count: {} }, { absolute_count: { weight: "2", total_weight: 3 } }, { threshold_quorum: { threshold: "0.5" } }]) {
      expect(describeThreshold(bad)).toBe("unknown");
    }
    expect(votersOf(null)).toEqual([]);
    expect(votersOf({ voters: [{ addr: 5, weight: 1 }, { addr: "me1a" }, null, "x"] })).toEqual([]);
    expect(proposalsOf({ proposals: [{ title: "no id", status: "open" }, null, { id: "3" }] })).toEqual([]);
    expect(proposalsOf({ proposals: [{ id: 4 }] })).toEqual([{ id: 4, title: "(untitled)", status: "unknown" }]);
  });

  it("shortens long addresses and leaves short ones", () => {
    expect(shortAddr("me16rqmnv7lhj73xs886jyh22sc7gzjhu68y7dk87")).toMatch(/^me16rqmnv7….{6}$/);
    expect(shortAddr("me1short")).toBe("me1short");
  });
});

describe("proposalCommands", () => {
  const c = "me1multisig";
  it("offers a vote on an open proposal, execution on a passed one, and nothing else", () => {
    expect(proposalCommands(c, { id: 7, title: "t", status: "open" })).toEqual({ vote: "chainctl multisig vote --contract me1multisig --proposal 7 --vote yes --yes" });
    expect(proposalCommands(c, { id: 7, title: "t", status: "passed" })).toEqual({ execute: "chainctl multisig execute --contract me1multisig --proposal 7 --yes" });
    for (const status of ["executed", "rejected", "unknown", ""]) expect(proposalCommands(c, { id: 7, title: "t", status })).toEqual({});
  });
  it("never builds a command from a bad id or no contract", () => {
    expect(proposalCommands(c, { id: -1, title: "t", status: "open" })).toEqual({});
    expect(proposalCommands(c, { id: 1.5, title: "t", status: "open" })).toEqual({});
    expect(proposalCommands("", { id: 1, title: "t", status: "open" })).toEqual({});
  });
});
