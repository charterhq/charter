# charterhq.io

The landing page of Charter. Astro, one page, published to Cloudflare Pages by `.github/workflows/site.yml`: `main` goes to charterhq.io, a branch to its own preview address.

```sh
npm ci
npm run dev        # http://127.0.0.1:4321/
npm run build      # dist/
```

## Where things are

| What | Where |
|---|---|
| Colours, fonts, radii, motion | `../brand/DESIGN.md` → `../brand/tokens.css` (built by `prebuild` and `predev`) |
| Every word of the page | `src/content/copy.ts` |
| Sections | `src/components/` |
| Motion | `src/scripts/` – `main.ts` decides what starts when |
| Screenshots | `public/shots/` (WebP), `public/og.png` |

The agent cube is drawn by `src/scripts/cube-geometry.ts`, the same geometry as `web/src/components/agents/Cube.tsx` in the app; change them together.

## Check the page

```sh
npm run build && npx astro preview --host 127.0.0.1 --port 4321
node scripts/check.mjs http://127.0.0.1:4321/ /tmp/charter-check
```

`check.mjs` saves every section at 1440 and 390 wide, normal, with reduced motion and without JavaScript, and fails if a page error happens or the page has other than one `h1`. The budget of speed is in `../brand/DESIGN.md` (Performance budget); measure it with Lighthouse on the preview address of the branch.

## The waitlist

The form in the hero and at the end of the page (`src/components/Waitlist.astro`) sends the address to `functions/api/waitlist.ts`, a Cloudflare Pages Function. It keeps the list in a D1 base and sends a letter with a link through Resend; an address counts after the person opens the link. Until the function is set up, the form says that it did not work and points to Discord.

Set it up once:

1. Create the base and its table:

   ```sh
   npx wrangler d1 create charter-waitlist
   npx wrangler d1 execute charter-waitlist --remote --file db/waitlist.sql
   ```

2. Verify the domain of the sender in Resend.
3. In the settings of the Pages project `charter`, production environment, bind the base as `DB` and add the secret `RESEND_API_KEY` and the variable `WAITLIST_FROM`, for example `Charter <cloud@charterhq.io>`. Give previews their own base, or leave them without one.
4. Add a rate limiting rule for `/api/waitlist` in the zone, so one visitor cannot use up the letters of the day.
5. Publish the site again: bindings reach a new deployment only.

The people who confirmed, for the letter about the launch:

```sh
npx wrangler d1 execute charter-waitlist --remote --command "SELECT email, answer FROM waitlist WHERE confirmed_at IS NOT NULL"
```

Check the whole way on this machine, with a local base and a fake mail service (needs `sqlite3`):

```sh
npm run build && node scripts/waitlist-check.mjs /tmp/waitlist-check
```

## Update the screenshots

The screenshots come from a demo installation with made-up agents and two weeks of runs. It runs on its own database and port and touches no other Charter you run.

You need Docker, Go and Google Chrome (or `npx playwright install chromium`). From the repo root:

```sh
docker compose -f deploy/compose/dev.yml up -d postgres   # Postgres on :55432
docker build -t charter:demo .                             # agentd from this checkout
site/scripts/demo/seed.sh                                  # demo base and agentd on http://127.0.0.1:8096/ui/
(cd site && npm run build && npx astro preview --host 127.0.0.1 --port 4321 &)
node site/scripts/demo/shoot.mjs                           # public/shots/*.webp and public/og.png
```

`CHARTER_IMAGE` picks another agentd image, `CHARTER_PG_CONTAINER` another Postgres container. Stop the demo with `docker rm -f charter-demo`.

## Licences

Astro and Lenis are MIT. GSAP is free under the GreenSock standard licence (not an OSI licence); it is a dependency of this site only and is not part of the Charter images.
