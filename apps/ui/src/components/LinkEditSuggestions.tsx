import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import clsx from "clsx";
import { useConfig } from "@linkwarden/router/config";
import {
  SuggestedCollection,
  useSuggestForLink,
} from "@linkwarden/router/suggestions";
import { Button } from "./ui/button";

type Props = {
  linkId: number;
  collectionId?: number | null;
  tagNames: string[];
  onPickCollection: (collection: SuggestedCollection) => void;
  onToggleTag: (name: string) => void;
};

// In the link edit form, for the link's owner: asks where the link could go
// and offers the answer as choices for the collection and tag fields; the
// form is saved as usual.
export default function LinkEditSuggestions({
  linkId,
  collectionId,
  tagNames,
  onPickCollection,
  onToggleTag,
}: Props) {
  const { t } = useTranslation();
  const { data: config } = useConfig();
  const suggest = useSuggestForLink();

  useEffect(() => suggest.reset(), [linkId]);

  if (config?.CHAT !== true) return null;
  const suggestion = suggest.data;
  const lowerTags = tagNames.map((name) => name.toLowerCase());

  return (
    <div className="mt-2 flex flex-col gap-2" data-testid="edit-suggestions">
      <Button
        type="button"
        size="sm"
        variant="outline"
        className="w-fit"
        disabled={suggest.isPending}
        onClick={() => suggest.mutate(linkId)}
      >
        <i className="bi-stars" />
        {suggest.isPending ? t("share_finding") : t("suggest")}
      </Button>
      {suggest.isError && (
        <p className="text-sm text-neutral">{t("suggest_failed")}</p>
      )}
      {suggestion && suggestion.collections.length === 0 && (
        <p className="text-sm text-neutral">{t("suggest_none")}</p>
      )}
      {suggestion && suggestion.collections.length > 0 && (
        <div className="flex flex-col gap-1">
          <p className="text-xs text-neutral">{t("suggested_collections")}</p>
          <div
            className="flex flex-wrap gap-2"
            data-testid="edit-suggested-collections"
          >
            {suggestion.collections.map((c) => (
              <Button
                key={c.id}
                type="button"
                size="sm"
                variant={collectionId === c.id ? "primary" : "outline"}
                aria-pressed={collectionId === c.id}
                onClick={() => onPickCollection(c)}
              >
                <i className="bi-folder" />
                {c.path}
              </Button>
            ))}
          </div>
        </div>
      )}
      {suggestion && suggestion.tags.length > 0 && (
        <div className="flex flex-col gap-1">
          <p className="text-xs text-neutral">{t("suggest_tags")}</p>
          <div className="flex flex-wrap gap-2 text-xs">
            {suggestion.tags.map((tag) => {
              const selected = lowerTags.includes(tag.name.toLowerCase());
              return (
                <button
                  key={tag.id}
                  type="button"
                  aria-pressed={selected}
                  className={clsx(
                    "py-1 px-2 rounded-sm duration-150",
                    selected
                      ? "bg-primary/20 text-base-content"
                      : "bg-base-200 text-neutral"
                  )}
                  onClick={() => onToggleTag(tag.name)}
                >
                  {tag.name}
                </button>
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
}
