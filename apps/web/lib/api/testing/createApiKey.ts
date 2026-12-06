import { prisma } from "@linkwarden/prisma";
import crypto from "crypto";
import { decode, encode } from "next-auth/jwt";

// For tests that need an API key. Users create theirs with POST
// /api/v1/tokens, which apps/server serves now; this mints the same kind of
// token and access token row, with the "never" expiry.
export default async function createApiKey(userId: number) {
  const expiryDate = new Date();
  expiryDate.setDate(expiryDate.getDate() + 73000);

  const token = await encode({
    // encode sets iat and exp itself; the JWT type still asks for them
    token: {
      id: userId,
      iat: Date.now() / 1000,
      exp: expiryDate.getTime() / 1000,
      jti: crypto.randomUUID(),
    },
    maxAge: 73050 * 86400,
    secret: process.env.NEXTAUTH_SECRET as string,
  });

  const tokenBody = await decode({
    token,
    secret: process.env.NEXTAUTH_SECRET as string,
  });

  await prisma.accessToken.create({
    data: {
      name: `key_${crypto.randomUUID()}`,
      userId,
      token: tokenBody?.jti as string,
      expires: expiryDate,
    },
  });

  return token;
}
