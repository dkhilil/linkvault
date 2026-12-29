import type { ChatModel } from "@linkwarden/router/chat";

// The preset filters above a model picker.
export type ModelFilters = {
  // Only the models LinkVault can use in this role
  compatible: boolean;
  // Only models tagged as reasoning
  reasoning: boolean;
  // Only models at most maxPrice dollars per million tokens
  priceLimit: boolean;
  maxPrice: number;
};

export function filterModels(models: ChatModel[], filters: ModelFilters) {
  return models.filter((model) => {
    if (filters.compatible && !model.compatible) return false;
    if (filters.reasoning && !model.tags.includes("reasoning")) return false;
    if (filters.priceLimit) {
      // The output price, or the input price of models billed by input
      // only (rerankers)
      const price = model.outputPrice ?? model.inputPrice;
      // A model without a price can't be shown to be under the limit
      if (price === null || price > filters.maxPrice) return false;
    }
    return true;
  });
}

// DeepInfra's tags that describe how it serves a model (its OpenAI-style
// API, its own hardware, its priority and flex tiers, its front page)
// rather than what the model can do.
const servingTags: Record<string, true> = {
  openai: true,
  "cc-native": true,
  priority: true,
  flex: true,
  featured: true,
};

// A model's tags worth showing next to it.
export function modelTags(model: ChatModel) {
  return model.tags.filter((tag) => servingTags[tag] !== true);
}

// Dollars, to the cent, or to a tenth of a cent below ten cents, where
// most embedding and reranking prices are: $0.36, $0.025, $10.00.
export function formatPrice(price: number) {
  const digits =
    price < 0.1 ? price.toFixed(3).replace(/0$/, "") : price.toFixed(2);
  return `$${digits}`;
}

// Token counts as model cards write them: 1M, 256K, 128K. Round decimal
// sizes are read in decimal units (128000 is 128K), others in binary
// (262144 is 256K).
export function formatContext(tokens: number) {
  const k = tokens % 1000 === 0 ? 1000 : 1024;
  if (tokens >= k * k) return `${+(tokens / (k * k)).toFixed(1)}M`;
  if (tokens >= k) return `${+(tokens / k).toFixed(1)}K`;
  return String(tokens);
}
