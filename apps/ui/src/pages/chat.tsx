import {
  FormEvent,
  ReactNode,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { useConfig } from "@linkwarden/router/config";
import { useCollections } from "@linkwarden/router/collections";
import {
  ChatMessage,
  ChatSource,
  streamChat,
  useChatStatus,
} from "@linkwarden/router/chat";
import { isDangerousLinkUrl } from "@linkwarden/lib/isDangerousLinkUrl";
import PageHeader from "@/components/PageHeader";
import { Button } from "@/components/ui/button";
import unescapeString from "@/lib/client/unescapeString";

type Turn =
  | { role: "user"; content: string }
  | {
      role: "assistant";
      content: string;
      sources: ChatSource[];
      stopped?: boolean;
    };

type AnswerTurn = Extract<Turn, { role: "assistant" }>;

const EXAMPLES = ["chat_example_1", "chat_example_2", "chat_example_3"];

const safeHref = (url: string) =>
  url && !isDangerousLinkUrl(url) ? url : undefined;

const domainOf = (url: string) => {
  try {
    return new URL(url).hostname.replace(/^www\./, "");
  } catch {
    return "";
  }
};

// "**bold**" and citation markers like "[1]" or "[1, 2]"
const INLINE = /\*\*(.+?)\*\*|\[(\d+(?:\s*,\s*\d+)*)\]/g;

function renderInline(
  text: string,
  sources: Map<number, ChatSource>,
  key: string
): ReactNode[] {
  const nodes: ReactNode[] = [];
  let last = 0;

  for (const match of text.matchAll(INLINE)) {
    const index = match.index ?? 0;
    if (index > last) nodes.push(text.slice(last, index));
    const id = `${key}-${index}`;

    if (match[1] !== undefined) {
      nodes.push(
        <strong key={id} className="font-semibold">
          {renderInline(match[1], sources, id)}
        </strong>
      );
    } else {
      const numbers = match[2].split(",").map((n) => Number(n.trim()));
      if (numbers.some((n) => sources.has(n))) {
        nodes.push(
          <sup key={id} className="ml-0.5 whitespace-nowrap">
            {numbers.map((n, i) => {
              const source = sources.get(n);
              const href = source && safeHref(source.url);
              return (
                <span key={n}>
                  {i > 0 && ","}
                  {href ? (
                    <a
                      href={href}
                      target="_blank"
                      rel="noopener noreferrer"
                      title={unescapeString(source.name) || source.url}
                      className="text-primary font-semibold hover:underline px-px"
                    >
                      {n}
                    </a>
                  ) : (
                    n
                  )}
                </span>
              );
            })}
          </sup>
        );
      } else {
        nodes.push(match[0]);
      }
    }
    last = index + match[0].length;
  }

  if (last < text.length) nodes.push(text.slice(last));
  return nodes;
}

const BULLET = /^\s*[-*]\s+/;
const NUMBERED = /^\s*\d+[.)]\s+/;

// Paragraphs, "- " and "1. " lists, **bold** and [n] citations; text only,
// so model output can never inject markup.
function AnswerText({
  text,
  sources,
}: {
  text: string;
  sources: Map<number, ChatSource>;
}) {
  const blocks: ReactNode[] = [];
  let paragraph: string[] = [];
  let list: { ordered: boolean; items: string[] } | null = null;

  const flush = () => {
    const key = `b${blocks.length}`;
    if (paragraph.length) {
      blocks.push(
        <p key={key}>
          {paragraph.map((line, i) => (
            <span key={i}>
              {i > 0 && <br />}
              {renderInline(line, sources, `${key}-${i}`)}
            </span>
          ))}
        </p>
      );
      paragraph = [];
    } else if (list) {
      const items = list.items.map((item, i) => (
        <li key={i}>{renderInline(item, sources, `${key}-${i}`)}</li>
      ));
      blocks.push(
        list.ordered ? (
          <ol key={key} className="list-decimal pl-5 space-y-1">
            {items}
          </ol>
        ) : (
          <ul key={key} className="list-disc pl-5 space-y-1">
            {items}
          </ul>
        )
      );
      list = null;
    }
  };

  for (const line of text.split("\n")) {
    const bullet = BULLET.exec(line);
    const numbered = bullet ? null : NUMBERED.exec(line);
    const marker = bullet ?? numbered;

    if (!line.trim()) {
      flush();
    } else if (marker) {
      const ordered = Boolean(numbered);
      if (paragraph.length || (list && list.ordered !== ordered)) flush();
      list ??= { ordered, items: [] };
      list.items.push(line.slice(marker[0].length));
    } else {
      if (list) flush();
      paragraph.push(line);
    }
  }
  flush();

  return <div className="flex flex-col gap-3">{blocks}</div>;
}

function SourceList({ sources }: { sources: ChatSource[] }) {
  const { t } = useTranslation();

  return (
    <div className="mt-4 border-t border-neutral-content pt-3">
      <p className="eyebrow mb-2">{t("chat_sources")}</p>
      <ol className="flex flex-col gap-2">
        {sources.map((source) => {
          const href = safeHref(source.url);
          const title = unescapeString(source.name) || source.url;
          const details = [domainOf(source.url), source.collectionName]
            .filter(Boolean)
            .join(" · ");

          return (
            <li key={source.n} className="flex items-start gap-2 text-sm">
              <span className="w-6 shrink-0 text-xs text-neutral tabular-nums leading-5">
                [{source.n}]
              </span>
              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-1.5 min-w-0">
                  <Link
                    to={`/links/${source.linkId}`}
                    className="truncate font-medium hover:underline"
                    title={title}
                  >
                    {title}
                  </Link>
                  {href && (
                    <a
                      href={href}
                      target="_blank"
                      rel="noopener noreferrer"
                      title={t("chat_open_original")}
                      aria-label={t("chat_open_original")}
                      className="shrink-0 text-neutral hover:text-primary duration-100"
                    >
                      <i className="bi-box-arrow-up-right text-xs"></i>
                    </a>
                  )}
                </div>
                {details && (
                  <p className="truncate text-xs text-neutral">{details}</p>
                )}
              </div>
            </li>
          );
        })}
      </ol>
    </div>
  );
}

function Answer({ turn, pending }: { turn: AnswerTurn; pending: boolean }) {
  const { t } = useTranslation();
  const sources = useMemo(
    () => new Map(turn.sources.map((source) => [source.n, source])),
    [turn.sources]
  );
  // The model reads more bookmarks than it uses: once the answer cites some,
  // only those are listed. While it streams, or if it cites none, all are.
  const listed = useMemo(() => {
    if (pending) return turn.sources;
    const cited = new Set(
      [...turn.content.matchAll(/\[(\d+(?:\s*,\s*\d+)*)\]/g)].flatMap((m) =>
        m[1].split(",").map((n) => Number(n.trim()))
      )
    );
    const used = turn.sources.filter((source) => cited.has(source.n));
    return used.length > 0 ? used : turn.sources;
  }, [pending, turn.content, turn.sources]);

  return (
    <div className="flex items-start gap-3">
      <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-neutral-content bg-base-200">
        <i className="bi-chat-dots text-primary leading-none"></i>
      </div>
      <div className="min-w-0 flex-1 rounded-lg border border-neutral-content bg-base-200 px-4 py-3 text-sm leading-relaxed break-words">
        {turn.content ? (
          <AnswerText text={turn.content} sources={sources} />
        ) : (
          pending && (
            <p className="text-neutral animate-pulse">{t("chat_thinking")}</p>
          )
        )}
        {turn.stopped && (
          <p className="mt-2 text-xs text-neutral italic">
            {t("chat_stopped")}
          </p>
        )}
        {listed.length > 0 && <SourceList sources={listed} />}
      </div>
    </div>
  );
}

export default function Page() {
  const { t, i18n } = useTranslation();
  const { data: config } = useConfig();
  const enabled = config?.CHAT === true;
  const { data: status } = useChatStatus({ enabled });
  const { data: collections = [] } = useCollections();

  const [turns, setTurns] = useState<Turn[]>([]);
  const [input, setInput] = useState("");
  const [collectionId, setCollectionId] = useState<number | null>(null);
  const [streaming, setStreaming] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const controllerRef = useRef<AbortController | null>(null);
  const scrollRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  // Follow the answer unless the user scrolled up to read something
  const stickToBottom = useRef(true);

  const sortedCollections = useMemo(
    () =>
      collections
        .filter((collection) => collection.id !== undefined)
        .sort((a, b) => a.name.localeCompare(b.name)),
    [collections]
  );

  useEffect(() => () => controllerRef.current?.abort(), []);

  useEffect(() => {
    const element = scrollRef.current;
    if (element && stickToBottom.current)
      element.scrollTop = element.scrollHeight;
  }, [turns, error]);

  if (!config) return null;

  if (!enabled)
    return (
      <div className="p-3 flex flex-col gap-5 w-full">
        <PageHeader icon="bi-chat-dots" title={t("chat")} />
        <div className="flex flex-col gap-1 items-center text-center mx-auto max-w-md py-16">
          <i className="bi-chat-dots text-4xl text-neutral mb-2"></i>
          <p className="text-lg">{t("chat_not_configured")}</p>
          <p className="text-sm text-neutral">
            {t("chat_not_configured_desc")}
          </p>
        </div>
      </div>
    );

  // Replaces the answer being streamed (always the last turn)
  const updateAnswer = (update: (turn: AnswerTurn) => AnswerTurn) =>
    setTurns((previous) => {
      const last = previous[previous.length - 1];
      if (last?.role !== "assistant") return previous;
      return [...previous.slice(0, -1), update(last)];
    });

  const send = async (question: string) => {
    const content = question.trim();
    if (!content || streaming) return;

    const messages: ChatMessage[] = [
      ...turns
        .filter((turn) => turn.content)
        .map(({ role, content }) => ({ role, content })),
      { role: "user", content },
    ];

    const controller = new AbortController();
    controllerRef.current = controller;
    const current = () => controllerRef.current === controller;

    stickToBottom.current = true;
    setTurns((previous) => [
      ...previous,
      { role: "user", content },
      { role: "assistant", content: "", sources: [] },
    ]);
    setInput("");
    setError(null);
    setStreaming(true);

    try {
      await streamChat({
        messages,
        collectionId,
        signal: controller.signal,
        onSources: (sources) => {
          if (current()) updateAnswer((turn) => ({ ...turn, sources }));
        },
        onDelta: (text) => {
          if (current())
            updateAnswer((turn) => ({ ...turn, content: turn.content + text }));
        },
      });
    } catch (e) {
      if (!current()) return;
      if (controller.signal.aborted)
        updateAnswer((turn) => ({ ...turn, stopped: true }));
      else setError(e instanceof Error ? e.message : String(e));
    } finally {
      if (current()) {
        controllerRef.current = null;
        // Drop an answer that never got any content or sources
        setTurns((previous) => {
          const last = previous[previous.length - 1];
          return last?.role === "assistant" &&
            !last.content &&
            !last.sources.length
            ? previous.slice(0, -1)
            : previous;
        });
        setStreaming(false);
        requestAnimationFrame(() => inputRef.current?.focus());
      }
    }
  };

  const newChat = () => {
    controllerRef.current?.abort();
    controllerRef.current = null;
    setTurns([]);
    setError(null);
    setStreaming(false);
    inputRef.current?.focus();
  };

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    send(input);
  };

  const statusLine = status
    ? t("chat_status", {
        indexed: status.indexed.toLocaleString(i18n.language),
        links: status.links.toLocaleString(i18n.language),
      })
    : undefined;

  return (
    <div className="p-3 flex flex-col gap-4 w-full h-full min-h-0">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <PageHeader
          icon="bi-chat-dots"
          title={t("chat")}
          description={statusLine}
        />
        <div className="flex items-center gap-2">
          <select
            aria-label={t("chat_scope")}
            title={t("chat_scope")}
            value={collectionId ?? ""}
            onChange={(e) =>
              setCollectionId(e.target.value ? Number(e.target.value) : null)
            }
            className="select border border-neutral-content focus:outline-none focus:border-primary duration-100 bg-base-200 rounded-md min-h-0 h-9 leading-4 py-1 pl-3 text-sm max-w-[14rem]"
          >
            <option value="">{t("chat_all_collections")}</option>
            {sortedCollections.map((collection) => (
              <option key={collection.id} value={collection.id}>
                {collection.name}
              </option>
            ))}
          </select>
          <Button
            variant="outline"
            className="h-9"
            onClick={newChat}
            disabled={!turns.length && !error}
          >
            <i className="bi-plus-lg"></i>
            {t("chat_new")}
          </Button>
        </div>
      </div>

      <div
        ref={scrollRef}
        onScroll={(e) => {
          const element = e.currentTarget;
          stickToBottom.current =
            element.scrollHeight - element.scrollTop - element.clientHeight <
            80;
        }}
        className="flex-1 min-h-0 overflow-y-auto"
      >
        <div className="max-w-3xl mx-auto flex flex-col gap-5 py-2">
          {turns.length === 0 && !error ? (
            <div className="flex flex-col items-center text-center gap-2 py-12">
              <i className="bi-chat-dots text-4xl text-primary drop-shadow mb-2"></i>
              <p className="text-xl">{t("chat_empty_title")}</p>
              <p className="text-sm text-neutral max-w-md">
                {t("chat_empty_desc")}
              </p>
              <div className="flex flex-wrap justify-center gap-2 mt-4">
                {EXAMPLES.map((key) => (
                  <button
                    key={key}
                    type="button"
                    onClick={() => send(t(key))}
                    className="rounded-full border border-neutral-content bg-base-200 px-3 py-1.5 text-sm text-base-content/80 hover:border-primary hover:text-base-content duration-100"
                  >
                    {t(key)}
                  </button>
                ))}
              </div>
            </div>
          ) : (
            turns.map((turn, index) =>
              turn.role === "user" ? (
                <div
                  key={index}
                  className="self-end max-w-[85%] rounded-lg border border-primary/20 bg-primary/10 px-4 py-2 text-sm whitespace-pre-wrap break-words"
                >
                  {turn.content}
                </div>
              ) : (
                <Answer
                  key={index}
                  turn={turn}
                  pending={streaming && index === turns.length - 1}
                />
              )
            )
          )}
          {error && (
            <p role="alert" className="text-sm text-error">
              <i className="bi-exclamation-circle mr-1"></i>
              {error}
            </p>
          )}
        </div>
      </div>

      <form onSubmit={onSubmit} className="max-w-3xl w-full mx-auto">
        <div className="flex items-end gap-2">
          <textarea
            ref={inputRef}
            value={input}
            onChange={(e) => setInput(e.target.value)}
            onKeyDown={(e) => {
              if (
                e.key === "Enter" &&
                !e.shiftKey &&
                !e.nativeEvent.isComposing
              ) {
                e.preventDefault();
                send(input);
              }
            }}
            disabled={streaming}
            rows={2}
            autoFocus
            placeholder={t("chat_placeholder")}
            className="flex-1 resize-none border rounded-md duration-100 bg-base-200 p-2 px-3 text-sm outline-none border-neutral-content focus:border-primary disabled:opacity-60"
          />
          {streaming ? (
            <Button
              type="button"
              variant="outline"
              onClick={() => controllerRef.current?.abort()}
            >
              <i className="bi-stop-fill"></i>
              {t("chat_stop")}
            </Button>
          ) : (
            <Button type="submit" variant="primary" disabled={!input.trim()}>
              <i className="bi-send"></i>
              {t("chat_send")}
            </Button>
          )}
        </div>
        <p className="mt-1 text-xs text-neutral hidden sm:block">
          {t("chat_input_hint")}
        </p>
      </form>
    </div>
  );
}
