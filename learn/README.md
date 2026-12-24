# Lessons

The lessons of the **Learn** section of Charter. The web UI and the site read the same files.

- `lessons.json` lists the lessons in their order: the section (`work` is how to work with agents, `basics` is what is what), the colour of the cover, the film and where its chapters begin, in seconds. A lesson without `film` is shown as coming soon.
- `<lesson>/<language>.json` holds the words. English is the source: every other language has the same chapters, and a language without a file shows the English lesson.
- Films and pictures are not in the repository. The UI takes them from `CHARTER_LEARN_MEDIA`, by default `https://media.charterhq.io/learn`: `<lesson>/<version>/<language>.mp4`, `<language>-poster.webp` and `<language>-<chapter>.webp`. A film that changes gets the next `version`, so an older Charter keeps the film its text is about.

To add a language: put `<language>.json` next to the others, upload the films in it and add the language to `film.languages`. A film without the language is shown in English.
