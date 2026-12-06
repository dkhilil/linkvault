import { LinkIncludingShortenedCollectionAndTags } from "@linkwarden/types/global";
import isValidUrl from "@linkwarden/lib/isValidUrl";
import React, { useState } from "react";
import Icon from "@/components/Icon";
import { IconWeight } from "@phosphor-icons/react";
import clsx from "clsx";
import oklchVariableToHex from "@/lib/client/oklchVariableToHex";

function LinkIcon({
  link,
  className,
  hideBackground,
  onClick,
}: {
  link: LinkIncludingShortenedCollectionAndTags;
  className?: string;
  hideBackground?: boolean;
  onClick?: Function;
}) {
  let iconClasses: string = clsx(
    "rounded flex item-center justify-center select-none z-10 w-12 h-12",
    !hideBackground &&
      "rounded-md shadow backdrop-blur-xl bg-white/30 dark:bg-black/30 bg-opacity-50 p-1",
    className
  );

  const url =
    isValidUrl(link.url || "") && link.url ? new URL(link.url) : undefined;

  const faviconSrc = url
    ? `/api/v1/getFavicon?url=${encodeURIComponent(url.origin)}`
    : undefined;

  const [loadedFavicon, setLoadedFavicon] = useState<string>();
  const faviconLoaded =
    faviconSrc !== undefined && loadedFavicon === faviconSrc;

  return (
    <div onClick={() => onClick && onClick()}>
      {link.icon ? (
        <div className={iconClasses}>
          <Icon
            icon={link.icon}
            size={30}
            weight={(link.iconWeight || "regular") as IconWeight}
            color={link.color || oklchVariableToHex("--p")}
            className="m-auto"
          />
        </div>
      ) : link.type === "url" && faviconSrc ? (
        <>
          <img
            ref={(node) => {
              if (node?.complete && node.naturalWidth > 0) {
                setLoadedFavicon(faviconSrc);
              }
            }}
            src={faviconSrc}
            width={64}
            height={64}
            alt=""
            loading="lazy"
            className={clsx(
              iconClasses,
              faviconLoaded ? "" : "absolute opacity-0"
            )}
            draggable="false"
            onLoad={(e) => {
              // Only an image with pixels counts: a site without a favicon
              // gets an empty 204, and a card remounted by a reorder must not
              // hide its placeholder.
              if (e.currentTarget.naturalWidth > 0)
                setLoadedFavicon(faviconSrc);
            }}
          />
          {!faviconLoaded && (
            <LinkPlaceholderIcon
              iconClasses={iconClasses}
              icon="bi-link-45deg"
            />
          )}
        </>
      ) : link.type === "pdf" ? (
        <LinkPlaceholderIcon
          iconClasses={iconClasses}
          icon="bi-file-earmark-pdf"
        />
      ) : link.type === "image" ? (
        <LinkPlaceholderIcon
          iconClasses={iconClasses}
          icon="bi-file-earmark-image"
        />
      ) : // : link.type === "monolith" ? (
      //   <LinkPlaceholderIcon
      //     iconClasses={iconClasses + dimension}
      //     size={size}
      //     icon="bi-filetype-html"
      //   />
      // )
      undefined}
    </div>
  );
}

const LinkPlaceholderIcon = ({
  iconClasses,
  icon,
}: {
  iconClasses: string;
  icon: string;
}) => {
  return (
    <div
      className={clsx(
        iconClasses,
        "aspect-square text-4xl text-[oklch(var(--p))]"
      )}
    >
      <i className={`${icon} m-auto`}></i>
    </div>
  );
};

export default React.memo(LinkIcon);
