import { prisma } from "@linkwarden/prisma";

const MAX_LINKS_PER_USER = Number(process.env.MAX_LINKS_PER_USER) || 30000;

export const hasPassedLimit = async (
  userId: number,
  numberOfImports: number
) => {
  const totalLinks = await prisma.link.count({
    where: {
      createdById: userId,
    },
  });

  return MAX_LINKS_PER_USER - (numberOfImports + totalLinks) < 0;
};
