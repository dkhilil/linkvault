import { useQuery } from "@tanstack/react-query";
import { useSession } from "./session";

export type ChatStatus = {
  links: number;
  withText: number;
  indexed: number;
};

export type ChatRole = "user" | "assistant";

export type ChatMessage = {
  role: ChatRole;
  content: string;
};

export type ChatSource = {
  n: number;
  linkId: number;
  name: string;
  url: string;
  collectionId: number;
  collectionName: string;
};

type ChatEvent =
  | { type: "sources"; sources: ChatSource[] }
  | { type: "delta"; text: string }
  | { type: "done" }
  | { type: "error"; message: string };

// The server answers from the conversation's tail; older turns are dropped.
export const CHAT_HISTORY_LIMIT = 10;

const useChatStatus = ({ enabled = true }: { enabled?: boolean } = {}) => {
  const { status } = useSession();

  return useQuery({
    queryKey: ["chatStatus"],
    queryFn: async () => {
      const response = await fetch("/api/v1/chat/status");
      const data = await response.json();
      if (!response.ok) throw new Error(data.response);

      return data.response as ChatStatus;
    },
    enabled: enabled && status === "authenticated",
  });
};

type StreamChatOptions = {
  messages: ChatMessage[];
  collectionId: number | null;
  signal?: AbortSignal;
  onSources?: (sources: ChatSource[]) => void;
  onDelta?: (text: string) => void;
};

// Sends the conversation and reads the server-sent events of the answer.
// Resolves on the "done" event; rejects with the server's message for an
// error answer or "error" event, and with an AbortError when `signal` aborts.
const streamChat = async ({
  messages,
  collectionId,
  signal,
  onSources,
  onDelta,
}: StreamChatOptions): Promise<void> => {
  const response = await fetch("/api/v1/chat", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      messages: messages.slice(-CHAT_HISTORY_LIMIT),
      collectionId,
    }),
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

  // Returns true once the stream is finished.
  const handle = (event: ChatEvent) => {
    switch (event.type) {
      case "sources":
        onSources?.(event.sources);
        return false;
      case "delta":
        onDelta?.(event.text);
        return false;
      case "done":
        return true;
      case "error":
        throw new Error(event.message);
    }
    return false;
  };

  // One event block: "data:" lines joined by newlines, other fields ignored.
  const dispatch = (block: string) => {
    const data = block
      .split("\n")
      .filter((line) => line.startsWith("data:"))
      .map((line) => line.slice(line[5] === " " ? 6 : 5))
      .join("\n");
    if (!data) return false;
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
        if (dispatch(block)) return;
      }

      if (done) {
        if (dispatch(buffer)) return;
        throw new Error("The answer ended unexpectedly.");
      }
    }
  } finally {
    reader.cancel().catch(() => {});
  }
};

export { useChatStatus, streamChat };
