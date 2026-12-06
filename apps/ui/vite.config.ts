import path from "node:path";
import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";

// The Next.js API server: `yarn web:dev` runs it on 3001 next to this dev server.
const api = "http://localhost:3001";

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: { "@": path.join(import.meta.dirname, "src") },
  },
  server: {
    port: 3000,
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
