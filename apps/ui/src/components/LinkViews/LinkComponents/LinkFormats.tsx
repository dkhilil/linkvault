import { formatAvailable } from "@linkwarden/lib/formatStats";
import {
  ArchivedFormat,
  LinkIncludingShortenedCollectionAndTags,
} from "@linkwarden/types/global";
import { useTranslation } from "react-i18next";
import { Link, useLocation } from "react-router";

export default function LinkFormats({
  link,
}: {
  link: LinkIncludingShortenedCollectionAndTags;
}) {
  const { t } = useTranslation();

  const { pathname } = useLocation();

  let isPublic = pathname.startsWith("/public") ? true : undefined;

  return (
    <div className="flex gap-1 text-neutral">
      {formatAvailable(link, "monolith") && (
        <Link
          to={`${isPublic ? "/public" : ""}/preserved/${link?.id}?format=${
            ArchivedFormat.monolith
          }`}
          target="_blank"
          onClick={(e) => {
            e.stopPropagation();
          }}
          className="hover:opacity-70 duration-100"
        >
          <i
            className="bi-filetype-html text-md leading-none"
            title={t("webpage")}
          ></i>
        </Link>
      )}
      {formatAvailable(link, "image") && (
        <Link
          to={`${isPublic ? "/public" : ""}/preserved/${link?.id}?format=${
            link?.image?.endsWith("png")
              ? ArchivedFormat.png
              : ArchivedFormat.jpeg
          }`}
          target="_blank"
          onClick={(e) => {
            e.stopPropagation();
          }}
          className="hover:opacity-70 duration-100"
        >
          <i
            className="bi-file-earmark-image text-md leading-none"
            title={t("image")}
          ></i>
        </Link>
      )}
      {formatAvailable(link, "pdf") && (
        <Link
          to={`${isPublic ? "/public" : ""}/preserved/${link?.id}?format=${
            ArchivedFormat.pdf
          }`}
          target="_blank"
          onClick={(e) => {
            e.stopPropagation();
          }}
          className="hover:opacity-70 duration-100"
        >
          <i
            className="bi-file-earmark-pdf text-md leading-none"
            title={t("pdf")}
          ></i>
        </Link>
      )}
      {formatAvailable(link, "readable") && (
        <Link
          to={`${isPublic ? "/public" : ""}/preserved/${link?.id}?format=${
            ArchivedFormat.readability
          }`}
          target="_blank"
          onClick={(e) => {
            e.stopPropagation();
          }}
          className="hover:opacity-70 duration-100"
        >
          <i
            className="bi-file-earmark-text text-md leading-none"
            title={t("readable")}
          ></i>
        </Link>
      )}
    </div>
  );
}
