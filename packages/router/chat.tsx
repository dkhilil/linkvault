import { useCallback, useEffect, useRef, useState } from "react";
import {
  QueryClient,
  useMutation,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { useSession } from "./session";
import { UpdateChatModelSchemaType } from "@linkwarden/lib/schemaValidation";

export type ChatStatus = {
  links: number;
  withText: number;
  indexed: number;
};

export type ChatRole = "user" | "assistant";

export type ChatThread = {
  id: number;
  title: string;
  pinned: boolean;
  collectionId: number | null;
  createdAt: string;
  updatedAt: string;
};

export type ChatSource = {
  n: number;
  linkId: number;
  name: string;
  url: string;
  collectionId: number;
  collectionName: string;
  // Set on a stored source whose link is gone or no longer accessible
  deleted?: boolean;
};

export type ChatRecalledThread = {
  id: number;
  title: string;
  updatedAt: string;
};

export type ChatMessage = {
  id: number;
  role: ChatRole;
  content: string;
  sources: ChatSource[];
  recalled: ChatRecalledThread[];
  stopped: boolean;
  createdAt: string;
};

export type ChatThreadWithMessages = {
  thread: ChatThread;
  messages: ChatMessage[];
};

export type UpdateChatThread = {
  id: number;
  title?: string;
  pinned?: boolean;
  collectionId?: number | null;
};

// A model of DeepInfra's list. Prices are US dollars per million tokens,
// null when not charged that way (rerankers have no output); context is in
// tokens, 0 when unknown.
export type ChatModel = {
  id: string;
  inputPrice: number | null;
  outputPrice: number | null;
  context: number;
  tags: string[];
  // Whether LinkVault can use it in this role (a chat model: JSON output and
  // reasoning that can be turned off)
  compatible: boolean;
};

export type ChatModelPicker = {
  models: ChatModel[];
  // The administrator's choice; null for the server's default
  selected: string | null;
  // The server's environment default; null when reranking is off
  default: string | null;
};

export type ChatModels = {
  chat: ChatModelPicker;
  rerank: ChatModelPicker;
};

type ChatEvent =
  | { type: "thread"; thread: ChatThread }
  | { type: "user"; message: ChatMessage }
  | { type: "recalled"; threads: ChatRecalledThread[] }
  | { type: "sources"; sources: ChatSource[] }
  | { type: "delta"; text: string }
  | { type: "title"; title: string }
  | { type: "done"; message: ChatMessage }
  | { type: "error"; message: string };

const readResponse = async <T,>(response: Response): Promise<T> => {
  const data = await response.json();
  if (!response.ok) throw new Error(data.response);
  return data.response as T;
};

const useChatStatus = ({ enabled = true }: { enabled?: boolean } = {}) => {
  const { status } = useSession();

  return useQuery({
    queryKey: ["chatStatus"],
    queryFn: async () =>
      readResponse<ChatStatus>(await fetch("/api/v1/chat/status")),
    enabled: enabled && status === "authenticated",
  });
};

// The signed-in user's chats, pinned first, then by last activity; `q`
// keeps the ones whose title or messages contain it.
const useChatThreads = ({
  q = "",
  enabled = true,
}: { q?: string; enabled?: boolean } = {}) => {
  const { status } = useSession();
  const query = q.trim();

  return useQuery({
    queryKey: ["chatThreads", query],
    queryFn: async () =>
      readResponse<ChatThread[]>(
        await fetch(
          "/api/v1/chat/threads" +
            (query ? `?q=${encodeURIComponent(query)}` : "")
        )
      ),
    enabled: enabled && status === "authenticated",
    // Keeps the list on screen while the next search loads
    placeholderData: (previous) => previous,
  });
};

const useChatThread = (id: number | null) => {
  const { status } = useSession();

  return useQuery({
    queryKey: ["chatThread", id],
    queryFn: async () =>
      readResponse<ChatThreadWithMessages>(
        await fetch(`/api/v1/chat/threads/${id}`)
      ),
    enabled: id !== null && status === "authenticated",
    // A missing chat stays missing; the page shows that at once
    retry: false,
  });
};

const useUpdateChatThread = () => {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async ({ id, ...update }: UpdateChatThread) =>
      readResponse<ChatThread>(
        await fetch(`/api/v1/chat/threads/${id}`, {
          method: "PATCH",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(update),
        })
      ),
    onSuccess: (thread) => {
      queryClient.setQueryData<ChatThreadWithMessages>(
        ["chatThread", thread.id],
        (old) => old && { ...old, thread }
      );
      queryClient.invalidateQueries({ queryKey: ["chatThreads"] });
    },
  });
};

const useDeleteChatThread = () => {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (id: number) =>
      readResponse<{ id: number }>(
        await fetch(`/api/v1/chat/threads/${id}`, { method: "DELETE" })
      ),
    onSuccess: (_data, id) => {
      queryClient.setQueriesData<ChatThread[]>(
        { queryKey: ["chatThreads"] },
        (old) => old?.filter((thread) => thread.id !== id)
      );
      queryClient.removeQueries({ queryKey: ["chatThread", id] });
      queryClient.invalidateQueries({ queryKey: ["chatThreads"] });
    },
  });
};

// The administrator's choice of the chat's answering and reranking models.
const useChatModels = ({ enabled = true }: { enabled?: boolean } = {}) => {
  const { status } = useSession();

  return useQuery({
    queryKey: ["chatModels"],
    queryFn: async () =>
      readResponse<ChatModels>(await fetch("/api/v1/chat/models")),
    enabled: enabled && status === "authenticated",
  });
};

const useUpdateChatModel = () => {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async (update: UpdateChatModelSchemaType) =>
      readResponse<ChatModels>(
        await fetch("/api/v1/chat/models", {
          method: "PUT",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(update),
        })
      ),
    onSuccess: (models) => queryClient.setQueryData(["chatModels"], models),
  });
};

type StreamChatOptions = {
  // Absent for a new chat, which the server creates
  threadId?: number;
  content: string;
  // Only read for a new chat; an existing one keeps its own filter
  collectionId: number | null;
  signal?: AbortSignal;
  onThread?: (thread: ChatThread) => void;
  onUser?: (message: ChatMessage) => void;
  onRecalled?: (threads: ChatRecalledThread[]) => void;
  onSources?: (sources: ChatSource[]) => void;
  onDelta?: (text: string) => void;
  onTitle?: (title: string) => void;
};

// Sends a question and reads the server-sent events of the answer.
// Resolves with the stored answer of the "done" event; rejects with the
// server's message for an error answer or "error" event, and with an
// AbortError when `signal` aborts.
const streamChat = async ({
  threadId,
  content,
  collectionId,
  signal,
  onThread,
  onUser,
  onRecalled,
  onSources,
  onDelta,
  onTitle,
}: StreamChatOptions): Promise<ChatMessage> => {
  const response = await fetch("/api/v1/chat", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(
      threadId === undefined ? { content, collectionId } : { threadId, content }
    ),
    signal,
  });

  if (!response.ok || !response.body) {
    let message = `Chat request failed (${response.status}).`;
    try {
      const data = await response.json();
      if (typeof data?.response === "string") message = data.response;
    } catch {
      // Not JSON: keep the generic message
    }
    throw new Error(message);
  }

  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";

  // Returns the stored answer once the stream is finished.
  const handle = (event: ChatEvent): ChatMessage | undefined => {
    switch (event.type) {
      case "thread":
        onThread?.(event.thread);
        break;
      case "user":
        onUser?.(event.message);
        break;
      case "recalled":
        onRecalled?.(event.threads);
        break;
      case "sources":
        onSources?.(event.sources);
        break;
      case "delta":
        onDelta?.(event.text);
        break;
      case "title":
        onTitle?.(event.title);
        break;
      case "done":
        return event.message;
      case "error":
        throw new Error(event.message);
    }
  };

  // One event block: "data:" lines joined by newlines, other fields ignored.
  const dispatch = (block: string) => {
    const data = block
      .split("\n")
      .filter((line) => line.startsWith("data:"))
      .map((line) => line.slice(line[5] === " " ? 6 : 5))
      .join("\n");
    if (!data) return undefined;
    return handle(JSON.parse(data) as ChatEvent);
  };

  try {
    while (true) {
      const { value, done } = await reader.read();
      buffer += decoder.decode(value, { stream: !done });

      let end: number;
      while ((end = buffer.indexOf("\n\n")) !== -1) {
        const block = buffer.slice(0, end);
        buffer = buffer.slice(end + 2);
        const answer = dispatch(block);
        if (answer) return answer;
      }

      if (done) {
        const answer = dispatch(buffer);
        if (answer) return answer;
        throw new Error("The answer ended unexpectedly.");
      }
    }
  } finally {
    reader.cancel().catch(() => {});
  }
};

// The question being answered, or the last one, as the page shows it until
// the thread's cached messages hold it.
export type ChatExchange = {
  // null until the server created the chat of a new conversation
  threadId: number | null;
  question: string;
  // The stored question, from the "user" event
  userMessage: ChatMessage | null;
  answer: {
    content: string;
    sources: ChatSource[];
    recalled: ChatRecalledThread[];
    stopped: boolean;
  };
  streaming: boolean;
};

export type ChatSendResult =
  | { ok: true; threadId: number }
  | {
      ok: false;
      // null when the user stopped the answer
      error: string | null;
      // The partial answer was stored; otherwise the server dropped the
      // question, so it can be sent again as it was
      kept: boolean;
      // The chat the question went to; null when there is none (anymore)
      threadId: number | null;
      // reset() ended it: the user moved on to a fresh chat
      discarded: boolean;
    };

type SendOptions = {
  threadId: number | null;
  collectionId: number | null;
  onThread?: (thread: ChatThread) => void;
};

const updateThreadInLists = (
  queryClient: QueryClient,
  id: number,
  update: (thread: ChatThread) => ChatThread
) => {
  queryClient.setQueriesData<ChatThread[]>(
    { queryKey: ["chatThreads"] },
    (old) => old?.map((thread) => (thread.id === id ? update(thread) : thread))
  );
  queryClient.setQueryData<ChatThreadWithMessages>(
    ["chatThread", id],
    (old) => old && { ...old, thread: update(old.thread) }
  );
};

const removeFromLists = (queryClient: QueryClient, id: number) =>
  queryClient.setQueriesData<ChatThread[]>(
    { queryKey: ["chatThreads"] },
    (old) => old?.filter((thread) => thread.id !== id)
  );

// null for a chat that doesn't exist (anymore)
const fetchThread = async (
  id: number
): Promise<ChatThreadWithMessages | null> => {
  const response = await fetch(`/api/v1/chat/threads/${id}`);
  if (response.status === 404) return null;
  return readResponse<ChatThreadWithMessages>(response);
};

// After a stopped or failed answer the server still has work to do: it
// stores the partial answer or drops the question (and the chat it created)
// once it notices, and titles a new chat in the background. The caches are
// refreshed from it after SETTLE_DELAY_MS, then every SETTLE_POLL_MS until
// that is done, at most SETTLE_POLLS times.
export const SETTLE_DELAY_MS = 1000;
export const SETTLE_POLL_MS = 2000;
export const SETTLE_POLLS = 8;

const appendMessages = (
  queryClient: QueryClient,
  id: number,
  messages: ChatMessage[]
) =>
  queryClient.setQueryData<ChatThreadWithMessages>(
    ["chatThread", id],
    (old) =>
      old && {
        ...old,
        messages: [
          ...old.messages.filter((m) => !messages.some((n) => n.id === m.id)),
          ...messages,
        ],
      }
  );

// Sends questions to a chat and keeps the chat caches in step with the
// stream: a new chat is listed as soon as the server creates it, its title
// when it is generated, and the stored messages are added to the thread's
// cache once the answer ends. One answer streams at a time.
const useChatStream = () => {
  const queryClient = useQueryClient();
  const [exchange, setExchange] = useState<ChatExchange | null>(null);
  // Read synchronously by isStreamingFor, before React re-renders
  const current = useRef<{
    controller: AbortController;
    threadId: number | null;
    discarded: boolean;
  } | null>(null);

  useEffect(() => () => current.current?.controller.abort(), []);

  const settle = useCallback(
    async ({
      id,
      created,
      kept,
      questionId,
    }: {
      id: number;
      created: boolean;
      kept: boolean;
      // The stored question; 0 when it never was
      questionId: number;
    }) => {
      for (let poll = 0; poll < SETTLE_POLLS; poll++) {
        await new Promise((resolve) =>
          setTimeout(resolve, poll === 0 ? SETTLE_DELAY_MS : SETTLE_POLL_MS)
        );
        // A new answer streaming into the chat refreshes it when it ends
        if (current.current?.threadId === id) return;
        let fresh: ChatThreadWithMessages | null;
        try {
          fresh = await fetchThread(id);
        } catch {
          continue;
        }
        if (current.current?.threadId === id) return;

        if (fresh === null) {
          queryClient.removeQueries({ queryKey: ["chatThread", id] });
          removeFromLists(queryClient, id);
          queryClient.invalidateQueries({ queryKey: ["chatThreads"] });
          return;
        }
        const asked = fresh.messages.some((m) => m.id === questionId);
        const answered = fresh.messages.some(
          (m) => m.role === "assistant" && m.id > questionId
        );
        // Until the server has caught up, the cache keeps what the stream
        // left: the local partial answer, or no question
        if (kept ? answered : !asked)
          queryClient.setQueryData(["chatThread", id], fresh);
        // A chat being dropped stays out of the list until it is gone
        if (kept || !created)
          queryClient.invalidateQueries({ queryKey: ["chatThreads"] });
        if (kept ? answered && fresh.thread.title !== "" : !asked && !created)
          return;
      }
    },
    [queryClient]
  );

  const send = useCallback(
    async (
      question: string,
      { threadId, collectionId, onThread }: SendOptions
    ): Promise<ChatSendResult> => {
      const controller = new AbortController();
      const request = { controller, threadId, discarded: false };
      current.current = request;
      const isCurrent = () => current.current === request;
      // Checked when the event arrives: the updater itself runs later, after
      // `finally` already let go of this request
      const update = (change: (value: ChatExchange) => ChatExchange) => {
        if (isCurrent()) setExchange((value) => value && change(value));
      };

      let createdThread = false;
      let userMessage: ChatMessage | null = null;
      let answer: ChatExchange["answer"] = {
        content: "",
        sources: [],
        recalled: [],
        stopped: false,
      };
      const updateAnswer = (change: Partial<ChatExchange["answer"]>) => {
        answer = { ...answer, ...change };
        update((value) => ({ ...value, answer }));
      };

      setExchange({
        threadId,
        question,
        userMessage: null,
        answer,
        streaming: true,
      });

      try {
        const done = await streamChat({
          threadId: threadId ?? undefined,
          content: question,
          collectionId,
          signal: controller.signal,
          onThread: (thread) => {
            request.threadId = thread.id;
            if (threadId === null) {
              createdThread = true;
              queryClient.setQueryData<ChatThreadWithMessages>(
                ["chatThread", thread.id],
                { thread, messages: [] }
              );
              // Listed at once, below the pinned chats, as the newest one
              queryClient.setQueryData<ChatThread[]>(
                ["chatThreads", ""],
                (old) => {
                  if (!old) return old;
                  const pinned = old.filter((t) => t.pinned);
                  return [...pinned, thread, ...old.slice(pinned.length)];
                }
              );
            }
            update((value) => ({ ...value, threadId: thread.id }));
            onThread?.(thread);
          },
          onUser: (message) => {
            userMessage = message;
            update((value) => ({ ...value, userMessage: message }));
          },
          onRecalled: (recalled) => updateAnswer({ recalled }),
          onSources: (sources) => updateAnswer({ sources }),
          onDelta: (text) => updateAnswer({ content: answer.content + text }),
          onTitle: (title) => {
            if (request.threadId === null) return;
            updateThreadInLists(queryClient, request.threadId, (thread) => ({
              ...thread,
              title,
            }));
          },
        });

        const id = request.threadId as number;
        // A refetch in flight could overwrite the messages added here
        await queryClient.cancelQueries({ queryKey: ["chatThread", id] });
        appendMessages(
          queryClient,
          id,
          userMessage ? [userMessage, done] : [done]
        );
        updateThreadInLists(queryClient, id, (thread) => ({
          ...thread,
          updatedAt: done.createdAt,
        }));
        update((value) => ({ ...value, answer: done, streaming: false }));
        queryClient.invalidateQueries({ queryKey: ["chatThreads"] });
        return { ok: true, threadId: id };
      } catch (e) {
        const id = request.threadId;
        const error = controller.signal.aborted
          ? null
          : e instanceof Error
            ? e.message
            : String(e);
        // The server keeps a partial answer, marked as stopped, and drops a
        // question that got no answer text, with the chat it created for it.
        const kept = answer.content !== "" && userMessage !== null;
        const question = userMessage as ChatMessage | null;
        if (id !== null)
          await queryClient.cancelQueries({ queryKey: ["chatThread", id] });
        if (kept && id !== null) {
          appendMessages(queryClient, id, [
            question!,
            {
              // Not stored under this id; settle() brings the real one
              id: -question!.id,
              role: "assistant",
              content: answer.content,
              sources: answer.sources,
              recalled: answer.recalled,
              stopped: true,
              createdAt: new Date().toISOString(),
            },
          ]);
          update((value) => ({
            ...value,
            answer: { ...answer, stopped: true },
            streaming: false,
          }));
        } else {
          if (createdThread && id !== null) {
            queryClient.removeQueries({ queryKey: ["chatThread", id] });
            removeFromLists(queryClient, id);
          } else if (id !== null && question) {
            queryClient.setQueryData<ChatThreadWithMessages>(
              ["chatThread", id],
              (old) =>
                old && {
                  ...old,
                  messages: old.messages.filter((m) => m.id !== question.id),
                }
            );
          }
          if (isCurrent()) setExchange(null);
        }
        if (id !== null)
          settle({
            id,
            created: createdThread,
            kept,
            questionId: question?.id ?? 0,
          });
        return {
          ok: false,
          error,
          kept,
          threadId: createdThread && !kept ? null : id,
          discarded: request.discarded,
        };
      } finally {
        if (isCurrent()) current.current = null;
      }
    },
    [queryClient, settle]
  );

  const stop = useCallback(() => current.current?.controller.abort(), []);

  // Stops the answer and forgets the exchange, for a fresh chat.
  const reset = useCallback(() => {
    if (current.current) {
      current.current.discarded = true;
      current.current.controller.abort();
    }
    current.current = null;
    setExchange(null);
  }, []);

  // Whether an answer is streaming into the chat `threadId` (null: the new
  // chat the server hasn't created yet).
  const isStreamingFor = useCallback(
    (threadId: number | null) => current.current?.threadId === threadId,
    []
  );

  return { exchange, send, stop, reset, isStreamingFor };
};

export {
  useChatStatus,
  useChatThreads,
  useChatThread,
  useUpdateChatThread,
  useDeleteChatThread,
  useChatModels,
  useUpdateChatModel,
  useChatStream,
  streamChat,
};
