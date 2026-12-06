import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { QueryClient } from "@tanstack/react-query";

const { useSession } = vi.hoisted(() => ({ useSession: vi.fn() }));

let queryClient: QueryClient;

vi.mock("./session", () => ({ useSession }));

// Outside of React the hooks hand back their options, so the mutation's
// callbacks can be run directly against a real query cache
vi.mock("@tanstack/react-query", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@tanstack/react-query")>()),
  useMutation: (options: unknown) => options,
  useQueryClient: () => queryClient,
}));

import { useUpdateUserPreference } from "./user";

type Mutation = {
  mutationFn: (preference: Record<string, unknown>) => Promise<unknown>;
  onSuccess: (data: Record<string, unknown>) => void;
  onMutate: (preference: Record<string, unknown>) => Promise<void>;
};

const respond = (status: number, response: unknown) =>
  vi.fn(async () => ({
    ok: status >= 200 && status < 300,
    status,
    json: async () => ({ response }),
  }));

const cachedUser = {
  id: 3,
  theme: "light",
  shareUsageAnalytics: true,
  hasPassword: true,
};

beforeEach(() => {
  queryClient = new QueryClient();
  queryClient.setQueryData(["user"], cachedUser);
  useSession.mockReset();
  useSession.mockReturnValue({ data: { user: { id: 3 } } });
});

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("useUpdateUserPreference", () => {
  it("saves for the signed in user on the same site, with the session cookie only", async () => {
    const fetch = respond(200, { id: 3, shareUsageAnalytics: false });
    vi.stubGlobal("fetch", fetch);

    const mutation = useUpdateUserPreference() as unknown as Mutation;
    await mutation.mutationFn({ shareUsageAnalytics: false });

    expect(fetch).toHaveBeenCalledWith("/api/v1/users/3/preference", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ shareUsageAnalytics: false }),
    });
  });

  it("applies the saved theme to the page", async () => {
    const setAttribute = vi.fn();
    vi.stubGlobal("document", {
      querySelector: (selector: string) =>
        selector === "html" ? { setAttribute } : null,
    });

    const mutation = useUpdateUserPreference() as unknown as Mutation;
    mutation.onSuccess({ id: 3, theme: "dark" });

    expect(setAttribute).toHaveBeenCalledWith("data-theme", "dark");
  });

  it("keeps what the response leaves out, like whether the user has a password", async () => {
    vi.stubGlobal("document", { querySelector: () => null });
    const mutation = useUpdateUserPreference() as unknown as Mutation;

    // The preference route's response has no hasPassword
    mutation.onSuccess({ id: 3, theme: "light", shareUsageAnalytics: false });

    expect(queryClient.getQueryData(["user"])).toEqual({
      ...cachedUser,
      shareUsageAnalytics: false,
    });
  });

  it("shows the new value right away, before the server answers", async () => {
    const mutation = useUpdateUserPreference() as unknown as Mutation;

    await mutation.onMutate({ shareUsageAnalytics: false });

    expect(queryClient.getQueryData(["user"])).toEqual({
      ...cachedUser,
      shareUsageAnalytics: false,
    });
  });

  it("fails with the server's message", async () => {
    vi.stubGlobal("fetch", respond(401, "Permission denied."));
    const mutation = useUpdateUserPreference() as unknown as Mutation;

    await expect(
      mutation.mutationFn({ shareUsageAnalytics: false })
    ).rejects.toThrow("Permission denied.");
  });
});
