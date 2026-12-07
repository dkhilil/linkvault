import path from "node:path";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The Go server (`yarn server:dev`, port 3000) answers the API.
const api = "http://localhost:3000";

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: { "@": path.join(import.meta.dirname, "src") },
  },
  server: {
    port: 5173,
    host: true,
    proxy: {
      "/api": api,
      "^/public/collections/\\d+/rss$": api,
    },
  },
  // The default build folder, apps/ui/dist, is what the Go server serves
  // (UI_DIR).
});
