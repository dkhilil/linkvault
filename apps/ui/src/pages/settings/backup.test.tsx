// @vitest-environment jsdom
import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  Mock,
  vi,
} from "vitest";
import { setTimeout as sleep } from "node:timers/promises";
import { act } from "react";
import { createRoot, Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter, Route, Routes, useLocation } from "react-router";
import toast, { Toaster } from "react-hot-toast";
import i18n from "i18next";
import { initReactI18next } from "react-i18next";
import en from "@/locales/en/common.json";
import type { BackupStatus } from "@linkwarden/router/backup";
import Page from "./backup";

declare global {
  // Tells React that updates are wrapped in act()
  var IS_REACT_ACT_ENVIRONMENT: boolean;
}
globalThis.IS_REACT_ACT_ENVIRONMENT = true;

type Reply = { status: number; response: unknown };

let backup: BackupStatus;
let config: Record<string, unknown>;
// Replies for the next POST /backup/run and DELETE /backup/google
let runReply: Reply;
let disconnectReply: Reply;
let fetchMock: Mock<typeof fetch>;

// jsdom has no matchMedia; react-hot-toast asks it about reduced motion
window.matchMedia = (query: string) =>
  ({
    matches: false,
    media: query,
    addEventListener() {},
    removeEventListener() {},
  }) as unknown as MediaQueryList;
let root: Root;
let container: HTMLDivElement;
let location: { pathname: string; search: string };

const json = ({ status, response }: Reply) =>
  new Response(JSON.stringify({ response }), {
    status,
    headers: { "Content-Type": "application/json" },
  });

const idle: BackupStatus = {
  connected: true,
  email: "me@example.com",
  running: false,
  lastRun: {
    startedAt: "2026-12-07T03:00:00.000Z",
    finishedAt: "2026-12-07T03:00:42.000Z",
    status: "success",
    error: null,
    filesUploaded: 12,
    bytesUploaded: 3 * 1024 * 1024,
    filesDeleted: 0,
    exportName: "linkvault-export-2026-12-07.json",
  },
  nextRunAt: "2026-12-08T03:00:00.000Z",
};

beforeAll(async () => {
  await i18n.use(initReactI18next).init({
    lng: "en",
    resources: { en: { common: en } },
    ns: ["common"],
    defaultNS: "common",
    interpolation: { escapeValue: false },
  });
});

beforeEach(() => {
  backup = structuredClone(idle);
  config = { GOOGLE_DRIVE_BACKUP: true };
  runReply = { status: 202, response: "Backup started." };
  disconnectReply = { status: 200, response: "Disconnected." };

  fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    const method = init?.method ?? "GET";

    if (url === "/api/v1/auth/session")
      return new Response(
        JSON.stringify({ user: { id: 1 }, expires: "2099-01-01" })
      );
    if (url === "/api/v1/config") return json({ status: 200, response: config });
    if (url === "/api/v1/backup" && method === "GET")
      return json({ status: 200, response: backup });
    if (url === "/api/v1/backup/run" && method === "POST") return json(runReply);
    if (url === "/api/v1/backup/google" && method === "DELETE")
      return json(disconnectReply);

    throw new Error(`unexpected fetch ${method} ${url}`);
  });
  vi.stubGlobal("fetch", fetchMock);

  container = document.createElement("div");
  document.body.appendChild(container);
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  document.body.innerHTML = "";
  act(() => toast.remove());
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

function LocationSpy() {
  location = useLocation();
  return null;
}

const render = async (url = "/settings/backup") => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });
  root = createRoot(container);
  await act(async () => {
    root.render(
      <QueryClientProvider client={queryClient}>
        <MemoryRouter initialEntries={[url]}>
          <Toaster />
          <LocationSpy />
          <Routes>
            <Route path="/settings/backup" element={<Page />} />
            <Route path="/settings/account" element={<p>account page</p>} />
          </Routes>
        </MemoryRouter>
      </QueryClientProvider>
    );
  });
};

// Lets pending fetches and re-renders settle until the check passes
const waitFor = async (check: () => unknown, timeout = 1000) => {
  const start = Date.now();
  for (;;) {
    try {
      const result = check();
      if (result !== false && result !== null && result !== undefined)
        return result;
      throw new Error("check returned nothing");
    } catch (error) {
      if (Date.now() - start > timeout) throw error;
    }
    await act(() => sleep(10));
  }
};

const byTestId = (id: string) =>
  document.querySelector<HTMLElement>(`[data-testid="${id}"]`);

const click = async (id: string) => {
  await act(async () => byTestId(id)!.click());
};

const backupFetches = () =>
  fetchMock.mock.calls.filter(
    ([url, init]) => url === "/api/v1/backup" && !init?.method
  ).length;

describe("backup settings page", () => {
  it("offers to connect when Google Drive isn't connected", async () => {
    backup = {
      connected: false,
      email: null,
      running: false,
      lastRun: null,
      nextRunAt: null,
    };
    await render();

    await waitFor(() => byTestId("backup-not-connected"));
    expect(byTestId("backup-connect")!.getAttribute("href")).toBe(
      "/api/v1/backup/google/connect"
    );
    expect(byTestId("backup-run-now")).toBeNull();
    expect(byTestId("backup-disconnect")).toBeNull();
    expect(byTestId("backup-last-run-error")).toBeNull();
  });

  it("shows why a revoked connection was dropped", async () => {
    backup = {
      connected: false,
      email: null,
      running: false,
      lastRun: {
        ...idle.lastRun!,
        status: "failed",
        error:
          "Google Drive access was revoked. Connect Google Drive again.",
      },
      nextRunAt: null,
    };
    await render();

    await waitFor(() => byTestId("backup-connect"));
    expect(byTestId("backup-last-run-error")!.textContent).toContain(
      "Google Drive access was revoked"
    );
  });

  it("shows the connected account and the last run when idle", async () => {
    await render();

    await waitFor(() => byTestId("backup-email"));
    expect(byTestId("backup-email")!.textContent).toBe("me@example.com");
    expect(
      byTestId("backup-status")!.querySelector("[data-status]")!.getAttribute(
        "data-status"
      )
    ).toBe("success");
    expect(byTestId("backup-last-run-time")!.textContent).toContain("2026");
    expect(byTestId("backup-last-run-files")!.textContent).toContain(
      "12 files, 3 MB"
    );
    expect(byTestId("backup-next-run")!.textContent).toContain("2026");
    expect(byTestId("backup-last-run-error")).toBeNull();
    expect(byTestId("backup-running")).toBeNull();
    expect((byTestId("backup-run-now") as HTMLButtonElement).disabled).toBe(
      false
    );
  });

  it("disables Back up now while running and polls until the run ends", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    backup = { ...structuredClone(idle), running: true };
    await render();

    await waitFor(() => byTestId("backup-running"));
    expect((byTestId("backup-run-now") as HTMLButtonElement).disabled).toBe(
      true
    );

    const before = backupFetches();
    backup = structuredClone(idle);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(2000);
    });

    await waitFor(() => byTestId("backup-running") === null);
    expect(backupFetches()).toBeGreaterThan(before);
    expect((byTestId("backup-run-now") as HTMLButtonElement).disabled).toBe(
      false
    );

    // Not running any more: no further polling
    const after = backupFetches();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(6000);
    });
    expect(backupFetches()).toBe(after);
  });

  it("shows the error of a failed run", async () => {
    backup.lastRun = {
      ...backup.lastRun!,
      status: "failed",
      error: "Google Drive quota exceeded.",
    };
    await render();

    await waitFor(() => byTestId("backup-last-run-error"));
    expect(byTestId("backup-last-run-error")!.textContent).toContain(
      "Google Drive quota exceeded."
    );
    expect(
      byTestId("backup-status")!.querySelector("[data-status]")!.getAttribute(
        "data-status"
      )
    ).toBe("failed");
  });

  it("starts a backup and shows it running", async () => {
    await render();
    await waitFor(() => byTestId("backup-run-now"));

    backup = { ...structuredClone(idle), running: true };
    await click("backup-run-now");

    await waitFor(() => document.body.textContent!.includes("Backup started!"));
    await waitFor(() => byTestId("backup-running"));
    expect(
      fetchMock.mock.calls.some(
        ([url, init]) => url === "/api/v1/backup/run" && init?.method === "POST"
      )
    ).toBe(true);
  });

  it("reports a backup that is already running (409)", async () => {
    await render();
    await waitFor(() => byTestId("backup-run-now"));

    runReply = { status: 409, response: "A backup is already running." };
    backup = { ...structuredClone(idle), running: true };
    await click("backup-run-now");

    await waitFor(() =>
      document.body.textContent!.includes("A backup is already running.")
    );
    // The refetch shows the run that is already going
    await waitFor(() => byTestId("backup-running"));
  });

  it("disconnects only after confirming", async () => {
    await render();
    await waitFor(() => byTestId("backup-disconnect"));

    await click("backup-disconnect");
    expect(byTestId("backup-disconnect-confirm")).not.toBeNull();
    expect(
      fetchMock.mock.calls.some(([, init]) => init?.method === "DELETE")
    ).toBe(false);

    backup = {
      connected: false,
      email: null,
      running: false,
      lastRun: idle.lastRun,
      nextRunAt: null,
    };
    await click("backup-disconnect-confirm");

    await waitFor(() =>
      document.body.textContent!.includes("Google Drive disconnected!")
    );
    await waitFor(() => byTestId("backup-connect"));
    expect(
      fetchMock.mock.calls.some(
        ([url, init]) =>
          url === "/api/v1/backup/google" && init?.method === "DELETE"
      )
    ).toBe(true);
    expect(byTestId("backup-disconnect-confirm")).toBeNull();
  });

  it("toasts ?connected=1 and clears it from the URL", async () => {
    await render("/settings/backup?connected=1&tab=x");

    await waitFor(() =>
      document.body.textContent!.includes("Google Drive connected!")
    );
    await waitFor(() => location.search === "?tab=x");
  });

  it("toasts ?error=<code> with its message and clears it", async () => {
    await render("/settings/backup?error=access_denied");

    await waitFor(() =>
      document.body.textContent!.includes(
        "Google Drive access was not granted."
      )
    );
    await waitFor(() => location.search === "");
  });

  it("toasts unknown error codes generically", async () => {
    await render("/settings/backup?error=weird_thing");

    await waitFor(() =>
      document.body.textContent!.includes(
        "Couldn't connect Google Drive (weird_thing)."
      )
    );
    await waitFor(() => location.search === "");
  });

  it("leaves for the account page when backups aren't configured", async () => {
    config = { GOOGLE_DRIVE_BACKUP: false };
    await render();

    await waitFor(() => location.pathname === "/settings/account");
    expect(
      fetchMock.mock.calls.some(([url]) => url === "/api/v1/backup")
    ).toBe(false);
  });
});
