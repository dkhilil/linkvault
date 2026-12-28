# Notice

LinkVault is a modified version of Linkwarden.

- Upstream: https://github.com/linkwarden/linkwarden
- Based on: Linkwarden v2.17.0, upstream commit `a244b74` (2026-12-04)
- Copyright of the original work: Daniel (daniel31x13) and the Linkwarden contributors
- License: GNU Affero General Public License v3.0 (see `LICENSE.md`), for both the original work and these modifications

## Modifications

Starting 2026-12-06, LinkVault modifies Linkwarden as follows:

- Renamed the product to LinkVault, with its own name, logo and icons. "Linkwarden" is a trademark of its owners and is used here only to describe the origin of this code.
- Removed the mobile app (`apps/mobile`) and browser extension (`apps/extension`) sources.
- Removed billing: Stripe checkout, billing portal and webhooks, App Store and Google Play purchases, trials, team seats and invitations, the onboarding survey and promotional-email opt-in.
- Removed AI tagging and every AI provider integration.
- Removed SSO and OAuth sign-in, including the mobile Google and Apple sign-in endpoints. Sign-in is username and password only.
- Removed the in-app announcement banner, which loaded release news from linkwarden.app.
- Added a database migration that drops the tables, columns and enums used only by the removed features.

## Third-party code

- `apps/server/internal/pageclean/autoconsent/`: DuckDuckGo's autoconsent 18.7.0 (its Playwright build and rules), Mozilla Public License 2.0, see the `LICENSE` file there.
