import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "@/i18n";
import { ApiError, api, uploadFile, type MessagePart, type SentPart } from "./api";

// Files and links a person attaches to the message they write. A file uploads as soon as it is
// attached, so the message goes the moment it is sent; the core checks the file again and has the
// last word, the checks here only spare a useless upload.

export type AttachedKind = "image" | "text" | "pdf" | "file" | "link";

export type Attached = {
  key: string;
  kind: AttachedKind;
  name: string;
  size: number;
  status: "uploading" | "ready" | "error";
  progress: number;
  error?: string;
  // a local picture of an image while it uploads and after
  preview?: string;
  id?: string;
  mediaType?: string;
  url?: string;
  file?: File;
  // a long text pasted into the message, kept to put it back as text
  pasted?: string;
};

const MAX_IMAGE = 5 << 20;
const MAX_FILE = 10 << 20;
export const MAX_FILES = 10;
// A pasted text from this many characters stands beside the message, not in it.
export const PASTE_FROM = 8_000;
// The core keeps no longer text in a message.
export const SAID_MOST = 32_000;
const IMAGES = new Set(["image/png", "image/jpeg", "image/gif", "image/webp"]);
const REFUSED = /^(video|audio)\/|zip|rar|7z|tar|gzip|x-msdownload|x-executable|octet-stream$/;

function guessKind(f: File): AttachedKind {
  if (IMAGES.has(f.type)) return "image";
  if (f.type === "application/pdf" || /\.pdf$/i.test(f.name)) return "pdf";
  return "text";
}

// refusal says why a file is not worth uploading, or nothing.
function refusal(f: File): string | undefined {
  const m = t().attach;
  if (/\.(heic|heif)$/i.test(f.name) || /heic|heif/.test(f.type)) return m.heic(f.name);
  if (f.type.startsWith("image/") && !IMAGES.has(f.type)) return m.unsupported(f.name);
  if (f.type && REFUSED.test(f.type) && !/\.(txt|log|md|csv|json|ya?ml)$/i.test(f.name)) return m.unsupported(f.name);
  if (IMAGES.has(f.type) && f.size > MAX_IMAGE) return m.imageTooLarge(f.name);
  if (f.size > MAX_FILE) return m.tooLarge(f.name);
}

// errorText turns an error of the core into words for a person.
export function errorText(e: unknown, name: string): string {
  const m = t().attach;
  if (e instanceof ApiError) {
    switch (e.code) {
      case "too_large":
        return Number(e.body.limit) <= MAX_IMAGE ? m.imageTooLarge(name) : m.tooLarge(name);
      case "unsupported_type":
        return /HEIC/.test(e.message) ? m.heic(name) : m.unsupported(name);
      case "unreadable":
        return m.unreadable(name);
      case "quota":
        return m.quota;
      case "network":
        return m.network;
    }
    return e.message;
  }
  return String(e);
}

const hostOf = (u: string) => {
  try {
    return new URL(u).host.replace(/^www\./, "");
  } catch {
    return u;
  }
};

// isLink says whether a pasted text is one http(s) address and nothing else.
export function isLink(text: string): boolean {
  const s = text.trim();
  if (!/^https?:\/\/\S+$/i.test(s)) return false;
  try {
    return !!new URL(s).host;
  } catch {
    return false;
  }
}

// Without a room there is nowhere to send a file yet: it waits in the browser and goes with the first
// message (startThread).
export function useAttachments(objectId: string, roomId: string) {
  const [items, setItems] = useState<Attached[]>([]);
  const [notice, setNotice] = useState("");
  const live = useRef(new Map<string, AbortController>());
  const itemsRef = useRef(items);
  itemsRef.current = items;

  const patch = useCallback(
    (key: string, p: Partial<Attached>) => setItems((xs) => xs.map((x) => (x.key === key ? { ...x, ...p } : x))),
    [],
  );

  const start = useCallback(
    (key: string, file: File, pasted = false) => {
      if (!roomId) return patch(key, { status: "ready", progress: 1 });
      const ctl = new AbortController();
      live.current.set(key, ctl);
      patch(key, { status: "uploading", progress: 0, error: undefined });
      uploadFile(objectId, roomId, file, (progress) => patch(key, { progress }), ctl.signal, pasted)
        .then((f) => patch(key, { status: "ready", progress: 1, id: f.id, kind: f.kind, mediaType: f.media_type, name: pasted ? file.name : f.name }))
        .catch((e: unknown) => {
          if (e instanceof DOMException && e.name === "AbortError") return;
          patch(key, { status: "error", error: errorText(e, file.name) });
        })
        .finally(() => live.current.delete(key));
    },
    [objectId, roomId, patch],
  );

  const addFiles = useCallback(
    (files: File[]) => {
      const room = MAX_FILES - itemsRef.current.filter((x) => x.kind !== "link").length;
      const problems: string[] = [];
      const take: Attached[] = [];
      for (const f of files) {
        const why = refusal(f);
        if (why) {
          problems.push(why);
          continue;
        }
        if (take.length >= room) {
          problems.push(t().attach.tooMany(MAX_FILES));
          break;
        }
        const kind = guessKind(f);
        take.push({
          key: crypto.randomUUID(),
          kind,
          name: f.name,
          size: f.size,
          status: "uploading",
          progress: 0,
          file: f,
          preview: kind === "image" ? URL.createObjectURL(f) : undefined,
        });
      }
      setNotice(problems.join(" "));
      if (!take.length) return;
      setItems((xs) => [...xs, ...take]);
      for (const a of take) start(a.key, a.file!);
    },
    [start],
  );

  // addText attaches a long pasted text; false when there is no place for it, and it goes into the box as any other.
  const addText = useCallback(
    (text: string): boolean => {
      const file = new File([text], t().attach.pasted, { type: "text/plain" });
      if (file.size > MAX_FILE) {
        setNotice(t().attach.pastedTooLarge);
        return true;
      }
      if (itemsRef.current.filter((x) => x.kind !== "link").length >= MAX_FILES) return false;
      const key = crypto.randomUUID();
      setNotice("");
      setItems((xs) => [...xs, { key, kind: "text", name: file.name, size: file.size, status: "uploading", progress: 0, file, pasted: text }]);
      start(key, file, true);
      return true;
    },
    [start],
  );

  const addLink = useCallback((url: string) => {
    const u = url.trim();
    setNotice("");
    setItems((xs) =>
      xs.some((x) => x.url === u)
        ? xs
        : [...xs, { key: crypto.randomUUID(), kind: "link", name: hostOf(u), size: 0, status: "ready", progress: 1, url: u }],
    );
  }, []);

  const remove = useCallback(
    (key: string) => {
      const a = itemsRef.current.find((x) => x.key === key);
      if (!a) return;
      live.current.get(key)?.abort();
      if (a.preview) URL.revokeObjectURL(a.preview);
      if (a.id) void api("DELETE", `/objects/${objectId}/files/${a.id}`).catch(() => undefined); // left over, it expires in a day
      setItems((xs) => xs.filter((x) => x.key !== key));
    },
    [objectId],
  );

  const retry = useCallback(
    (key: string) => {
      const a = itemsRef.current.find((x) => x.key === key);
      if (a?.file) start(key, a.file, a.pasted !== undefined);
    },
    [start],
  );

  // take hands the attachments over to a message being sent and empties the list; the thread shows
  // the core's copies from then on.
  const take = useCallback((): { sent: SentPart[]; shown: MessagePart[] } => {
    const ready = itemsRef.current.filter((x) => x.status === "ready");
    const sent: SentPart[] = ready.map((x) => (x.kind === "link" ? { type: "link", url: x.url! } : { type: "file", id: x.id! }));
    const shown: MessagePart[] = ready.map((x) =>
      x.kind === "link"
        ? { type: "link", url: x.url! }
        : { type: "file", id: x.id!, name: x.name, media_type: x.mediaType ?? "", size: x.size, ...(x.pasted !== undefined ? { pasted: true } : {}) },
    );
    for (const x of itemsRef.current) if (x.preview) URL.revokeObjectURL(x.preview);
    setItems([]);
    setNotice("");
    return { sent, shown };
  }, []);

  const clear = useCallback(() => {
    for (const x of itemsRef.current) if (x.preview) URL.revokeObjectURL(x.preview);
    setItems([]);
    setNotice("");
  }, []);

  // A room left with files still attached: uploads stop, the drafts expire on the core.
  useEffect(
    () => () => {
      for (const c of live.current.values()) c.abort();
      for (const a of itemsRef.current) if (a.preview) URL.revokeObjectURL(a.preview);
    },
    [],
  );

  const busy = items.some((x) => x.status === "uploading");
  const blocked = busy || items.some((x) => x.status === "error");
  const ready = items.some((x) => x.status === "ready");
  return { items, notice, setNotice, addFiles, addLink, addText, remove, retry, take, clear, busy, blocked, ready };
}
