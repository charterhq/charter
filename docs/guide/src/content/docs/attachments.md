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

A text over 32,000 characters does not stay in a message: the core keeps it as a file beside it, and the message has its beginning. The chat does the same with a pasted text from 8,000 characters. To send one yourself, add `pasted=1` to the upload. Such a file has `"pasted": true`, the model reads it as words of the person, and what looks like a key in it is hidden before it is stored when the agent asks people for keys.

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
| texts of the message | what the context window has left, at most 120,000 tokens. 90,000 when [`CHARTER_MODEL_WINDOWS`](/model-provider/) does not name the window |
| texts of earlier messages | what is left after them, at most 30,000 tokens, the newest first |
| images | 10, and 15 MB together |

A text that does not fit comes by its beginning and end, with a mark of what is left out. The model then gets the built-in tool `charter.read_attachment`: it searches the files people sent about the object and opens any place. Nothing has to be declared in the package.

- The tool gives nothing the person has not sent, and the files of other objects are not there.
- It is offered for 4 steps over `max_steps` and is not counted in `max_tool_calls`. Tools of the package get no more steps because of it.
- One attempt reads at most 60,000 tokens this way, together with [links](/conversation-tools/#read-links-people-send).
- An agent that asks people for keys does not see what looks like a key in a file.
- Of a PDF the first 300 pages are kept, and the text says so.

The input of the scenario only lists the files, with `attached` and, for a text that is not there whole, `truncated`. Their content goes beside the input (`StepRequest.Attachments`), so the journal keeps no file content. The Bifrost driver sends images as `image_url` data URLs.

If the model refuses the request with HTTP 400, 413, 415 or 422, the run fails at once and the model is not asked again.

## How files are stored and served

Files are kept in Postgres. A draft is deleted after a day, a sent file with its message.

A file goes out as plain text or an image, with `nosniff` and a sandbox CSP. Everything but an image is a download.
