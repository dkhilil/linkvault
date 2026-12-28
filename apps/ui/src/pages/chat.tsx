import { FormEvent, useEffect, useMemo, useRef, useState } from "react";
import { Navigate, useNavigate, useParams } from "react-router";
import { useTranslation } from "react-i18next";
import { toast } from "react-hot-toast";
import { useConfig } from "@linkwarden/router/config";
import { useCollections } from "@linkwarden/router/collections";
import {
  useChatStatus,
  useChatStream,
  useChatThread,
  useUpdateChatThread,
} from "@linkwarden/router/chat";
import PageHeader from "@/components/PageHeader";
import Drawer from "@/components/Drawer";
import ChatList from "@/components/Chat/ChatList";
import ChatAnswer from "@/components/Chat/ChatAnswer";
import { Button } from "@/components/ui/button";

const EXAMPLES = ["chat_example_1", "chat_example_2", "chat_example_3"];

function UserMessage({ content }: { content: string }) {
  return (
    <div className="self-end max-w-[85%] rounded-lg border border-primary/20 bg-primary/10 px-4 py-2 text-sm whitespace-pre-wrap break-words">
      {content}
    </div>
  );
}

export default function Page() {
  const { t, i18n } = useTranslation();
  const navigate = useNavigate();
  const params = useParams();
  const { data: config } = useConfig();
  const enabled = config?.CHAT === true;
  const { data: status } = useChatStatus({ enabled });
  const { data: collections = [], isSuccess: collectionsLoaded } =
    useCollections();

  const idIsValid = params.id === undefined || /^[1-9]\d*$/.test(params.id);
  const activeId =
    params.id !== undefined && idIsValid ? Number(params.id) : null;

  const chat = useChatStream();
  const thread = useChatThread(enabled ? activeId : null);
  const updateThread = useUpdateChatThread();

  const [input, setInput] = useState("");
  // The collection filter of the next new chat; an open chat has its own
  const [newCollectionId, setNewCollectionId] = useState<number | null>(null);
  // Shown in the chat it happened in (null: a new chat)
  const [error, setError] = useState<{
    threadId: number | null;
    message: string;
  } | null>(null);
  const [drawerOpen, setDrawerOpen] = useState(false);

  const scrollRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLTextAreaElement>(null);
  // Follow the answer unless the user scrolled up to read something
  const stickToBottom = useRef(true);
  const activeIdRef = useRef(activeId);
  activeIdRef.current = activeId;

  const streaming = chat.exchange?.streaming ?? false;
  const exchange =
    chat.exchange && chat.exchange.threadId === activeId ? chat.exchange : null;
  const loaded = useMemo(
    () => (activeId !== null ? thread.data?.messages ?? [] : []),
    [activeId, thread.data]
  );
  // The exchange shows until the thread's messages hold its question; while
  // it streams, a refetch may already hold the stored question, shown here
  // only once.
  const pendingId = exchange?.userMessage?.id;
  const showExchange =
    exchange !== null &&
    (exchange.streaming ||
      pendingId === undefined ||
      !loaded.some((message) => message.id === pendingId));
  const messages =
    showExchange && pendingId !== undefined
      ? loaded.filter((message) => message.id !== pendingId)
      : loaded;
  const shownError = error && error.threadId === activeId ? error : null;

  const sortedCollections = useMemo(
    () =>
      collections
        .filter((collection) => collection.id !== undefined)
        .sort((a, b) => a.name.localeCompare(b.name)),
    [collections]
  );

  // Opening another chat stops an answer streaming into this one
  useEffect(() => {
    stickToBottom.current = true;
    if (streaming && !chat.isStreamingFor(activeId)) chat.stop();
  }, [activeId]);

  useEffect(() => {
    const element = scrollRef.current;
    if (element && stickToBottom.current)
      element.scrollTop = element.scrollHeight;
  }, [messages, exchange, shownError]);

  if (!idIsValid) return <Navigate to="/chat" replace />;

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

  const send = async (question: string) => {
    const content = question.trim();
    if (!content || streaming) return;

    stickToBottom.current = true;
    setInput("");
    setError(null);

    const origin = activeId;
    let created: number | null = null;
    const result = await chat.send(content, {
      threadId: activeId,
      collectionId: activeId === null ? newCollectionId : null,
      onThread: (newThread) => {
        if (activeId !== null) return;
        created = newThread.id;
        navigate(`/chat/${newThread.id}`, { replace: true });
      },
    });

    // Nothing to give back after a fresh chat was started meanwhile
    if (!result.ok && !result.discarded) {
      const stillHere =
        activeIdRef.current === origin ||
        (created !== null && activeIdRef.current === created);
      // The server dropped the question: give it back to send again, in
      // the chat it was asked in only
      if (!result.kept && stillHere) setInput((value) => value || content);
      if (result.error)
        setError({ threadId: result.threadId, message: result.error });
      if (result.threadId === null && created !== null && stillHere)
        navigate("/chat", { replace: true });
    }
    requestAnimationFrame(() => inputRef.current?.focus());
  };

  const newChat = () => {
    chat.reset();
    setError(null);
    setInput("");
    setDrawerOpen(false);
    navigate("/chat");
    inputRef.current?.focus();
  };

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    send(input);
  };

  const collectionValue =
    activeId !== null
      ? thread.data?.thread.collectionId ?? null
      : newCollectionId;
  // A chat's collection that was unshared or deleted since: shown as such,
  // so picking "All collections" is a change
  const collectionUnavailable =
    collectionValue !== null &&
    collectionsLoaded &&
    !sortedCollections.some((collection) => collection.id === collectionValue);

  const changeCollection = (collectionId: number | null) => {
    if (activeId === null) return setNewCollectionId(collectionId);
    updateThread.mutate(
      { id: activeId, collectionId },
      { onError: (e) => toast.error(e.message) }
    );
  };

  const statusLine = status
    ? t("chat_status", {
        indexed: status.indexed.toLocaleString(i18n.language),
        links: status.links.toLocaleString(i18n.language),
      })
    : undefined;

  const list = (onSelect?: () => void) => (
    <ChatList
      activeId={activeId}
      onNewChat={newChat}
      onSelect={onSelect}
      onActiveDeleted={() => {
        chat.reset();
        setError(null);
        navigate("/chat", { replace: true });
      }}
    />
  );

  const isEmpty = activeId === null && !exchange && !shownError;

  return (
    <div className="p-3 flex gap-4 w-full h-full min-h-0">
      <aside className="hidden md:flex w-60 shrink-0 flex-col min-h-0 border-r border-neutral-content pr-3">
        {list()}
      </aside>

      <div className="flex-1 min-w-0 flex flex-col gap-4 min-h-0">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex items-center gap-2 min-w-0">
            <Button
              variant="ghost"
              size="icon"
              className="md:hidden shrink-0"
              aria-label={t("chat_list")}
              title={t("chat_list")}
              onClick={() => setDrawerOpen(true)}
            >
              <i className="bi-layout-sidebar text-lg"></i>
            </Button>
            <PageHeader
              icon="bi-chat-dots"
              title={t("chat")}
              description={statusLine}
            />
          </div>
          <div className="flex items-center gap-2">
            <select
              aria-label={t("chat_scope")}
              title={t("chat_scope")}
              value={collectionValue ?? ""}
              disabled={
                streaming ||
                updateThread.isPending ||
                (activeId !== null && !thread.data)
              }
              onChange={(e) =>
                changeCollection(e.target.value ? Number(e.target.value) : null)
              }
              className="select border border-neutral-content focus:outline-none focus:border-primary duration-100 bg-base-200 rounded-md min-h-0 h-9 leading-4 py-1 pl-3 text-sm max-w-[14rem]"
            >
              <option value="">{t("chat_all_collections")}</option>
              {collectionUnavailable && (
                <option value={String(collectionValue)} disabled>
                  {t("chat_unavailable_collection")}
                </option>
              )}
              {sortedCollections.map((collection) => (
                <option key={collection.id} value={collection.id}>
                  {collection.name}
                </option>
              ))}
            </select>
            <Button
              variant="outline"
              className="h-9 md:hidden"
              onClick={newChat}
              aria-label={t("chat_new")}
              title={t("chat_new")}
            >
              <i className="bi-plus-lg"></i>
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
            {isEmpty ? (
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
              <>
                {activeId !== null && thread.isLoading && !exchange && (
                  <p className="text-sm text-neutral animate-pulse">
                    {t("chat_loading")}
                  </p>
                )}
                {activeId !== null && thread.error && !exchange && (
                  <p role="alert" className="text-sm text-error">
                    <i className="bi-exclamation-circle mr-1"></i>
                    {thread.error.message}
                  </p>
                )}
                {messages.map((message) =>
                  message.role === "user" ? (
                    <UserMessage key={message.id} content={message.content} />
                  ) : (
                    <ChatAnswer
                      key={message.id}
                      answer={message}
                      pending={false}
                    />
                  )
                )}
                {showExchange && exchange && (
                  <>
                    <UserMessage content={exchange.question} />
                    <ChatAnswer
                      answer={exchange.answer}
                      pending={exchange.streaming}
                    />
                  </>
                )}
              </>
            )}
            {shownError && (
              <p role="alert" className="text-sm text-error">
                <i className="bi-exclamation-circle mr-1"></i>
                {shownError.message}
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
              <Button type="button" variant="outline" onClick={chat.stop}>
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

      {drawerOpen && (
        <Drawer toggleDrawer={() => setDrawerOpen(false)} direction="left">
          {list(() => setDrawerOpen(false))}
        </Drawer>
      )}
    </div>
  );
}
