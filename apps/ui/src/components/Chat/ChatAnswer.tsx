import { ReactNode, useMemo } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { ChatExchange, ChatSource } from "@linkwarden/router/chat";
import { isDangerousLinkUrl } from "@linkwarden/lib/isDangerousLinkUrl";
import unescapeString from "@/lib/client/unescapeString";

export type ChatAnswerContent = ChatExchange["answer"];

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
  key: string,
  deletedLabel: string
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
          {renderInline(match[1], sources, id, deletedLabel)}
        </strong>
      );
    } else {
      const numbers = match[2].split(",").map((n) => Number(n.trim()));
      if (numbers.some((n) => sources.has(n))) {
        nodes.push(
          <sup key={id} className="ml-0.5 whitespace-nowrap">
            {numbers.map((n, i) => {
              const source = sources.get(n);
              const href =
                source && !source.deleted ? safeHref(source.url) : undefined;
              return (
                <span key={n}>
                  {i > 0 && ","}
                  {source && href ? (
                    <a
                      href={href}
                      target="_blank"
                      rel="noopener noreferrer"
                      title={unescapeString(source.name) || source.url}
                      className="text-primary font-semibold hover:underline px-px"
                    >
                      {n}
                    </a>
                  ) : source?.deleted ? (
                    <span
                      title={deletedLabel}
                      className="text-neutral line-through px-px"
                    >
                      {n}
                    </span>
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
  const { t } = useTranslation();
  const deletedLabel = t("chat_source_deleted");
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
              {renderInline(line, sources, `${key}-${i}`, deletedLabel)}
            </span>
          ))}
        </p>
      );
      paragraph = [];
    } else if (list) {
      const items = list.items.map((item, i) => (
        <li key={i}>
          {renderInline(item, sources, `${key}-${i}`, deletedLabel)}
        </li>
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
                {source.deleted ? (
                  <div className="flex items-center gap-1.5 min-w-0 text-neutral">
                    <span className="truncate line-through" title={title}>
                      {title}
                    </span>
                    <span className="shrink-0 text-xs">
                      {t("chat_source_deleted")}
                    </span>
                  </div>
                ) : (
                  <>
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
                  </>
                )}
              </div>
            </li>
          );
        })}
      </ol>
    </div>
  );
}

export default function ChatAnswer({
  answer,
  pending,
}: {
  answer: ChatAnswerContent;
  pending: boolean;
}) {
  const { t } = useTranslation();
  const sources = useMemo(
    () => new Map(answer.sources.map((source) => [source.n, source])),
    [answer.sources]
  );
  // The model reads more bookmarks than it uses: once the answer cites some,
  // only those are listed. While it streams, or if it cites none, all are.
  const listed = useMemo(() => {
    if (pending) return answer.sources;
    const cited = new Set(
      [...answer.content.matchAll(/\[(\d+(?:\s*,\s*\d+)*)\]/g)].flatMap((m) =>
        m[1].split(",").map((n) => Number(n.trim()))
      )
    );
    const used = answer.sources.filter((source) => cited.has(source.n));
    return used.length > 0 ? used : answer.sources;
  }, [pending, answer.content, answer.sources]);

  return (
    <div className="flex items-start gap-3">
      <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-md border border-neutral-content bg-base-200">
        <i className="bi-chat-dots text-primary leading-none"></i>
      </div>
      <div className="min-w-0 flex-1 rounded-lg border border-neutral-content bg-base-200 px-4 py-3 text-sm leading-relaxed break-words">
        {answer.content ? (
          <AnswerText text={answer.content} sources={sources} />
        ) : (
          pending && (
            <p className="text-neutral animate-pulse">{t("chat_thinking")}</p>
          )
        )}
        {answer.stopped && (
          <p className="mt-2 text-xs text-neutral italic">
            {t("chat_stopped")}
          </p>
        )}
        {listed.length > 0 && <SourceList sources={listed} />}
        {answer.recalled.length > 0 && (
          <p className="mt-3 text-xs text-neutral">
            {t("chat_recalled")}{" "}
            {answer.recalled.map((thread, i) => (
              <span key={thread.id}>
                {i > 0 && ", "}
                <Link
                  to={`/chat/${thread.id}`}
                  className="hover:text-primary hover:underline"
                >
                  {thread.title || t("chat_untitled")}
                </Link>
              </span>
            ))}
          </p>
        )}
      </div>
    </div>
  );
}
