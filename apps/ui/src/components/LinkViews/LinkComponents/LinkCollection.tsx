import Icon from "@/components/Icon";
import {
  CollectionIncludingMembersAndLinkCount,
  LinkIncludingShortenedCollectionAndTags,
} from "@linkwarden/types/global";
import { IconWeight } from "@phosphor-icons/react";
import { Link } from "react-router";
import React from "react";
import { useCollectionParents } from "@/hooks/useCollectionTree";

function LinkCollection({
  link,
  collection,
  isPublicRoute,
}: {
  link: LinkIncludingShortenedCollectionAndTags;
  collection: CollectionIncludingMembersAndLinkCount;
  isPublicRoute: boolean;
}) {
  const parents = useCollectionParents(link.collection.id ?? undefined);

  return !isPublicRoute && collection?.name ? (
    <>
      <Link
        to={`/collections/${link.collection.id}`}
        onClick={(e) => {
          e.stopPropagation();
        }}
        className="flex items-center gap-1 max-w-full w-fit hover:opacity-70 duration-100 select-none"
        title={[...parents.map((parent) => parent.name), collection.name].join(
          " / "
        )}
      >
        {link.collection.icon ? (
          <Icon
            icon={link.collection.icon}
            size={20}
            weight={(link.collection.iconWeight || "regular") as IconWeight}
            color={link.collection.color}
          />
        ) : (
          <i
            className="bi-folder-fill text-lg"
            style={{ color: link.collection.color }}
          ></i>
        )}
        <p className="truncate">{collection?.name}</p>
      </Link>
    </>
  ) : null;
}

export default React.memo(LinkCollection);
