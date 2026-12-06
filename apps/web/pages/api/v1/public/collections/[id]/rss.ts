import type { NextApiRequest, NextApiResponse } from "next";
import { prisma } from "@linkwarden/prisma";
import RSS from "rss";

// Served at /public/collections/:id/rss through a rewrite in next.config.js, the
// address feed readers already use.
export default async function rss(req: NextApiRequest, res: NextApiResponse) {
  const id = Number(req.query.id);
  if (!Number.isInteger(id) || id <= 0) return res.status(404).end("Not Found");

  const data = await prisma.collection.findUnique({
    where: {
      id,
      isPublic: true,
    },
    include: {
      links: {
        orderBy: {
          id: "desc",
        },
        take: 20,
      },
    },
  });

  if (!data) return res.status(404).end("Not Found");

  const host = req.headers.host;
  const protocol = req.headers["x-forwarded-proto"] || "https";
  const siteUrl = `${protocol}://${host}/public/collections/${data.id}`;

  const feed = new RSS({
    title: data.name,
    description: data.description,
    site_url: siteUrl,
    feed_url: `${siteUrl}/rss`,
  });

  data.links.forEach((link) => {
    feed.item({
      title: link.name,
      description: link.description,
      url: link.url || "",
      date: link.createdAt,
    });
  });

  res.setHeader("Content-Type", "text/xml");
  return res.status(200).send(feed.xml({ indent: true }));
}
