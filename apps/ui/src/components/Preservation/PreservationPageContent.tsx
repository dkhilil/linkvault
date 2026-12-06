import React, { useRef } from "react";
import { useLocation, useParams, useSearchParams } from "react-router";
import { useGetLink } from "@linkwarden/router/links";
import { PreservationContent } from "./PreservationContent";
import PreservationNavbar from "./PreservationNavbar";

export default function PreservationPageContent() {
  const { id } = useParams();
  const { pathname } = useLocation();
  const [searchParams] = useSearchParams();

  const scrollRef = useRef<HTMLDivElement>(null);

  let isPublicRoute = pathname.startsWith("/public") ? true : undefined;

  // A missing format stays NaN, as it did when read from the query object.
  const format = Number(searchParams.get("format") ?? NaN);

  const { data: link } = useGetLink({
    id: Number(id),
    isPublicRoute,
    enabled: true,
  });

  return (
    <div>
      {link?.id && <PreservationNavbar link={link} format={format} />}
      <div
        className={`bg-base-200 overflow-y-auto w-screen h-[calc(100vh-3.1rem)] mt-[3.1rem]`}
        ref={scrollRef}
      >
        <PreservationContent link={link} format={format} />
      </div>
    </div>
  );
}
