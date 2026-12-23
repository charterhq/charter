---
title: Files in a conversation
description: Attach files and links to a message, and see what the model gets of them.
---

People attach files and links to a message in a conversation about an [object](/objects/). The model gets the files of the message and of its history.

## Send a file

Upload the file first, then name it in the message:

```sh
curl -H "Authorization: Bearer $CHARTER_TOKEN" --data-binary @app.log \
  "$CHARTER_URL/v1/objects/$OBJECT/conversations/$TALK/files?name=app.log"
```

The answer is 201 with `id`, `name`, `kind`, `media_type` and `size`. The `parts` of the message carry the file and links:

```json
{
  "message_id": "m1",
  "text": "Here is the log",
  "parts": [
    {"type": "file", "id": "<id>"},
    {"type": "link", "url": "https://wiki.example.com/page"}
  ]
}
```

A link is `http` or `https` only. Until a message carries it, a file is a draft that only its uploader sees and deletes.

## What may be attached

| What | Limit |
|---|---|
| PNG, JPEG, GIF, WebP | 5 MB |
| UTF-8 text, PDF | 10 MB |
| files in a message | 10 |
| drafts of a person | 20 |
| files of an object | 500 MB |

The core tells the type by the content.

| Refusal | Why |
|---|---|
| 413 `too_large` | the file is over the `limit` in the answer |
| 415 `unsupported_type` | the type is not in `allowed`. HEIC photos are not taken either |
| 422 `unreadable` | the PDF is broken or encrypted |
| 429 `quota` | too many drafts, or too much on the object |

:::note
A proxy in front of the core has to pass request bodies of 10 MB.
:::

## What the model gets

Images go to the model as images. Texts and the text layer of a PDF go as text. The files of the current message go first.

| In one model step | Limit |
|---|---|
| text of a file | 100,000 characters |
| text of all files | 200,000 characters |
| images | 10, and 15 MB together |

The input of the scenario only lists the files, with `attached` and, for a text that was cut, `truncated`. Their content goes beside the input (`StepRequest.Attachments`), so the journal keeps no file content. The Bifrost driver sends images as `image_url` data URLs.

If the model refuses the request with HTTP 400, 413, 415 or 422, the run fails at once and the model is not asked again.

## How files are stored and served

Files are kept in Postgres. A draft is deleted after a day, a sent file with its message.

A file goes out as plain text or an image, with `nosniff` and a sandbox CSP. Everything but an image is a download.
