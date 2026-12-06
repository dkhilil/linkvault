/** @type {import('next').NextConfig} */
const path = require("path");
const { version } = require("./package.json");

// The web UI is a Vite single-page app (apps/ui) built into ./public. Next.js
// only serves the REST API under /api and hands every other path to the SPA.
const nextConfig = {
  reactStrictMode: true,
  devIndicators: false,
  transpilePackages: ["@linkwarden/prisma"],
  env: {
    version,
  },
  async rewrites() {
    return {
      beforeFiles: [
        {
          source: "/public/collections/:id/rss",
          destination: "/api/v1/public/collections/:id/rss",
        },
      ],
      fallback: [
        {
          source: "/:path((?!api/|assets/).*)",
          destination: "/index.html",
        },
      ],
    };
  },
  async headers() {
    return [
      {
        // Vite fingerprints everything it emits under /assets
        source: "/assets/:path*",
        headers: [
          {
            key: "Cache-Control",
            value: "public, max-age=31536000, immutable",
          },
        ],
      },
      {
        source: "/index.html",
        headers: [{ key: "Cache-Control", value: "no-cache" }],
      },
    ];
  },
  webpack(config, { dev, webpack }) {
    config.resolve.fallback = {
      ...config.resolve.fallback,
      fs: false,
    };

    // Next serves every file under pages/ as a route, including the tests kept
    // next to API routes, so production builds swap those for a 404 handler
    if (!dev)
      config.plugins.push(
        new webpack.NormalModuleReplacementPlugin(
          /[\\/]pages[\\/].+\.test\.[jt]sx?$/,
          path.join(__dirname, "lib/api/testFileStub.ts")
        )
      );

    return config;
  },
};

module.exports = nextConfig;
