// @vitest-environment jsdom
import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  Mock,
  vi,
} from "vitest";
import { setTimeout as sleep } from "node:timers/promises";
import { act } from "react";
import { createRoot, Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import i18n from "i18next";
import { initReactI18next } from "react-i18next";
import en from "@/locales/en/common.json";
import {
  ChatMessage,
  ChatThread,
  SETTLE_DELAY_MS,
} from "@linkwarden/router/chat";
import Page from "./chat";

declare global {
  // Tells React that updates are wrapped in act()
  var IS_REACT_ACT_ENVIRONMENT: boolean;
}
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

// The fake server's chats
let threads: Map<number, { thread: ChatThread; messages: ChatMessage[] }>;
let collections: { id: number; name: string }[];
let fetchMock: Mock<typeof fetch>;
// The answer of the last POST /api/v1/chat, written by the test
let answer: {
  push: (event: unknown) => void;
  body: Record<string, unknown>;
  signal: AbortSignal;
};
let root: Root;
let container: HTMLDivElement;
let location: { pathname: string };

const encoder = new TextEncoder();
const NOW = "2026-12-28T10:00:00.000Z";

const json = (status: number, response: unknown) =>
  new Response(JSON.stringify({ response }), {
    status,
    headers: { "Content-Type": "application/json" },
  });

const newThread = (id: number, title = ""): ChatThread => ({
  id,
  title,
  pinned: false,
  collectionId: null,
  createdAt: NOW,
  updatedAt: NOW,
});

const message = (
  id: number,
  role: ChatMessage["role"],
  content: string,
  stopped = false
): ChatMessage => ({
  id,
  role,
  content,
  sources: [],
  recalled: [],
  stopped,
  createdAt: NOW,
});

const addThread = (id: number, title: string) =>
  threads.set(id, {
    thread: newThread(id, title),
    messages: [
      message(id * 10, "user", `Question of ${title}`),
      message(id * 10 + 1, "assistant", `Answer of ${title}`),
    ],
  });

beforeAll(async () => {
  // jsdom has none; the collection picker's virtual list measures its rows
  // with one
  globalThis.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
  await i18n.use(initReactI18next).init({
    lng: "en",
    resources: { en: { common: en } },
    ns: ["common"],
    defaultNS: "common",
    interpolation: { escapeValue: false },
  });
});

beforeEach(() => {
  threads = new Map();
  collections = [];

  fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const method = init?.method ?? "GET";
    const threadId = Number(
      url.match(/^\/api\/v1\/chat\/threads\/(\d+)$/)?.[1]
    );

    if (url === "/api/v1/auth/session")
      return new Response(
        JSON.stringify({ user: { id: 1 }, expires: "2099-01-01" })
      );
    if (url === "/api/v1/config") return json(200, { CHAT: true });
    if (url === "/api/v1/chat/status")
      return json(200, { links: 0, withText: 0, indexed: 0 });
    if (url === "/api/v1/collections") return json(200, collections);
    if (
      url.startsWith("/api/v1/chat/threads?") ||
      url === "/api/v1/chat/threads"
    )
      return json(
        200,
        [...threads.values()]
          .filter((t) => t.messages.length > 0)
          .map((t) => t.thread)
      );
    if (threadId && method === "GET") {
      const found = threads.get(threadId);
      return found ? json(200, found) : json(404, "Chat not found.");
    }
    if (threadId && method === "PATCH") {
      const found = threads.get(threadId)!;
      found.thread = { ...found.thread, ...JSON.parse(String(init!.body)) };
      return json(200, found.thread);
    }
    if (url === "/api/v1/chat" && method === "POST") {
      const signal = init!.signal!;
      const body = new ReadableStream<Uint8Array>({
        start(controller) {
          answer = {
            push: (event) =>
              controller.enqueue(
                encoder.encode(`data: ${JSON.stringify(event)}\n\n`)
              ),
            body: JSON.parse(String(init!.body)),
            signal,
          };
          signal.addEventListener("abort", () =>
            controller.error(new DOMException("Aborted", "AbortError"))
          );
        },
      });
      return new Response(body, { status: 200 });
    }

    throw new Error(`unexpected fetch ${method} ${url}`);
  });
  vi.stubGlobal("fetch", fetchMock);

  container = document.createElement("div");
  document.body.appendChild(container);
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
});

function LocationSpy() {
  location = useLocation();
  return null;
}

const render = async (url: string) => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  root = createRoot(container);
  await act(async () => {
    root.render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={[url]}>
          <LocationSpy />
          <Routes>
            <Route path="/chat/:id?" element={<Page />} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    );
  });
};

// Lets pending fetches and re-renders settle until the check passes
const waitFor = async (check: () => unknown, timeout = 1000) => {
  const start = Date.now();
  for (;;) {
    try {
      const result = check();
      if (result !== false && result !== null && result !== undefined)
        return result;
      throw new Error("check returned nothing");
    } catch (error) {
      if (Date.now() - start > timeout) throw error;
    }
    await act(() => sleep(10));
  }
};

const textarea = () => document.querySelector("textarea")!;
const button = (name: string) =>
  [...document.querySelectorAll("button")].find(
    (b) => b.textContent?.trim() === name
  );
const listLink = (name: string) =>
  [...document.querySelectorAll('nav[aria-label="Chats"] a')].find(
    (a) => a.textContent === name
  ) as HTMLAnchorElement | undefined;
const hasText = (text: string) => document.body.textContent!.includes(text);

const ask = async (question: string) => {
  await waitFor(() => !textarea().disabled);
  const setValue = Object.getOwnPropertyDescriptor(
    HTMLTextAreaElement.prototype,
    "value"
  )!.set!;
  await act(async () => {
    setValue.call(textarea(), question);
    textarea().dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => button("Send")!.click());
  await waitFor(() => answer?.body.content === question);
};

const push = async (event: unknown) => {
  await act(async () => answer.push(event));
  await act(() => sleep(10));
};

describe("chat page", () => {
  it("keeps a stopped answer, then shows the stored answer and the title generated afterwards", async () => {
    await render("/chat");
    await ask("What about quokkas?");

    const thread = newThread(1);
    threads.set(1, { thread, messages: [] });
    await push({ type: "thread", thread });
    const question = message(2, "user", "What about quokkas?");
    threads.get(1)!.messages.push(question);
    await push({ type: "user", message: question });
    await push({ type: "delta", text: "Partial answer" });
    await waitFor(() => location.pathname === "/chat/1");

    await act(async () => button("Stop")!.click());
    await waitFor(() => hasText("Stopped."));
    expect(hasText("Partial answer")).toBe(true);
    expect(listLink("New chat")).toBeTruthy();

    // What the server does once it notices: stores the partial answer and
    // titles the chat in the background
    threads
      .get(1)!
      .messages.push(message(3, "assistant", "Partial answer", true));
    threads.get(1)!.thread.title = "Quokkas";

    await waitFor(() => listLink("Quokkas"), SETTLE_DELAY_MS + 2000);
    expect(hasText("Partial answer")).toBe(true);
    expect(hasText("Stopped.")).toBe(true);
    expect(location.pathname).toBe("/chat/1");
  });

  it("gives an unanswered question back in its own chat, with the error", async () => {
    addThread(1, "First");
    await render("/chat/1");
    await waitFor(() => hasText("Answer of First"));
    await ask("Follow-up?");
    const question = message(12, "user", "Follow-up?");
    await push({ type: "user", message: question });
    await push({ type: "error", message: "The model provider failed." });

    await waitFor(() => textarea().value === "Follow-up?");
    expect(hasText("The model provider failed.")).toBe(true);
    expect(location.pathname).toBe("/chat/1");
  });

  it("stops the answer when another chat is opened, without moving the question there", async () => {
    addThread(1, "First");
    addThread(2, "Second");
    await render("/chat/1");
    await waitFor(() => listLink("Second"));
    await ask("Follow-up?");
    await push({ type: "user", message: message(12, "user", "Follow-up?") });

    await act(async () => listLink("Second")!.click());
    await waitFor(() => hasText("Answer of Second"));
    expect(answer.signal.aborted).toBe(true);
    expect(location.pathname).toBe("/chat/2");
    // Give the aborted request time to finish
    await act(() => sleep(50));
    expect(textarea().value).toBe("");
    expect(hasText("Follow-up?")).toBe(false);
  });

  it("starts a clean chat on New chat while an answer streams", async () => {
    addThread(1, "First");
    await render("/chat/1");
    await waitFor(() => hasText("Answer of First"));
    await ask("Follow-up?");
    await push({ type: "user", message: message(12, "user", "Follow-up?") });

    await act(async () => button("New chat")!.click());
    await waitFor(() => location.pathname === "/chat");
    await act(() => sleep(50));
    expect(answer.signal.aborted).toBe(true);
    expect(textarea().value).toBe("");
    expect(hasText("Ask your bookmarks")).toBe(true);
  });

  it("never lists a new chat whose question was dropped", async () => {
    await render("/chat");
    await ask("Short-lived?");
    const thread = newThread(5);
    threads.set(5, { thread, messages: [] });
    await push({ type: "thread", thread });
    const question = message(50, "user", "Short-lived?");
    // Listed by the server while the question is stored
    threads.get(5)!.messages.push(question);
    await push({ type: "user", message: question });

    await act(async () => button("Stop")!.click());
    await waitFor(() => location.pathname === "/chat");
    expect(textarea().value).toBe("Short-lived?");
    expect(listLink("New chat")).toBeUndefined();

    // The server drops both once it notices the disconnect
    threads.delete(5);
    await act(() => sleep(SETTLE_DELAY_MS + 200));
    expect(listLink("New chat")).toBeUndefined();
    expect(hasText("No chats yet.")).toBe(true);
  });

  it("offers All collections for a chat whose collection is no longer accessible", async () => {
    addThread(1, "First");
    threads.get(1)!.thread.collectionId = 99;
    collections = [{ id: 3, name: "Reading" }];
    await render("/chat/1");

    const input = (await waitFor(() =>
      document.querySelector<HTMLInputElement>(
        'input[aria-label="Search in"]:not([disabled])'
      )
    )) as HTMLInputElement;
    const shown = () =>
      document.querySelector(".react-select__single-value")?.textContent;
    await waitFor(() => shown() === "Unavailable collection");

    // Opens the picker and picks its first choice, All collections
    const key = (key: string) =>
      input.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }));
    await act(async () => {
      input.focus();
      key("ArrowDown");
    });
    await act(async () => key("Home"));
    await act(async () => key("Enter"));
    await waitFor(() =>
      fetchMock.mock.calls.some(([, init]) => init?.method === "PATCH")
    );
    const patch = fetchMock.mock.calls.find(
      ([, init]) => init?.method === "PATCH"
    )!;
    expect(JSON.parse(String(patch[1]!.body))).toEqual({ collectionId: null });
    await waitFor(() => shown() === "All collections");
  });
});
