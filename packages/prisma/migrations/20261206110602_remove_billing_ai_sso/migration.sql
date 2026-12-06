/*
  Warnings:

  - You are about to drop the column `aiTagged` on the `Link` table. All the data in the column will be lost.
  - You are about to drop the column `aiGenerated` on the `Tag` table. All the data in the column will be lost.
  - You are about to drop the column `aiTag` on the `Tag` table. All the data in the column will be lost.
  - You are about to drop the column `acceptPromotionalEmails` on the `User` table. All the data in the column will be lost.
  - You are about to drop the column `aiPredefinedTags` on the `User` table. All the data in the column will be lost.
  - You are about to drop the column `aiTagExistingLinks` on the `User` table. All the data in the column will be lost.
  - You are about to drop the column `aiTaggingMethod` on the `User` table. All the data in the column will be lost.
  - You are about to drop the column `dismissedAnnouncementId` on the `User` table. All the data in the column will be lost.
  - You are about to drop the column `parentSubscriptionId` on the `User` table. All the data in the column will be lost.
  - You are about to drop the column `referredBy` on the `User` table. All the data in the column will be lost.
  - You are about to drop the column `trialEndEmailSent` on the `User` table. All the data in the column will be lost.
  - You are about to drop the `Account` table. If the table is not empty, all the data it contains will be lost.
  - You are about to drop the `Subscription` table. If the table is not empty, all the data it contains will be lost.

*/
-- DropForeignKey
ALTER TABLE "Account" DROP CONSTRAINT "Account_userId_fkey";

-- DropForeignKey
ALTER TABLE "Subscription" DROP CONSTRAINT "Subscription_userId_fkey";

-- DropForeignKey
ALTER TABLE "User" DROP CONSTRAINT "User_parentSubscriptionId_fkey";

-- AlterTable
ALTER TABLE "Link" DROP COLUMN "aiTagged";

-- AlterTable
ALTER TABLE "Tag" DROP COLUMN "aiGenerated",
DROP COLUMN "aiTag";

-- AlterTable
ALTER TABLE "User" DROP COLUMN "acceptPromotionalEmails",
DROP COLUMN "aiPredefinedTags",
DROP COLUMN "aiTagExistingLinks",
DROP COLUMN "aiTaggingMethod",
DROP COLUMN "dismissedAnnouncementId",
DROP COLUMN "parentSubscriptionId",
DROP COLUMN "referredBy",
DROP COLUMN "trialEndEmailSent";

-- DropTable
DROP TABLE "Account";

-- DropTable
DROP TABLE "Subscription";

-- DropEnum
DROP TYPE "AiTaggingMethod";

-- DropEnum
DROP TYPE "SubscriptionProvider";
