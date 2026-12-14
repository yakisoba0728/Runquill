import { describe, expect, it } from "vitest";
import { costBody, costDraft, costText, money, priced, rateText } from "./cost";

describe("usage cost", () => {
  it("formats money in the currency's own minor unit", () => {
    expect(money(12.346, "USD")).toBe("$12.35");
    expect(money(1234.6, "KRW")).toBe("₩1,235");
    expect(money(-0, "USD")).toBe("$0.00");
    expect(money(-2.4, "EUR")).toBe("-€2.40");
    expect(money(undefined, "USD")).toBe("—");
    expect(costText(3.5, true, "USD")).toBe("At least $3.50");
    expect(costText(undefined, true, "USD")).toBe("—");
    expect(rateText(0.008, "USD")).toBe("$0.008");
    expect(rateText(12, "KRW")).toBe("₩12");
  });

  it("knows which kinds of rate are set", () => {
    expect(priced(undefined)).toEqual({ own: false, github: false });
    expect(priced({ currency: "USD", github_minute: 0 })).toEqual({ own: false, github: true });
    expect(priced({ currency: "USD", pools: { gpu: { runner_hour: 2 } } })).toEqual({ own: true, github: false });
  });

  it("round-trips the rates through the form", () => {
    const rates = { currency: "KRW", runner_hour: 120, pools: { gpu: { runner_hour: 3000 }, arm: { github_minute: 11 } } };
    const draft = costDraft(rates);
    expect(draft.pools.map((row) => row.name)).toEqual(["arm", "gpu"]);
    expect(draft.githubMinute).toBe("");
    expect(costBody(draft)).toEqual(rates);
  });

  it("builds the PUT body and refuses what the server would", () => {
    const blank = costDraft(undefined);
    // No rate at all turns costs off.
    expect(costBody({ ...blank, currency: "usd" })).toBeNull();
    expect(costBody({ ...blank, currency: " usd ", runnerHour: "0", pools: [{ key: "a", name: "", runnerHour: "", githubMinute: "" }] }))
      .toEqual({ currency: "USD", runner_hour: 0 });
    expect(() => costBody({ ...blank, runnerHour: "1" })).toThrow("three-letter currency code");
    expect(() => costBody({ ...blank, currency: "USD", runnerHour: "-1" })).toThrow("from 0 to 1000000");
    expect(() => costBody({ ...blank, currency: "USD", githubMinute: "1e7" })).toThrow("from 0 to 1000000");
    const pool = (name: string) => ({ key: name, name, runnerHour: "1", githubMinute: "" });
    expect(() => costBody({ ...blank, currency: "USD", pools: [pool("GPU")] })).toThrow("lowercase letters");
    expect(() => costBody({ ...blank, currency: "USD", pools: [pool("gpu"), pool("gpu")] })).toThrow("different name");
    // A named pool without rates is dropped, like the server does.
    expect(costBody({ ...blank, currency: "USD", runnerHour: "1", pools: [{ key: "x", name: "gpu", runnerHour: "", githubMinute: "" }] }))
      .toEqual({ currency: "USD", runner_hour: 1 });
  });

  it("sends budgets only with a runner-hour rate to price them", () => {
    const rates = { currency: "USD", runner_hour: 0.05, daily_budget: 20, monthly_budget: 400 };
    expect(costBody(costDraft(rates))).toEqual(rates);
    const blank = costDraft(undefined);
    expect(() => costBody({ ...blank, currency: "USD", githubMinute: "0.008", dailyBudget: "20" })).toThrow("runner-hour rate");
    expect(() => costBody({ ...blank, currency: "USD", runnerHour: "1", monthlyBudget: "0" })).toThrow("budgets above 0");
    expect(() => costBody({ ...blank, dailyBudget: "5" })).toThrow("runner-hour rate");
  });
});
