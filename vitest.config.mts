import path from "path";
import { defineConfig } from "vitest/config";

const web = path.resolve(process.cwd(), "apps/web");
const ui = path.resolve(process.cwd(), "apps/ui");

export default defineConfig({
  plugins: [
    {
      // "@/" is apps/ui/src inside the web UI and apps/web everywhere else
      name: "app-alias",
      enforce: "pre",
      resolveId(source, importer, options) {
        if (!source.startsWith("@/")) return null;

        const base = importer?.startsWith(ui + path.sep)
          ? path.join(ui, "src")
          : web;

        return this.resolve(path.join(base, source.slice(2)), importer, {
          ...options,
          skipSelf: true,
        });
      },
    },
  ],
  test: {
    exclude: ["**/node_modules/**", "**/dist/**", "**/e2e/**", "**/.next/**"],
  },
});
