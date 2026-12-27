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

The form in the hero and at the end of the page (`src/components/Waitlist.astro`) sends the address to `functions/api/waitlist.ts`, a Cloudflare Pages Function. It keeps the list in a D1 base and sends a letter with a link through Resend; an address counts after the person opens the link. On a preview the form says that it did not work and points to Discord.

Under the form there is the Telegram bot `@charter_ai`: Telegram sends its messages to `functions/api/telegram.ts`, and the function answers and keeps the chat in the same base.

`wrangler.toml` binds the base `charter-waitlist` in production; previews have none. What is not in git:

- The table, after a change of `db/waitlist.sql`: `npx wrangler d1 execute charter-waitlist --remote --file db/waitlist.sql`.
- The secrets of the Pages project, `npx wrangler pages secret put <NAME> --project-name charter`: `RESEND_API_KEY`, a key that may only send, and `TELEGRAM_WEBHOOK_SECRET`, any random string, and `TURNSTILE_SECRET` of the Turnstile widget `charterhq.io-waitlist` (its public key is in `src/content/copy.ts`). A new value reaches the next deployment only.
- The webhook of the bot, with the same secret, after the function is published:

  ```sh
  curl "https://api.telegram.org/bot$TELEGRAM_API_TOKEN/setWebhook" \
    -d url=https://charterhq.io/api/telegram -d "secret_token=$TELEGRAM_WEBHOOK_SECRET" \
    -d 'allowed_updates=["message","my_chat_member"]'
  ```

Against floods the function lets through only those who pass Turnstile, ten sign-ups a day from one network, a letter an hour to one address and 90 letters a day in all (`LETTERS_A_DAY`, raise it with the plan of Resend).

The people who confirmed, for the letter about the launch:

```sh
npx wrangler d1 execute charter-waitlist --remote --command "SELECT email, answer FROM waitlist WHERE confirmed_at IS NOT NULL"
npx wrangler d1 execute charter-waitlist --remote --command "SELECT chat_id, answer FROM telegram"
```

The message about the launch goes out by `scripts/waitlist-send.mjs`; its words and the link are in `src/content/launch.ts`. It needs `RESEND_API_TOKEN` and `TELEGRAM_API_TOKEN` in the environment and a login of wrangler:

```sh
node scripts/waitlist-send.mjs                       # counts the people, sends nothing
node scripts/waitlist-send.mjs --test                # to WAITLIST_TEST_EMAIL and WAITLIST_TEST_CHAT only
node scripts/waitlist-send.mjs --send 120 --journal ~/launch.jsonl   # to all 120 people of the count
```

The journal remembers who has got the message. After a stop, for example at the daily quota of Resend, run the same command with the same journal: it goes on from there.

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
node site/scripts/demo/readme.mjs                          # .github/readme/*.webp, the pictures of the README
site/scripts/demo/map.sh                                   # one more agent, with three scenarios at work
node site/scripts/demo/readme.mjs map                      # its map, right after: a run that stands still counts as hung
node site/scripts/demo/readme.mjs cubes                    # places the cubes of the README anew, without the demo
```

Then set `VERSION` in `src/content/shots.ts` to the release on the screenshots, or browsers show the old ones for a week.

`CHARTER_IMAGE` picks another agentd image, `CHARTER_PG_CONTAINER` another Postgres container. Stop the demo with `docker rm -f charter-demo charter-demo-tools`.

## Licences

Astro and Lenis are MIT. GSAP is free under the GreenSock standard licence (not an OSI licence); it is a dependency of this site only and is not part of the Charter images.
