import { NextApiRequest } from "next";
import { prisma } from "@linkwarden/prisma";
import getTokenFromRequest from "./getTokenFromRequest";
import isTokenRevoked from "./isTokenRevoked";

type Props = {
  req: NextApiRequest;
};

export default async function isAuthenticatedRequest({ req }: Props) {
  const token = await getTokenFromRequest(req);
  const userId = token?.id;

  if (!userId) {
    return null;
  }

  if (token.exp < Date.now() / 1000) {
    return null;
  }

  if (await isTokenRevoked(token)) {
    return null;
  }

  return prisma.user.findFirst({
    where: {
      id: userId,
    },
  });
}
