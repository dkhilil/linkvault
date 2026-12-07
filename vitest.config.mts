import path from "path";
import { defineConfig } from "vitest/config";

export default defineConfig({
  resolve: {
    // As in apps/ui/vite.config.ts; no other tested code uses "@/"
    alias: { "@": path.resolve(process.cwd(), "apps/ui/src") },
  },
  test: {
    exclude: ["**/node_modules/**", "**/dist/**", "**/e2e/**"],
  },
});
