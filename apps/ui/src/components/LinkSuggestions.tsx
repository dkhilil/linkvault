import { useEffect, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import toast from "react-hot-toast";
import { LinkIncludingShortenedCollectionAndTags } from "@linkwarden/types/global";
import { useConfig } from "@linkwarden/router/config";
import { useUser } from "@linkwarden/router/user";
import {
  useApplySuggestion,
  useLinkSuggestion,
  useUndoFiling,
} from "@linkwarden/router/suggestions";
import clsx from "clsx";
import { Button } from "./ui/button";

type Props = {
  link: LinkIncludingShortenedCollectionAndTags;
};

// Under a link's collection, for its owner: where a link in Unorganized
// could go (one tap moves it, with the tags left selected), or, for a link
// filed automatically, where it came from and a way back.
export default function LinkSuggestions({ link }: Props) {
  const { t } = useTranslation();
  const { data: config } = useConfig();
  const { data: user } = useUser();

  const inUnorganized =
    link.collection.name === "Unorganized" && !link.collection.parentId;
  const owned = !!user?.id && link.collection.ownerId === user.id;
  const { data: suggestion } = useLinkSuggestion(link.id, {
    enabled: config?.CHAT === true && owned,
    waiting: inUnorganized,
  });

  const [leftOut, setLeftOut] = useState<number[]>([]);
  useEffect(() => setLeftOut([]), [link.id]);

  const apply = useApplySuggestion();
  const undo = useUndoFiling();

  // Filed while this was open: the link shown is still in Unorganized.
  const queryClient = useQueryClient();
  const filedMeanwhile = inUnorganized && suggestion?.status === "filed";
  useEffect(() => {
    if (!filedMeanwhile) return;
    queryClient.invalidateQueries({ queryKey: ["links"] });
    queryClient.invalidateQueries({ queryKey: ["link", link.id] });
  }, [filedMeanwhile, link.id]);

  if (!suggestion || !link.id) return null;
  const linkId = link.id;

  if (suggestion.status === "filed" && suggestion.filedFrom) {
    const from = suggestion.filedFrom;
    return (
      <div
        className="mt-2 rounded-md border border-neutral-content p-2 text-sm flex flex-wrap items-center justify-between gap-2"
        data-testid="filed-automatically"
      >
        <div>
          <p>{t("suggestion_filed", { collection: from.name })}</p>
          {suggestion.addedTags.length > 0 && (
            <p className="text-neutral text-xs">
              {t("suggestion_tags_added", {
                tags: suggestion.addedTags.map((tag) => tag.name).join(", "),
              })}
            </p>
          )}
        </div>
        <Button
          size="sm"
          variant="outline"
          disabled={undo.isPending}
          onClick={async () => {
            try {
              await undo.mutateAsync(linkId);
              toast.success(t("suggestion_undone", { collection: from.name }));
            } catch (error) {
              toast.error((error as Error).message);
            }
          }}
        >
          {t("suggestion_undo")}
        </Button>
      </div>
    );
  }

  if (!inUnorganized || suggestion.collections.length === 0) return null;

  const tagIds = suggestion.tags
    .map((tag) => tag.id)
    .filter((id) => !leftOut.includes(id));

  return (
    <div className="mt-2 flex flex-col gap-2" data-testid="link-suggestions">
      <p className="text-sm text-neutral">{t("suggested_collections")}</p>
      <div className="flex flex-wrap gap-2">
        {suggestion.collections.map((collection) => (
          <Button
            key={collection.id}
            size="sm"
            variant="outline"
            disabled={apply.isPending}
            onClick={async () => {
              try {
                await apply.mutateAsync({
                  linkId,
                  collectionId: collection.id,
                  tagIds,
                });
                toast.success(
                  t("suggestion_moved", { collection: collection.path })
                );
              } catch (error) {
                toast.error((error as Error).message);
              }
            }}
          >
            <i className="bi-folder" />
            {collection.path}
          </Button>
        ))}
      </div>
      {suggestion.tags.length > 0 && (
        <>
          <p className="text-sm text-neutral">{t("suggested_tags")}</p>
          <div className="flex flex-wrap gap-2 text-xs">
            {suggestion.tags.map((tag) => {
              const selected = !leftOut.includes(tag.id);
              return (
                <button
                  key={tag.id}
                  type="button"
                  aria-pressed={selected}
                  className={clsx(
                    "py-1 px-2 rounded-sm duration-150",
                    selected
                      ? "bg-primary/20 text-base-content"
                      : "bg-base-200 text-neutral line-through"
                  )}
                  onClick={() =>
                    setLeftOut(
                      selected
                        ? [...leftOut, tag.id]
                        : leftOut.filter((id) => id !== tag.id)
                    )
                  }
                >
                  {tag.name}
                </button>
              );
            })}
          </div>
        </>
      )}
    </div>
  );
}
