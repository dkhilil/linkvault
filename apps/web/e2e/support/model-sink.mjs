// Minimal OpenAI-compatible model provider for the chat e2e tests
// (e2e/tests/chat). Accepts any API key.
// - POST /embeddings: bags of words (each word lights one of 1024 dimensions),
//   so texts sharing words are near, as the server's Go test fake does.
// - POST /chat/completions with "stream": the fixed ANSWER below, in pieces.
// - POST /chat/completions without it (the JSON requests: titles, summaries,
//   filing suggestions): one object holding every field those read. The title
//   is "Notes on <topic>" for the first "topic..." word in the conversation,
//   so a test can tell it from the server's fallback (the question itself).
// - GET /models/list: DeepInfra's model list, the part recorded for the Go
//   tests (apps/server/internal/chat/testdata/deepinfra-models.json).
//
// Usage: node apps/web/e2e/support/model-sink.mjs <port>
// Point the server at it with CHAT_API_URL=http://127.0.0.1:<port>,
// CHAT_MODELS_URL=http://127.0.0.1:<port>/models/list and any CHAT_API_KEY.
import { readFileSync } from "node:fs";
import http from "node:http";

const port = Number(process.argv[2] || 4010);
const DIMENSIONS = 1024;

const MODEL_LIST = readFileSync(
  new URL(
    "../../../server/internal/chat/testdata/deepinfra-models.json",
    import.meta.url
  )
);

// Cites [1] so a stored source shows as a citation; "quokka" is a word only
// the answer has, for searching chats by their messages (support/chat.ts).
const ANSWER =
  "Your bookmarks mention a quokka named Biscuit [1]. Nothing else matched.";

// FNV-1a, 32 bits, as Go's hash/fnv
const fnv1a = (word) => {
  let hash = 0x811c9dc5;
  for (const byte of Buffer.from(word, "utf8")) {
    hash ^= byte;
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash;
};

const embed = (text) => {
  const vector = new Array(DIMENSIONS).fill(0);
  for (const word of text
    .toLowerCase()
    .split(/[^a-z0-9]+/)
    .filter(Boolean))
    vector[fnv1a(word) % DIMENSIONS] += 1;
  const norm = Math.sqrt(vector.reduce((sum, x) => sum + x * x, 0));
  if (norm === 0) {
    vector[0] = 1;
    return vector;
  }
  return vector.map((x) => x / norm);
};

const topicOf = (messages) => {
  const text = messages.map((message) => message.content ?? "").join("\n");
  return text.match(/\btopic[a-z0-9]+\b/i)?.[0];
};

const readBody = (req) =>
  new Promise((resolve, reject) => {
    let data = "";
    req.setEncoding("utf8");
    req.on("data", (chunk) => (data += chunk));
    req.on("end", () => resolve(data));
    req.on("error", reject);
  });

const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

const json = (res, status, value) => {
  res.writeHead(status, { "Content-Type": "application/json" });
  res.end(JSON.stringify(value));
};

http
  .createServer(async (req, res) => {
    // Public, like DeepInfra's: no key.
    if (req.method === "GET" && req.url === "/models/list") {
      res.writeHead(200, { "Content-Type": "application/json" });
      return res.end(MODEL_LIST);
    }

    if (req.method !== "POST" || !req.headers.authorization)
      return json(res, 401, { error: { message: "no key" } });

    let body;
    try {
      body = JSON.parse(await readBody(req));
    } catch {
      return json(res, 400, { error: { message: "bad JSON" } });
    }

    if (req.url === "/embeddings") {
      const inputs = Array.isArray(body.input) ? body.input : [body.input];
      return json(res, 200, {
        data: inputs.map((input, index) => ({
          index,
          embedding: embed(String(input)),
        })),
      });
    }

    if (req.url !== "/chat/completions")
      return json(res, 404, { error: { message: "not found" } });

    const messages = Array.isArray(body.messages) ? body.messages : [];

    if (!body.stream) {
      const topic = topicOf(messages);
      const content = JSON.stringify({
        title: topic ? `Notes on ${topic}` : "Notes on your bookmarks",
        summary: `The user asked about ${
          topic ?? "their bookmarks"
        }; the answer mentioned a quokka named Biscuit.`,
        collection: 0,
        alternatives: [],
        tags: [],
        sure: false,
      });
      return json(res, 200, {
        choices: [{ message: { role: "assistant", content } }],
      });
    }

    res.writeHead(200, {
      "Content-Type": "text/event-stream",
      "Cache-Control": "no-cache",
    });
    const words = ANSWER.split(/(?<= )/);
    for (const word of words) {
      if (res.destroyed) return;
      res.write(
        `data: ${JSON.stringify({
          choices: [{ delta: { content: word } }],
        })}\n\n`
      );
      await sleep(20);
    }
    res.end("data: [DONE]\n\n");
  })
  .listen(port, "127.0.0.1", () =>
    console.log(`model-sink listening on http://127.0.0.1:${port}`)
  );
