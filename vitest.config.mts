import path from "path";
import { defineConfig } from "vitest/config";

const web = path.resolve(process.cwd(), "apps/web");

export default defineConfig({
  resolve: {
    alias: [{ find: /^@\//, replacement: web + path.sep }],
  },
  test: {
    exclude: ["**/node_modules/**", "**/dist/**", "**/e2e/**", "**/.next/**"],
  },
});
