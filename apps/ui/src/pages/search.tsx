import { useLinks } from "@linkwarden/router/links";
import { ViewMode } from "@linkwarden/types/global";
import { useLocation, useSearchParams } from "react-router";
import React, { useEffect, useState } from "react";
import PageHeader from "@/components/PageHeader";
import LinkListOptions from "@/components/LinkListOptions";
import { useTranslation } from "react-i18next";
import Links from "@/components/LinkViews/Links";
import useLinkSort from "@/hooks/useLinkSort";

export default function Page() {
  const { t } = useTranslation();

  const location = useLocation();
  const [searchParams] = useSearchParams();
  const q = searchParams.get("q") ?? undefined;

  const [viewMode, setViewMode] = useState<ViewMode>(
    (localStorage.getItem("viewMode") as ViewMode) || ViewMode.Card
  );

  const [sortBy, setSortBy] = useLinkSort();

  const [editMode, setEditMode] = useState(false);

  useEffect(() => {
    if (editMode) return setEditMode(false);
  }, [location]);

  const { links, data } = useLinks({
    sort: sortBy,
    searchQueryString: q,
  });

  return (
    <div className="p-3 flex flex-col gap-5 w-full h-full">
      <LinkListOptions
        t={t}
        viewMode={viewMode}
        setViewMode={setViewMode}
        sortBy={sortBy}
        setSortBy={setSortBy}
        editMode={editMode}
        setEditMode={setEditMode}
        links={links}
      >
        <PageHeader
          icon={"bi-search"}
          title={t("search_results")}
          description={`${t("results_for")} "${q}"`}
        />
      </LinkListOptions>

      {!data.isLoading && links && !links[0] && <p>{t("nothing_found")}</p>}
      <Links
        editMode={editMode}
        links={links}
        layout={viewMode}
        useData={data}
      />
    </div>
  );
}
