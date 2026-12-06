import Sidebar from "@/components/Sidebar";
import { ReactNode, useState } from "react";
import DragNDrop from "@/components/DragNDrop";
import { LinkIncludingShortenedCollectionAndTags } from "@linkwarden/types/global";
import useSidebarCollapse from "@/hooks/useSidebarCollapse";
import { LinkReorderProvider } from "@/lib/client/linkReorder";

interface Props {
  children: ReactNode;
}

export default function MainLayout({ children }: Props) {
  const { sidebarIsCollapsed, toggleSidebar } = useSidebarCollapse();

  const [activeLink, setActiveLink] =
    useState<LinkIncludingShortenedCollectionAndTags | null>(null);

  return (
    <LinkReorderProvider>
      <DragNDrop activeLink={activeLink} setActiveLink={setActiveLink}>
        <div className="flex" data-testid="dashboard-wrapper">
          <Sidebar
            toggleSidebar={toggleSidebar}
            sidebarIsCollapsed={sidebarIsCollapsed}
          />

          <div
            className={`${
              sidebarIsCollapsed ? "" : "lg:w-[calc(100%-288px)]"
            } w-[calc(100%-56px)] sm:pb-0 pb-20 flex flex-col h-screen overflow-y-auto`}
          >
            {children}
          </div>
        </div>
      </DragNDrop>
    </LinkReorderProvider>
  );
}
