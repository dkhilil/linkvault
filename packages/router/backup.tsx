import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useSession } from "./session";

export type BackupRun = {
  startedAt: string;
  finishedAt: string | null;
  status: "success" | "failed";
  error: string | null;
  filesUploaded: number;
  bytesUploaded: number;
  filesDeleted: number;
  exportName: string | null;
};

export type BackupStatus = {
  connected: boolean;
  email: string | null;
  running: boolean;
  lastRun: BackupRun | null;
  nextRunAt: string | null;
};

// How often the status is refetched while a backup is running
export const BACKUP_POLL_INTERVAL = 2000;

// The OAuth flow is a browser navigation (it needs the session cookie and
// ends with a redirect back to /settings/backup), not a fetch.
export const BACKUP_CONNECT_URL = "/api/v1/backup/google/connect";

const useBackupStatus = ({ enabled = true }: { enabled?: boolean } = {}) => {
  const { status } = useSession();

  return useQuery({
    queryKey: ["backup"],
    queryFn: async () => {
      const response = await fetch("/api/v1/backup");
      const data = await response.json();
      if (!response.ok) throw new Error(data.response);

      return data.response as BackupStatus;
    },
    enabled: enabled && status === "authenticated",
    refetchInterval: (query) =>
      query.state.data?.running ? BACKUP_POLL_INTERVAL : false,
  });
};

const useRunBackup = () => {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async () => {
      const response = await fetch("/api/v1/backup/run", { method: "POST" });
      const data = await response.json();
      if (!response.ok) throw new Error(data.response);

      return data.response as string;
    },
    onSuccess: () => {
      // Show the run at once; polling takes over until it finishes
      queryClient.setQueryData<BackupStatus>(["backup"], (old) =>
        old ? { ...old, running: true } : old
      );
    },
    onSettled: () => {
      // 409 means a run is already going: refetching shows it too
      queryClient.invalidateQueries({ queryKey: ["backup"] });
    },
  });
};

const useDisconnectBackup = () => {
  const queryClient = useQueryClient();

  return useMutation({
    mutationFn: async () => {
      const response = await fetch("/api/v1/backup/google", {
        method: "DELETE",
      });
      const data = await response.json();
      if (!response.ok) throw new Error(data.response);

      return data.response as string;
    },
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["backup"] });
    },
  });
};

export { useBackupStatus, useRunBackup, useDisconnectBackup };
