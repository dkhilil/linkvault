import { prisma } from "@linkwarden/prisma";

export async function countUnprocessedLinks() {
  return prisma.link.count({
    where: {
      lastPreserved: null,
      NOT: { url: null },
    },
  });
}
