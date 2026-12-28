import { useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import { toast } from "react-hot-toast";
import clsx from "clsx";
import {
  ChatThread,
  useChatThreads,
  useDeleteChatThread,
  useUpdateChatThread,
} from "@linkwarden/router/chat";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import ConfirmationModal from "@/components/ConfirmationModal";

const TITLE_MAX = 120;
const SEARCH_DELAY_MS = 300;

const GROUPS = [
  "pinned",
  "chat_group_today",
  "chat_group_yesterday",
  "chat_group_week",
  "chat_group_month",
  "chat_group_older",
] as const;

type Group = (typeof GROUPS)[number];

// By the calendar days between the last activity and today, in local time
const groupOf = (thread: ChatThread, today: Date): Group => {
  if (thread.pinned) return "pinned";
  const updated = new Date(thread.updatedAt);
  updated.setHours(0, 0, 0, 0);
  // Rounded: a day across a daylight saving change is 23 or 25 hours long
  const days = Math.round((today.getTime() - updated.getTime()) / 86400000);
  if (days <= 0) return "chat_group_today";
  if (days === 1) return "chat_group_yesterday";
  if (days <= 7) return "chat_group_week";
  if (days <= 30) return "chat_group_month";
  return "chat_group_older";
};

function ThreadRow({
  thread,
  active,
  onSelect,
  onDelete,
}: {
  thread: ChatThread;
  active: boolean;
  onSelect?: () => void;
  onDelete: (thread: ChatThread) => void;
}) {
  const { t } = useTranslation();
  const updateThread = useUpdateChatThread();
  const [editing, setEditing] = useState(false);
  const [title, setTitle] = useState("");
  const inputRef = useRef<HTMLInputElement>(null);
  // Set by Rename: focus then goes to the title input, not back to the menu
  // button
  const renaming = useRef(false);
  const label = thread.title || t("chat_untitled");

  useEffect(() => {
    if (!editing) return;
    inputRef.current?.focus();
    inputRef.current?.select();
  }, [editing]);

  const save = () => {
    if (!editing) return;
    setEditing(false);
    const value = title.trim();
    if (!value || value === thread.title) return;
    updateThread.mutate(
      { id: thread.id, title: value },
      { onError: (error) => toast.error(error.message) }
    );
  };

  return (
    <li
      className={clsx(
        "group flex items-center gap-1 rounded-md pr-1 duration-100",
        active ? "bg-primary/20" : "hover:bg-neutral-content/50"
      )}
    >
      {editing ? (
        <input
          ref={inputRef}
          aria-label={t("chat_title")}
          value={title}
          maxLength={TITLE_MAX}
          onChange={(e) => setTitle(e.target.value)}
          onBlur={save}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.nativeEvent.isComposing) {
              e.preventDefault();
              save();
            } else if (e.key === "Escape") {
              e.preventDefault();
              setEditing(false);
            }
          }}
          className="flex-1 min-w-0 m-0.5 rounded-md border border-primary bg-base-100 px-2 py-1 text-sm outline-none"
        />
      ) : (
        <Link
          to={`/chat/${thread.id}`}
          onClick={onSelect}
          aria-current={active ? "page" : undefined}
          title={label}
          className={clsx(
            "flex-1 min-w-0 truncate px-2 py-1.5 text-sm",
            !thread.title && "text-neutral"
          )}
        >
          {label}
        </Link>
      )}
      {!editing && (
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <Button
              variant="ghost"
              size="icon"
              aria-label={t("chat_options", { title: label })}
              title={t("chat_options", { title: label })}
              className="h-7 w-7 shrink-0 sm:opacity-0 sm:group-hover:opacity-100 focus-visible:opacity-100 data-[state=open]:opacity-100"
            >
              <i className="bi-three-dots text-neutral"></i>
            </Button>
          </DropdownMenuTrigger>
          <DropdownMenuContent
            side="bottom"
            align="end"
            onCloseAutoFocus={(e) => {
              if (!renaming.current) return;
              renaming.current = false;
              e.preventDefault();
            }}
          >
            <DropdownMenuItem
              onSelect={() => {
                renaming.current = true;
                setTitle(thread.title);
                setEditing(true);
              }}
            >
              <i className="bi-pencil-square" />
              {t("chat_rename")}
            </DropdownMenuItem>
            <DropdownMenuItem
              onSelect={() =>
                updateThread.mutate(
                  { id: thread.id, pinned: !thread.pinned },
                  { onError: (error) => toast.error(error.message) }
                )
              }
            >
              <i className={thread.pinned ? "bi-pin-angle-fill" : "bi-pin"} />
              {thread.pinned ? t("unpin") : t("chat_pin")}
            </DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuItem
              onSelect={() => onDelete(thread)}
              className="text-error"
            >
              <i className="bi-trash" />
              {t("delete")}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      )}
    </li>
  );
}

type Props = {
  activeId: number | null;
  onNewChat: () => void;
  // Called after a chat is picked, e.g. to close the phone drawer
  onSelect?: () => void;
  // Called after the open chat was deleted
  onActiveDeleted: () => void;
};

export default function ChatList({
  activeId,
  onNewChat,
  onSelect,
  onActiveDeleted,
}: Props) {
  const { t } = useTranslation();
  const [search, setSearch] = useState("");
  const [q, setQ] = useState("");
  const [deleting, setDeleting] = useState<ChatThread | null>(null);
  const deleteThread = useDeleteChatThread();
  const { data: threads, isLoading } = useChatThreads({ q });

  useEffect(() => {
    const timer = setTimeout(() => setQ(search.trim()), SEARCH_DELAY_MS);
    return () => clearTimeout(timer);
  }, [search]);

  const groups = useMemo(() => {
    const today = new Date();
    today.setHours(0, 0, 0, 0);
    const byGroup = new Map<Group, ChatThread[]>();
    for (const thread of threads ?? []) {
      const group = groupOf(thread, today);
      byGroup.set(group, [...(byGroup.get(group) ?? []), thread]);
    }
    return GROUPS.filter((group) => byGroup.has(group)).map((group) => ({
      group,
      threads: byGroup.get(group)!,
    }));
  }, [threads]);

  return (
    <div className="flex flex-col gap-3 h-full min-h-0">
      <Button variant="outline" className="h-9 w-full" onClick={onNewChat}>
        <i className="bi-plus-lg"></i>
        {t("chat_new")}
      </Button>
      <label className="relative block">
        <i className="bi-search absolute left-2.5 top-1/2 -translate-y-1/2 text-neutral text-sm"></i>
        <input
          type="search"
          aria-label={t("chat_search")}
          placeholder={t("chat_search")}
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          className="w-full rounded-md border border-neutral-content bg-base-200 py-1.5 pl-8 pr-2 text-sm outline-none focus:border-primary duration-100"
        />
      </label>
      <nav
        aria-label={t("chat_list")}
        className="flex-1 min-h-0 overflow-y-auto flex flex-col gap-3"
      >
        {!isLoading && groups.length === 0 && (
          <p className="px-2 text-sm text-neutral">
            {q ? t("chat_search_empty") : t("chat_list_empty")}
          </p>
        )}
        {groups.map(({ group, threads }) => (
          <section key={group} aria-label={t(group)}>
            <p className="eyebrow px-2 mb-1">{t(group)}</p>
            <ul className="flex flex-col gap-0.5">
              {threads.map((thread) => (
                <ThreadRow
                  key={thread.id}
                  thread={thread}
                  active={thread.id === activeId}
                  onSelect={onSelect}
                  onDelete={setDeleting}
                />
              ))}
            </ul>
          </section>
        ))}
      </nav>

      {deleting && (
        <ConfirmationModal
          title={t("chat_delete")}
          toggleModal={() => setDeleting(null)}
          onConfirmed={async () => {
            try {
              await deleteThread.mutateAsync(deleting.id);
              if (deleting.id === activeId) onActiveDeleted();
            } catch (error) {
              toast.error(
                error instanceof Error ? error.message : String(error)
              );
            }
          }}
        >
          <p>
            {t("chat_delete_confirmation", {
              title: deleting.title || t("chat_untitled"),
            })}
          </p>
        </ConfirmationModal>
      )}
    </div>
  );
}
