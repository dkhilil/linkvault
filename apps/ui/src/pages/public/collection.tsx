import getPublicCollectionData from "@/lib/client/getPublicCollectionData";
import {
  AccountSettings,
  CollectionIncludingMembersAndLinkCount,
  ViewMode,
} from "@linkwarden/types/global";
import { useNavigate, useParams, useSearchParams } from "react-router";
import React, { useEffect, useState } from "react";
import ProfilePhoto from "@/components/ProfilePhoto";
import ToggleDarkMode from "@/components/ToggleDarkMode";
import getPublicUserData from "@/lib/client/getPublicUserData";
import SearchBar from "@/components/SearchBar";
import EditCollectionSharingModal from "@/components/ModalContent/EditCollectionSharingModal";
import { useTranslation } from "react-i18next";
import LinkListOptions from "@/components/LinkListOptions";
import { usePublicLinks } from "@linkwarden/router/publicLinks";
import Links from "@/components/LinkViews/Links";
import { usePublicTags } from "@linkwarden/router/publicTags";
import { Button } from "@/components/ui/button";
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import useTheme from "@/hooks/useTheme";
import { Separator } from "@/components/ui/separator";
import useLinkSort from "@/hooks/useLinkSort";

export default function PublicCollections() {
  const { t } = useTranslation();

  const theme = useTheme();

  const { id } = useParams();
  const [searchParams] = useSearchParams();
  const q = searchParams.get("q");
  const navigate = useNavigate();

  const [collectionOwner, setCollectionOwner] = useState<
    Partial<AccountSettings>
  >({});

  const handleTagSelection = (tag: string | undefined) => {
    if (tag) {
      return navigate(
        "/public/collections/" + id + "?q=" + encodeURIComponent(tag || "")
      );
    } else {
      return navigate("/public/collections/" + id);
    }
  };

  const [sortBy, setSortBy] = useLinkSort();

  const { data: tags } = usePublicTags();

  const { links, data } = usePublicLinks({
    sort: sortBy,
    searchQueryString: q ? q : undefined,
  });
  const [collection, setCollection] =
    useState<CollectionIncludingMembersAndLinkCount>();
  useEffect(() => {
    if (id) {
      getPublicCollectionData(Number(id)).then((res) => {
        if (res.status === 400) {
          navigate("/dashboard");
        } else {
          setCollection(res.response);
        }
      });
    }
  }, []);

  useEffect(() => {
    if (collection) {
      getPublicUserData(collection.ownerId as number).then((owner) =>
        setCollectionOwner(owner)
      );
    }
  }, [collection]);

  const [editCollectionSharingModal, setEditCollectionSharingModal] =
    useState(false);

  const [viewMode, setViewMode] = useState<ViewMode>(
    (localStorage.getItem("viewMode") as ViewMode) || ViewMode.Card
  );

  if (!collection) return <></>;
  else
    return (
      <div
        className="h-96"
        style={{
          backgroundImage: `linear-gradient(${collection?.color}30 10%, ${
            theme === "light" ? "#f3f4f6" : "#262626"
          } 13rem, ${theme === "light" ? "#ffffff" : "#171717"} 100%)`,
        }}
      >
        {collection && (
          <>
            <title>{`${collection.name} | LinkVault`}</title>
            <meta
              property="og:title"
              content={`${collection.name} | LinkVault`}
            />
          </>
        )}
        <div className="lg:w-3/4 max-w-[1500px] w-full mx-auto p-5 bg">
          <div className="flex justify-between gap-2">
            <div className="w-full">
              <p className="text-4xl font-thin mb-2 mt-10">{collection.name}</p>

              <div className="mt-3">
                <div className={`min-w-[15rem]`}>
                  <div className="flex gap-1 justify-center sm:justify-end items-center w-fit">
                    <div
                      className="flex items-center z-10 px-1 py-1 rounded-full cursor-pointer hover:bg-base-content/20 transition-colors duration-200"
                      onClick={() => setEditCollectionSharingModal(true)}
                    >
                      {collectionOwner.id && (
                        <ProfilePhoto
                          src={collectionOwner.image || undefined}
                          name={collectionOwner.name}
                        />
                      )}
                      {collection.members
                        .sort(
                          (a, b) => (a.userId as number) - (b.userId as number)
                        )
                        .map((e, i) => {
                          return (
                            <ProfilePhoto
                              key={i}
                              src={e.user.image ? e.user.image : undefined}
                              name={e.user.name}
                              className="-ml-3"
                            />
                          );
                        })
                        .slice(0, 3)}
                      {collection.members.length - 3 > 0 && (
                        <div
                          className={`avatar drop-shadow-md placeholder -ml-3`}
                        >
                          <div className="bg-base-100 text-neutral rounded-full w-8 h-8 ring-2 ring-neutral-content">
                            <span>+{collection.members.length - 3}</span>
                          </div>
                        </div>
                      )}
                    </div>

                    <p className="text-neutral text-sm">
                      {collection.members.length > 0 &&
                      collection.members.length === 1
                        ? t("by_author_and_other", {
                            author: collectionOwner.name,
                            count: collection.members.length,
                          })
                        : collection.members.length > 0 &&
                            collection.members.length !== 1
                          ? t("by_author_and_others", {
                              author: collectionOwner.name,
                              count: collection.members.length,
                            })
                          : t("by_author", {
                              author: collectionOwner.name,
                            })}
                    </p>
                  </div>
                </div>
              </div>

              <p className="mt-5">{collection.description}</p>
            </div>

            <div className="flex flex-col gap-2 items-center mt-10 min-w-fit">
              <TooltipProvider>
                <Tooltip>
                  <TooltipTrigger>
                    <a
                      href="https://github.com/hankeybannister/linkvault"
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      <img
                        src={`/icon.png`}
                        width={512}
                        height={512}
                        alt={t("linkwarden_icon")}
                        className="h-8 w-fit mx-auto rounded"
                      />
                    </a>
                  </TooltipTrigger>
                  <TooltipContent side="left">
                    <p>{t("list_created_with_linkwarden")}</p>
                  </TooltipContent>
                </Tooltip>
              </TooltipProvider>

              <ToggleDarkMode align="left" />

              <TooltipProvider>
                <Tooltip>
                  <TooltipTrigger>
                    <Button asChild variant="ghost" size="icon">
                      <a
                        href={`/public/collections/${collection.id}/rss`}
                        target="_blank"
                        className="text-neutral"
                      >
                        <i className="bi bi-rss text-xl"></i>
                      </a>
                    </Button>
                  </TooltipTrigger>
                  <TooltipContent side="left">
                    <p>{t("rss_feed")}</p>
                  </TooltipContent>
                </Tooltip>
              </TooltipProvider>
            </div>
          </div>

          <Separator className="mt-5" />

          <div className="flex mb-5 mt-10 flex-col gap-5">
            <LinkListOptions
              t={t}
              viewMode={viewMode}
              setViewMode={setViewMode}
              sortBy={sortBy}
              setSortBy={setSortBy}
              links={links}
            >
              <SearchBar
                placeholder={
                  collection._count?.links === 1
                    ? t("search_count_link", {
                        count: collection._count?.links,
                      })
                    : t("search_count_links", {
                        count: collection._count?.links,
                      })
                }
              />
            </LinkListOptions>
            {tags && tags[0] && (
              <div className="flex gap-2 mt-2 mb-6 flex-wrap">
                <button
                  className="max-w-full"
                  onClick={() => handleTagSelection(undefined)}
                >
                  <div
                    className={`${
                      !q
                        ? "bg-primary/20"
                        : "bg-neutral-content/20 hover:bg-neutral/20"
                    } duration-100 py-1 px-2 cursor-pointer flex items-center gap-2 rounded-md h-8`}
                  >
                    <p className="truncate px-3">{t("all_links")}</p>
                  </div>
                </button>
                {tags
                  .map((t) => t.name)
                  .filter((item, pos, self) => self.indexOf(item) === pos)
                  .sort((a, b) => a.localeCompare(b))
                  .map((e, i) => {
                    const active = q === e;
                    return (
                      <button
                        className="max-w-full"
                        key={i}
                        onClick={() => handleTagSelection(e)}
                      >
                        <div
                          className={`${
                            active
                              ? "bg-primary/20"
                              : "bg-neutral-content/20 hover:bg-neutral/20"
                          } duration-100 py-1 px-2 cursor-pointer flex items-center gap-2 rounded-md h-8`}
                        >
                          <i className="bi-hash text-xl text-primary drop-shadow"></i>
                          <p className="truncate pr-3">{e}</p>
                        </div>
                      </button>
                    );
                  })}
              </div>
            )}
            <Links
              links={
                links?.map((e, i) => {
                  const linkWithCollectionData = {
                    ...e,
                    collection: collection, // Append collection data
                  };
                  return linkWithCollectionData;
                }) as any
              }
              layout={viewMode}
              useData={data}
            />
            {!data.isLoading && links && !links[0] && (
              <p>{t("nothing_found")}</p>
            )}
          </div>
        </div>
        {editCollectionSharingModal && (
          <EditCollectionSharingModal
            onClose={() => setEditCollectionSharingModal(false)}
            activeCollection={collection}
          />
        )}
      </div>
    );
}
