import { describe, expect, it } from "vitest";
import type { ChatModel } from "@linkwarden/router/chat";
import {
  filterModels,
  formatContext,
  formatPrice,
  ModelFilters,
} from "./chatModels";

const model = (id: string, change: Partial<ChatModel> = {}): ChatModel => ({
  id,
  inputPrice: 0.1,
  outputPrice: 0.5,
  context: 131072,
  tags: [],
  compatible: true,
  ...change,
});

const none: ModelFilters = {
  compatible: false,
  reasoning: false,
  priceLimit: false,
  maxPrice: 1,
};

const ids = (models: ChatModel[]) => models.map((m) => m.id);

describe("filterModels", () => {
  const models = [
    model("cheap", { outputPrice: 0.18, tags: ["reasoning"] }),
    model("at-limit", { outputPrice: 1 }),
    model("dear", { outputPrice: 10, tags: ["reasoning"] }),
    model("no-json", { compatible: false, outputPrice: 0.2 }),
    // A reranker: billed by input only
    model("reranker", { outputPrice: null, inputPrice: 0.025 }),
    model("unpriced", { outputPrice: null, inputPrice: null }),
  ];

  it("keeps everything without filters", () => {
    expect(ids(filterModels(models, none))).toEqual(ids(models));
  });

  it("combines the presets", () => {
    expect(
      ids(filterModels(models, { ...none, compatible: true }))
    ).not.toContain("no-json");
    expect(ids(filterModels(models, { ...none, reasoning: true }))).toEqual([
      "cheap",
      "dear",
    ]);
    expect(
      ids(
        filterModels(models, {
          ...none,
          compatible: true,
          reasoning: true,
          priceLimit: true,
        })
      )
    ).toEqual(["cheap"]);
  });

  it("limits the output price, or the input price of models without one, including the limit itself", () => {
    expect(
      ids(filterModels(models, { ...none, priceLimit: true, maxPrice: 1 }))
    ).toEqual(["cheap", "at-limit", "no-json", "reranker"]);
    expect(
      ids(filterModels(models, { ...none, priceLimit: true, maxPrice: 0.02 }))
    ).toEqual([]);
  });
});

describe("formatPrice", () => {
  it("shows cents, and tenths of a cent under ten cents", () => {
    expect(formatPrice(0.36)).toBe("$0.36");
    expect(formatPrice(0.4)).toBe("$0.40");
    expect(formatPrice(10)).toBe("$10.00");
    expect(formatPrice(0.025)).toBe("$0.025");
    expect(formatPrice(0.06)).toBe("$0.06");
    expect(formatPrice(0)).toBe("$0.00");
  });
});

describe("formatContext", () => {
  it("reads powers of two in binary units and round sizes in decimal", () => {
    expect(formatContext(1048576)).toBe("1M");
    expect(formatContext(262144)).toBe("256K");
    expect(formatContext(202752)).toBe("198K");
    expect(formatContext(128000)).toBe("128K");
    expect(formatContext(10240)).toBe("10K");
    expect(formatContext(500)).toBe("500");
  });
});
