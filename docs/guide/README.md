# Writing the guide

The guide at docs.charterhq.io is [Starlight](https://starlight.astro.build). Pages live in `src/content/docs/`, the sidebar in `astro.config.mjs`. Run it with `npm run dev` in this folder.

- Every page has a `title` and a one-sentence `description` in its frontmatter.
- Every page is also served as Markdown at `/<page>.md` (the **Copy page** button), for AI assistants. A new component used in a page gets a rule in `src/pages/[...slug].md.ts` that turns it into plain Markdown.
- Links between pages are site paths (`/packages/`); links to the code are full GitHub addresses.
- The guide is published from `main` by `.github/workflows/docs.yml`.
