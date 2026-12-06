import { NextApiRequest, NextApiResponse } from "next";
import { prisma } from "@linkwarden/prisma";
import { User } from "@linkwarden/prisma/client";
import verifyToken from "./verifyToken";

type Props = {
  req: NextApiRequest;
  res: NextApiResponse;
};

export default async function verifyUser({
  req,
  res,
}: Props): Promise<User | null> {
  const token = await verifyToken({ req });

  if (typeof token === "string") {
    res.status(401).json({ response: token });
    return null;
  }

  const userId = token?.id;

  const user = await prisma.user.findUnique({
    where: {
      id: userId,
    },
  });

  if (!user) {
    res.status(404).json({ response: "User not found." });
    return null;
  }

  if (!user.username) {
    res.status(401).json({
      response: "Username not found.",
    });
    return null;
  }

  if (
    !user.emailVerified &&
    process.env.NEXT_PUBLIC_EMAIL_PROVIDER === "true"
  ) {
    res.status(401).json({
      response:
        "Email not verified, please verify your email to continue using LinkVault.",
    });
    return null;
  }

  return user;
}
