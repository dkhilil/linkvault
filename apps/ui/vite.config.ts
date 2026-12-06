import path from "node:path";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The Go server (`yarn server:dev`, port 3000) answers /api itself or passes
// it on to the Next.js API (`yarn web:dev`, port 3001).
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
  // Next.js serves the built app from its public folder in production.
  build: {
    outDir: path.join(import.meta.dirname, "../web/public"),
    emptyOutDir: true,
  },
});
