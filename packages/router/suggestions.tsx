import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useSession } from "./session";

// Where to file links saved to Unorganized: the server suggests collections
// and existing tags (apps/server/internal/chat/suggest.go), and files a new
// link by itself when the suggestion is clear.

export type SuggestedCollection = {
  id: number;
  name: string;
  // With its parents, "Travel / Estonia".
  path: string;
};

export type SuggestedTag = {
  id: number;
  name: string;
  // Also on the nearest filed links; only set for a page about to be saved.
  sure?: boolean;
};

export type LinkSuggestion = {
  status: "suggested" | "filed" | "undone" | "applied";
  collections: SuggestedCollection[];
  tags: SuggestedTag[];
  // While the link is filed automatically: where it came from, and the tags
  // filing added.
  filedFrom: SuggestedCollection | null;
  addedTags: SuggestedTag[];
  updatedAt: string;
};

export type Suggestion = {
  collections: SuggestedCollection[];
  tags: SuggestedTag[];
  // The model and the nearest filed links agree on the first collection.
  clear: boolean;
};

export type PageSuggestion = Suggestion & {
  url: string;
  title: string;
  // The user's link with this address, if they saved it before.
  saved: { id: number; collection: SuggestedCollection } | null;
};

export type FiledLink = {
  id: number;
  name: string;
  url: string;
  collection: SuggestedCollection;
  filedAt: string;
};

const request = async <T,>(input: string, init?: RequestInit): Promise<T> => {
  const response = await fetch(input, init);
  const data = await response.json();
  if (!response.ok) throw new Error(data.response);
  return data.response as T;
};

const post = <T,>(input: string, body?: unknown) =>
  request<T>(input, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });

// With waiting, asks again every few seconds while the link has no
// suggestion yet (it's made once the page is preserved and indexed).
const useLinkSuggestion = (
  linkId: number | undefined,
  {
    enabled = true,
    waiting = false,
  }: { enabled?: boolean; waiting?: boolean } = {}
) => {
  const { status } = useSession();

  return useQuery({
    queryKey: ["linkSuggestion", linkId],
    queryFn: () =>
      request<LinkSuggestion | null>(`/api/v1/links/${linkId}/suggestion`),
    enabled: enabled && !!linkId && status === "authenticated",
    refetchInterval: (query) =>
      waiting && query.state.data === null ? 5000 : false,
  });
};

const useFiledLinks = ({ enabled = true }: { enabled?: boolean } = {}) => {
  const { status } = useSession();

  return useQuery({
    queryKey: ["filedLinks"],
    queryFn: () => request<FiledLink[]>("/api/v1/autofile/recent"),
    enabled: enabled && status === "authenticated",
  });
};

// A page about to be saved (shared to the web app): one request per page,
// kept while the share screen is open.
const usePageSuggestion = (
  page: { url: string; title: string; text: string },
  { enabled = true }: { enabled?: boolean } = {}
) => {
  const { status } = useSession();

  return useQuery({
    queryKey: ["pageSuggestion", page],
    queryFn: () => post<PageSuggestion>("/api/v1/autofile/suggest", page),
    enabled: enabled && status === "authenticated",
    staleTime: Infinity,
    retry: false,
  });
};

// The edit form's Suggest button: where a link in any collection could go,
// worked out when asked. Nothing is stored or moved.
const useSuggestForLink = () =>
  useMutation({
    mutationFn: (linkId: number) =>
      post<Suggestion>(`/api/v1/links/${linkId}/suggest`),
  });

// Moving a link changes what every list of links, collection count and tag
// count shows.
const useInvalidateMoved = () => {
  const queryClient = useQueryClient();
  return (linkId: number) => {
    for (const queryKey of [
      ["links"],
      ["link", linkId],
      ["linkSuggestion", linkId],
      ["filedLinks"],
      ["dashboardData"],
      ["collections"],
      ["tags"],
    ])
      queryClient.invalidateQueries({ queryKey });
  };
};

const useApplySuggestion = () => {
  const invalidate = useInvalidateMoved();

  return useMutation({
    mutationFn: ({
      linkId,
      collectionId,
      tagIds,
    }: {
      linkId: number;
      collectionId: number;
      tagIds: number[];
    }) =>
      post<{ collectionId: number }>(
        `/api/v1/links/${linkId}/suggestion/apply`,
        { collectionId, tagIds }
      ),
    onSettled: (_data, _error, { linkId }) => invalidate(linkId),
  });
};

const useUndoFiling = () => {
  const invalidate = useInvalidateMoved();

  return useMutation({
    mutationFn: (linkId: number) =>
      post<{ collectionId: number }>(`/api/v1/links/${linkId}/suggestion/undo`),
    onSettled: (_data, _error, linkId) => invalidate(linkId),
  });
};

export {
  useLinkSuggestion,
  useFiledLinks,
  usePageSuggestion,
  useSuggestForLink,
  useApplySuggestion,
  useUndoFiling,
};
