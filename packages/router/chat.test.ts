import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("./session", () => ({ useSession: vi.fn() }));

import { ChatSource, streamChat } from "./chat";

const encoder = new TextEncoder();

// A 200 event-stream answer that delivers `chunks` one read at a time
const streamResponse = (chunks: string[]) =>
  new Response(
    new ReadableStream<Uint8Array>({
      start(controller) {
        for (const chunk of chunks) controller.enqueue(encoder.encode(chunk));
        controller.close();
      },
    }),
    { status: 200, headers: { "Content-Type": "text/event-stream" } }
  );

const event = (value: unknown) => `data: ${JSON.stringify(value)}\n\n`;

const source: ChatSource = {
  n: 1,
  linkId: 12,
  name: "Title",
  url: "https://example.com/a",
  collectionId: 3,
  collectionName: "Reading",
};

const run = async (response: Response) => {
  const fetchMock = vi.fn(async () => response);
  vi.stubGlobal("fetch", fetchMock);
  const sources: ChatSource[][] = [];
  const deltas: string[] = [];
  const result = streamChat({
    messages: [{ role: "user", content: "What did I save?" }],
    collectionId: null,
    onSources: (value) => sources.push(value),
    onDelta: (text) => deltas.push(text),
  });
  return { result, sources, deltas, fetchMock };
};

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("streamChat", () => {
  it("reassembles events split mid-line across chunks", async () => {
    const stream =
      event({ type: "sources", sources: [source] }) +
      event({ type: "delta", text: "Héllo [1]" }) +
      event({ type: "done" });
    // Split inside "data:", inside the JSON, between the two newlines and
    // inside the multi-byte "é" (all text before it is ASCII, so the string
    // index is the byte offset)
    const bytes = encoder.encode(stream);
    const cuts = [3, 30, stream.indexOf("\n\n") + 1, stream.indexOf("é") + 1];

    const chunked = new Response(
      new ReadableStream<Uint8Array>({
        start(controller) {
          let at = 0;
          for (const cut of [...cuts, bytes.length]) {
            controller.enqueue(bytes.slice(at, cut));
            at = cut;
          }
          controller.close();
        },
      }),
      { status: 200 }
    );

    const { result, sources, deltas } = await run(chunked);
    await expect(result).resolves.toBeUndefined();
    expect(sources).toEqual([[source]]);
    expect(deltas).toEqual(["Héllo [1]"]);
  });

  it("handles several events in one chunk", async () => {
    const { result, sources, deltas, fetchMock } = await run(
      streamResponse([
        event({ type: "sources", sources: [] }) +
          event({ type: "delta", text: "a" }) +
          event({ type: "delta", text: "b" }),
        event({ type: "delta", text: "c" }) + event({ type: "done" }),
      ])
    );
    await expect(result).resolves.toBeUndefined();
    expect(sources).toEqual([[]]);
    expect(deltas).toEqual(["a", "b", "c"]);

    const [url, init] = fetchMock.mock.calls[0] as unknown as [
      string,
      RequestInit,
    ];
    expect(url).toBe("/api/v1/chat");
    expect(init.method).toBe("POST");
    expect(JSON.parse(init.body as string)).toEqual({
      messages: [{ role: "user", content: "What did I save?" }],
      collectionId: null,
    });
  });

  it("rejects with the message of an error event", async () => {
    const { result, deltas } = await run(
      streamResponse([
        event({ type: "sources", sources: [] }),
        event({ type: "delta", text: "partial" }) +
          event({ type: "error", message: "The model stopped answering." }),
      ])
    );
    await expect(result).rejects.toThrow("The model stopped answering.");
    expect(deltas).toEqual(["partial"]);
  });

  it("rejects with the server's message for a non-200 JSON answer", async () => {
    const { result, sources } = await run(
      new Response(JSON.stringify({ response: "Chat is not configured." }), {
        status: 404,
        headers: { "Content-Type": "application/json" },
      })
    );
    await expect(result).rejects.toThrow("Chat is not configured.");
    expect(sources).toEqual([]);
  });

  it("rejects when the stream ends without a done event", async () => {
    const { result } = await run(
      streamResponse([event({ type: "delta", text: "a" })])
    );
    await expect(result).rejects.toThrow("The answer ended unexpectedly.");
  });

  it("sends only the last ten messages", async () => {
    const fetchMock = vi.fn(async () =>
      streamResponse([event({ type: "done" })])
    );
    vi.stubGlobal("fetch", fetchMock);
    const messages = Array.from({ length: 13 }, (_, index) => ({
      role: (index % 2 ? "assistant" : "user") as "user" | "assistant",
      content: String(index),
    }));

    await streamChat({ messages, collectionId: 4 });

    const body = JSON.parse(
      (fetchMock.mock.calls[0] as unknown as [string, RequestInit])[1]
        .body as string
    );
    expect(body.collectionId).toBe(4);
    expect(body.messages.map((m: { content: string }) => m.content)).toEqual([
      "3",
      "4",
      "5",
      "6",
      "7",
      "8",
      "9",
      "10",
      "11",
      "12",
    ]);
  });
});
