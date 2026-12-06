import { prisma } from "@linkwarden/prisma";

export const COLLECTION_ORDER_STEP = 65536;

/**
 * The order a link needs to sit at the top of its collection, which is where a newly
 * created link belongs: the list reads highest order first, so the newest link is the
 * highest. Returns COLLECTION_ORDER_STEP for an empty collection, matching the first
 * rank the seed hands out.
 */
export async function nextCollectionOrder(collectionId: number) {
  const topmost = await prisma.link.findFirst({
    where: { collectionId },
    orderBy: { collectionOrder: "desc" },
    select: { collectionOrder: true },
  });

  return (topmost?.collectionOrder ?? 0) + COLLECTION_ORDER_STEP;
}
