-- Whether cookie banners are cleared and ads hidden before a user's pages
-- are preserved (upstream's 20261209233818_add_hide_cookie_banners_and_ads_to_user).

-- AlterTable
ALTER TABLE "User" ADD COLUMN     "hideCookieBannersAndAds" BOOLEAN NOT NULL DEFAULT true;
