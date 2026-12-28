import { afterEach, describe, expect, it, Mock, vi } from "vitest";

vi.mock("./session", () => ({ useSession: vi.fn() }));

import { ChatMessage, ChatSource, ChatThread, streamChat } from "./chat";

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

const thread: ChatThread = {
  id: 7,
  title: "",
  pinned: false,
  collectionId: null,
  createdAt: "2026-12-28T10:00:00.000Z",
  updatedAt: "2026-12-28T10:00:00.000Z",
};

const message = (
  id: number,
  role: ChatMessage["role"],
  content: string
): ChatMessage => ({
  id,
  role,
  content,
  sources: [],
  recalled: [],
  stopped: false,
  createdAt: "2026-12-28T10:00:00.000Z",
});

const question = message(1, "user", "What did I save?");
const answer = message(2, "assistant", "Héllo [1]");

const run = async (response: Response) => {
  const fetchMock = vi.fn(async () => response);
  vi.stubGlobal("fetch", fetchMock);
  const events: unknown[][] = [];
  const result = streamChat({
    content: "What did I save?",
    collectionId: null,
    onThread: (value) => events.push(["thread", value]),
    onUser: (value) => events.push(["user", value]),
    onRecalled: (value) => events.push(["recalled", value]),
    onSources: (value) => events.push(["sources", value]),
    onDelta: (text) => events.push(["delta", text]),
    onTitle: (title) => events.push(["title", title]),
  });
  return { result, events, fetchMock };
};

const requestBody = (fetchMock: Mock) =>
  JSON.parse(
    (fetchMock.mock.calls[0] as unknown as [string, RequestInit])[1]
      .body as string
  );

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("streamChat", () => {
  it("reassembles events split mid-line across chunks", async () => {
    const stream =
      event({ type: "sources", sources: [source] }) +
      event({ type: "delta", text: "Héllo [1]" }) +
      event({ type: "done", message: answer });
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

    const { result, events } = await run(chunked);
    await expect(result).resolves.toEqual(answer);
    expect(events).toEqual([
      ["sources", [source]],
      ["delta", "Héllo [1]"],
    ]);
  });

  it("passes every event of a new chat in order and resolves with the stored answer", async () => {
    const recalled = [
      { id: 3, title: "Earlier", updatedAt: "2026-12-20T10:00:00.000Z" },
    ];
    const { result, events, fetchMock } = await run(
      streamResponse([
        event({ type: "thread", thread }) +
          event({ type: "user", message: question }),
        event({ type: "recalled", threads: recalled }) +
          event({ type: "sources", sources: [source] }) +
          event({ type: "delta", text: "a" }),
        event({ type: "delta", text: "b" }) +
          event({ type: "title", title: "Saved things" }) +
          event({ type: "done", message: answer }),
      ])
    );
    await expect(result).resolves.toEqual(answer);
    expect(events).toEqual([
      ["thread", thread],
      ["user", question],
      ["recalled", recalled],
      ["sources", [source]],
      ["delta", "a"],
      ["delta", "b"],
      ["title", "Saved things"],
    ]);

    const [url, init] = fetchMock.mock.calls[0] as unknown as [
      string,
      RequestInit,
    ];
    expect(url).toBe("/api/v1/chat");
    expect(init.method).toBe("POST");
    expect(requestBody(fetchMock)).toEqual({
      content: "What did I save?",
      collectionId: null,
    });
  });

  it("sends the thread instead of a collection for an existing chat", async () => {
    const fetchMock = vi.fn(async () =>
      streamResponse([event({ type: "done", message: answer })])
    );
    vi.stubGlobal("fetch", fetchMock);

    await streamChat({ threadId: 7, content: "And then?", collectionId: 4 });

    expect(requestBody(fetchMock)).toEqual({
      threadId: 7,
      content: "And then?",
    });
  });

  it("rejects with the message of an error event", async () => {
    const { result, events } = await run(
      streamResponse([
        event({ type: "sources", sources: [] }),
        event({ type: "delta", text: "partial" }) +
          event({ type: "error", message: "The model stopped answering." }),
      ])
    );
    await expect(result).rejects.toThrow("The model stopped answering.");
    expect(events).toEqual([
      ["sources", []],
      ["delta", "partial"],
    ]);
  });

  it("rejects with the server's message for a non-200 JSON answer", async () => {
    const { result, events } = await run(
      new Response(JSON.stringify({ response: "Chat not found." }), {
        status: 404,
        headers: { "Content-Type": "application/json" },
      })
    );
    await expect(result).rejects.toThrow("Chat not found.");
    expect(events).toEqual([]);
  });

  it("rejects when the stream ends without a done event", async () => {
    const { result } = await run(
      streamResponse([event({ type: "delta", text: "a" })])
    );
    await expect(result).rejects.toThrow("The answer ended unexpectedly.");
  });
});
