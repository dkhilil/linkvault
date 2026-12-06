import { useState } from "react";
import LinkDetails from "@/components/LinkDetails";
import DangerousLinkWarningModal from "@/components/ModalContent/DangerousLinkWarningModal";
import { useGetLink } from "@linkwarden/router/links";
import { useLocation, useParams } from "react-router";

const Index = () => {
  const { id } = useParams();
  const location = useLocation();

  let isPublicRoute = location.pathname.startsWith("/public")
    ? true
    : undefined;

  const [scriptWarningUrl, setScriptWarningUrl] = useState<string | null>(null);

  const { data } = useGetLink({
    id: Number(id) as number,
    isPublicRoute,
    enabled: true,
  });

  return (
    <div className="flex h-screen">
      {JSON.stringify(isPublicRoute)}
      {data?.id ? (
        <LinkDetails
          activeLink={data}
          className="sm:max-w-xl sm:m-auto sm:p-5 w-full"
          standalone
          onOpenScriptLink={(url) => setScriptWarningUrl(url)}
        />
      ) : (
        <div className="max-w-xl p-5 m-auto w-full flex flex-col items-center gap-5">
          <div className="w-20 h-20 skeleton rounded-lg"></div>
          <div className="w-full h-10 skeleton rounded-lg"></div>
          <div className="w-full h-10 skeleton rounded-lg"></div>
          <div className="w-full h-10 skeleton rounded-lg"></div>
          <div className="w-full h-10 skeleton rounded-lg"></div>
        </div>
      )}
      {scriptWarningUrl && (
        <DangerousLinkWarningModal
          onClose={() => setScriptWarningUrl(null)}
          url={scriptWarningUrl}
        />
      )}
    </div>
  );
};

export default Index;
