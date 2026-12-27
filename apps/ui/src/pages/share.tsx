import { useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { useTranslation } from "react-i18next";
import toast from "react-hot-toast";
import clsx from "clsx";
import { useConfig } from "@linkwarden/router/config";
import { useAddLink } from "@linkwarden/router/links";
import { usePageSuggestion } from "@linkwarden/router/suggestions";
import CollectionSelection from "@/components/InputSelect/CollectionSelection";
import TagSelection from "@/components/InputSelect/TagSelection";
import TextInput from "@/components/TextInput";
import unescapeString from "@/lib/client/unescapeString";
import { Button } from "@/components/ui/button";

type Choice = { id?: number; name: string };

const unorganized: Choice = { name: "Unorganized" };

// Android apps share "Title https://..." as text more often than as url.
const firstURL = (text: string) => text.match(/https?:\/\/[^\s<>"']+/)?.[0];

// The web app's share target (site.webmanifest): what another app shares
// lands here with the collections and tags the server suggests, to save in
// one tap or after picking another collection.
export default function Share() {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const shared = {
    url: params.get("url") ?? "",
    title: params.get("title") ?? "",
    text: params.get("text") ?? "",
  };
  const url = shared.url || firstURL(shared.text) || "";

  const { data: config } = useConfig();
  const suggestionsOn = config?.CHAT === true;
  const {
    data: suggestion,
    isFetching,
    isError,
  } = usePageSuggestion(shared, { enabled: suggestionsOn && !!url });

  // Until the user picks, the first suggestion and the sure tags.
  const [picked, setPicked] = useState<Choice | null>(null);
  const [pickedTags, setPickedTags] = useState<string[] | null>(null);
  const [name, setName] = useState<string | null>(null);
  const [description, setDescription] = useState("");
  // Bumped when a suggested tag is toggled, so the tag select shows it.
  const [tagPicks, setTagPicks] = useState(0);
  const [saved, setSaved] = useState<{
    id?: number;
    collection: string;
  } | null>(null);

  const first = suggestion?.collections[0];
  const collection: Choice =
    picked ?? (first ? { id: first.id, name: first.path } : unorganized);
  const tagNames =
    pickedTags ??
    suggestion?.tags.filter((tag) => tag.sure).map((tag) => tag.name) ??
    [];
  const hasTag = (name: string) =>
    tagNames.some((tag) => tag.toLowerCase() === name.toLowerCase());
  const toggleTag = (name: string) => {
    setPickedTags(
      hasTag(name)
        ? tagNames.filter((tag) => tag.toLowerCase() !== name.toLowerCase())
        : [...tagNames, name]
    );
    setTagPicks(tagPicks + 1);
  };
  // Titles read from pages keep their HTML entities (&#8212;), as saved
  // links' names do.
  const title = name ?? unescapeString(suggestion?.title ?? shared.title) ?? "";

  const addLink = useAddLink({ toast, t });

  const save = async () => {
    try {
      const link = await addLink.mutateAsync({
        url,
        name: title.trim() || undefined,
        description: description.trim() || undefined,
        collection: collection.id ? { id: collection.id } : undefined,
        // By name: the server reuses the user's tag of that name or makes one.
        tags: tagNames.map((name) => ({ name })),
      });
      setSaved({ id: link.id, collection: collection.name });
    } catch (error) {
      toast.error((error as Error).message);
    }
  };

  // A share target opened by Android closes like any app screen; opened in
  // a browser tab, there's nothing to go back to.
  const done = () => {
    window.close();
    navigate("/dashboard");
  };

  return (
    <div className="min-h-screen flex items-center justify-center p-4">
      <div className="w-full max-w-md flex flex-col gap-4" data-testid="share">
        <h1 className="text-xl font-bold">{t("share_title")}</h1>

        {!url ? (
          <>
            <p>{t("share_no_address")}</p>
            <Button onClick={done}>{t("share_done")}</Button>
          </>
        ) : saved ? (
          <>
            <p data-testid="share-saved">
              {t("share_saved", { collection: saved.collection })}
            </p>
            <div className="flex gap-2">
              {saved.id && (
                <Button
                  variant="outline"
                  onClick={() => navigate(`/links/${saved.id}`)}
                >
                  {t("share_open")}
                </Button>
              )}
              <Button variant="primary" onClick={done}>
                {t("share_done")}
              </Button>
            </div>
          </>
        ) : (
          <>
            <div>
              <TextInput
                value={title}
                onChange={(e) => setName(e.target.value)}
                placeholder={t("name")}
                className="bg-base-200"
              />
              <p className="text-neutral text-xs mt-1 break-all">{url}</p>
            </div>

            {suggestion?.saved && (
              <p
                className="text-sm text-warning"
                data-testid="share-saved-before"
              >
                {t("share_saved_before", {
                  collection: suggestion.saved.collection.name,
                })}
              </p>
            )}

            <div className="flex flex-col gap-2">
              <p className="text-sm text-neutral">{t("collection")}</p>
              {isFetching && (
                <p className="text-sm text-neutral">{t("share_finding")}</p>
              )}
              {isError && (
                <p className="text-sm text-neutral">
                  {t("share_suggestions_failed")}
                </p>
              )}
              {suggestion && suggestion.collections.length > 0 && (
                <div
                  className="flex flex-wrap gap-2"
                  data-testid="share-collections"
                >
                  {suggestion.collections.map((c) => (
                    <Button
                      key={c.id}
                      size="sm"
                      variant={collection.id === c.id ? "primary" : "outline"}
                      aria-pressed={collection.id === c.id}
                      onClick={() => setPicked({ id: c.id, name: c.path })}
                    >
                      <i className="bi-folder" />
                      {c.path}
                    </Button>
                  ))}
                </div>
              )}
              <CollectionSelection
                key={collection.id ?? 0}
                onChange={(e: { value?: number; label: string } | null) =>
                  setPicked(
                    e?.value ? { id: e.value, name: e.label } : unorganized
                  )
                }
                defaultValue={{ value: collection.id, label: collection.name }}
                creatable={false}
              />
            </div>

            <div className="flex flex-col gap-2">
              <p className="text-sm text-neutral">{t("tags")}</p>
              {suggestion && suggestion.tags.length > 0 && (
                <div
                  className="flex flex-wrap gap-2 text-xs"
                  data-testid="share-tags"
                >
                  {suggestion.tags.map((tag) => {
                    const selected = hasTag(tag.name);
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
                        onClick={() => toggleTag(tag.name)}
                      >
                        {tag.name}
                      </button>
                    );
                  })}
                </div>
              )}
              <TagSelection
                key={`tags-${tagPicks}-${suggestion ? "suggested" : "none"}`}
                onChange={(options: { label: string }[]) =>
                  setPickedTags(options.map((option) => option.label))
                }
                defaultValue={tagNames.map((name) => ({ label: name }))}
              />
            </div>

            <div className="flex flex-col gap-2">
              <p className="text-sm text-neutral">{t("description")}</p>
              <textarea
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                placeholder={t("link_description_placeholder")}
                className="resize-none w-full h-24 rounded-md p-2 border-neutral-content bg-base-200 focus:border-primary border-solid border outline-none duration-100"
              />
            </div>

            <Button
              variant="primary"
              size="full"
              disabled={addLink.isPending}
              onClick={save}
            >
              {t("share_save")}
            </Button>
          </>
        )}
      </div>
    </div>
  );
}
