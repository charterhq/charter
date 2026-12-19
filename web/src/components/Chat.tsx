import {
  AssistantRuntimeProvider,
  AuiIf,
  ComposerPrimitive,
  MessagePrimitive,
  ThreadPrimitive,
  WebSpeechDictationAdapter,
  useAui,
  useAuiState,
  useExternalStoreRuntime,
  type ThreadMessageLike,
} from "@assistant-ui/react";
import { ArrowRight, ChevronDown, Mic, NotebookPen, Plus, Square, Wrench } from "lucide-react";
import { useEffect, useId, useMemo, useState } from "react";
import { DropdownMenu } from "./arc/dropdown-menu/dropdown-menu";
import { AiComposer } from "./blocks/AiComposer";
import { AttachmentChip, ImageTile } from "./blocks/Attachment";
import { DropZone } from "./blocks/DropZone";
import { Dialog, DialogContent } from "./arc/dialog/dialog";
import { Collapse } from "./blocks/Collapse";
import { Shimmer } from "./blocks/Shimmer";
import { ToolCall, ToolCallGroup } from "./blocks/ToolCall";
import type { StepStatus } from "./blocks/status";
import { Boat } from "./Mascot";
import { locale, useT, type Messages } from "@/i18n";
import { fileUrl, type Message, type MessagePart } from "@/lib/api";
import { useAttachments } from "@/lib/attachments";
import { fieldOf, focusField, label, openRoom, prefetchRooms, rate, say, selectRoom, useDraft, type Room, type RoomRun } from "@/lib/store";
import { Feedback } from "@/components/blocks/Feedback";
import { cn } from "@/lib/utils";

export function Chat() {
  const t = useT();
  const d = useDraft();
  const room = d.rooms.find((r) => r.id === d.room);

  return (
    <section className="flex min-h-0 flex-1 flex-col rounded-xl border bg-card shadow-panel">
      <div className="flex h-11 shrink-0 items-center gap-2 border-b px-3">
        <RoomSwitcher rooms={d.rooms} current={d.room} live={d.live} />
        <button
          onClick={() => void openRoom()}
          title={t.chat.newRoomHint}
          className="ml-auto flex shrink-0 items-center gap-1 rounded-md px-2 py-1 text-[13px] text-muted-foreground hover:bg-surface hover:text-foreground"
        >
          <Plus size={14} />
          {t.chat.newRoom}
        </button>
      </div>
      {room && <RoomThread key={room.id} room={room} />}
    </section>
  );
}

// Rooms keep the chat short; the brief carries what was decided, so switching loses nothing.
function RoomSwitcher({ rooms, current, live }: { rooms: Room[]; current: string; live: boolean }) {
  const t = useT();
  const room = rooms.find((r) => r.id === current);
  return (
    <DropdownMenu
      label={t.chat.rooms}
      align="start"
      width="18rem"
      header={<span className="text-[12px] text-faint">{t.chat.rooms}</span>}
      items={rooms.map((r) => ({
        key: r.id,
        label: roomTitle(t, r, rooms),
        hint: r.loaded ? r.messages.length : undefined,
        checked: r.id === current,
        onSelect: () => void selectRoom(r.id),
      }))}
      trigger={
        <button
          type="button"
          onPointerEnter={prefetchRooms}
          onFocus={prefetchRooms}
          className="flex max-w-full min-w-0 items-center gap-2 rounded-md px-2 py-1 text-[13px] font-medium text-muted-foreground hover:bg-surface hover:text-foreground data-[state=open]:bg-surface data-[state=open]:text-foreground"
        >
          <span
            title={live ? t.chat.live : t.chat.offline}
            className={cn(
              "size-[7px] shrink-0 rounded-full",
              live ? "bg-success shadow-[0_0_0_3px_color-mix(in_oklab,var(--success)_20%,transparent)]" : "bg-border-strong",
            )}
          />
          <span className="min-w-0 truncate">{roomTitle(t, room, rooms)}</span>
          <ChevronDown size={13} className="shrink-0" />
        </button>
      }
    />
  );
}

function roomTitle(t: Messages, room: Room | undefined, rooms: Room[]) {
  if (!room) return t.chat.room;
  return room.title || t.chat.roomN(rooms.length - rooms.indexOf(room));
}

// The record of brief writes a tool-call name of its own, so it renders like any other call.
const BRIEF_WRITE = "brief.write";

// An answer without parts, as the core sends it today: its text and the fields it wrote.
function partsOf(m: Message): MessagePart[] {
  if (m.parts?.length) return m.parts;
  if (m.status === "running") return [];
  return [
    { type: "text", text: m.text },
    ...m.fields.map((f): MessagePart => ({ type: "tool-call", id: `${m.message_id ?? m.seq}:${f}`, tool: BRIEF_WRITE, state: "output-available", input: { field: f }, output: {} })),
  ];
}

type Content = Exclude<ThreadMessageLike["content"], string>[number];

function toContent(p: MessagePart): Content {
  switch (p.type) {
    case "text":
    case "reasoning":
      return { type: p.type, text: p.text };
    case "tool-call": {
      const failed = p.state === "output-error" || p.state === "output-denied";
      const done = failed || p.state === "output-available";
      return { type: "tool-call", toolCallId: p.id, toolName: p.tool, args: (p.input ?? {}) as never, result: done ? (failed ? (p.error ?? p.state) : (p.output ?? {})) : undefined, isError: failed || undefined };
    }
    case "source":
      return { type: "source", sourceType: "url", id: p.id, url: p.url, title: p.title };
    case "data":
      return { type: "data", name: p.name, data: p.data };
    case "file":
    case "link":
      return { type: "text", text: "" }; // a person's attachments, drawn by SentAttachments
  }
}

function convert(m: Message): ThreadMessageLike {
  if (m.role !== "agent")
    return {
      role: "user",
      content: [{ type: "text", text: m.text }],
      id: m.message_id || `seq-${m.seq}`,
      createdAt: new Date(m.at),
      metadata: { custom: { parts: m.parts ?? [] } },
    };
  return {
    role: "assistant",
    content: partsOf(m).map(toContent),
    id: m.message_id || `seq-${m.seq}`,
    createdAt: new Date(m.at),
    status: m.status === "running" ? { type: "running" } : m.status === "failed" ? { type: "incomplete", reason: "error" } : { type: "complete", reason: "stop" },
    metadata: { custom: { seq: m.seq, rated: Boolean(m.run_id) && m.status !== "running", rating: m.rating } },
  };
}

// The thread shows the room's messages from the core; a sent message goes to the core and its
// answer comes back through the object's event stream.
function RoomThread({ room }: { room: Room }) {
  // Dictation listens in the language of the interface.
  const lang = locale();
  const dictation = useMemo(
    () => (WebSpeechDictationAdapter.isSupported() ? new WebSpeechDictationAdapter({ language: lang, interimResults: true }) : undefined),
    [lang],
  );
  const d = useDraft();
  const t = useT();
  const att = useAttachments(d.id, room.id);
  // a room opens with its messages already read: they are there at once, only new answers fade in
  const [seen] = useState(() => new Set(room.messages.map((m) => m.message_id || `seq-${m.seq}`)));
  const runtime = useExternalStoreRuntime<Message>({
    messages: room.messages,
    isRunning: room.running,
    isLoading: !room.loaded,
    convertMessage: convert,
    onNew: async (msg) => {
      const text = msg.content.map((p) => (p.type === "text" ? p.text : "")).join(" ").trim();
      if (text) await say(room.id, text);
    },
    adapters: { dictation },
  });

  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <DropZone
        onFiles={att.addFiles}
        onFolder={() => att.setNotice(t.attach.folder)}
        label={t.attach.drop}
        hint={t.attach.dropHint}
        className="flex min-h-0 flex-1 flex-col rounded-b-xl"
      >
        <ThreadPrimitive.Root className="flex min-h-0 flex-1 flex-col">
          <ThreadPrimitive.Viewport className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-4">
            <ThreadPrimitive.Messages>
              {({ message }) =>
                // An answer the run closed without saying anything: the failure note stands for it.
                message.role !== "user" && message.status?.type !== "running" && message.content.every((p) => p.type === "text" && !p.text) ? null : message.role === "user" ? (
                  <MessagePrimitive.Root className="flex min-w-0 max-w-[85%] flex-col items-end gap-1.5 self-end">
                    <SentAttachments objectId={d.id} />
                    {message.content.some((p) => p.type === "text" && p.text) && (
                      <div className="max-w-full rounded-xl rounded-br-sm border bg-surface px-3 py-2 text-[15px] [overflow-wrap:anywhere] whitespace-pre-wrap">
                        <MessagePrimitive.Parts />
                      </div>
                    )}
                  </MessagePrimitive.Root>
                ) : (
                  <MessagePrimitive.Root className={seen.has(message.id) ? undefined : "animate-[fade-in_.2s_ease-out]"}>
                    <Bot>
                      <AnswerParts run={room.run} />
                      <AnswerRating roomId={room.id} />
                    </Bot>
                  </MessagePrimitive.Root>
                )
              }
            </ThreadPrimitive.Messages>
          </ThreadPrimitive.Viewport>
          <Composer roomId={room.id} running={room.running} att={att} />
        </ThreadPrimitive.Root>
      </DropZone>
    </AssistantRuntimeProvider>
  );
}

// The parts of an answer, each drawn by its block: text, reasoning folded under "Thinking", the calls
// of tools in a group, brief writes in theirs. While the runtime waits for an answer that has no parts
// yet, the indicator slot says Thinking. Nothing is drawn that the core did not report.
const groupBy = (part: { type: string; toolName?: string }) =>
  part.type === "reasoning" ? (["group-reasoning"] as const) : part.type === "tool-call" ? ([part.toolName === BRIEF_WRITE ? "group-brief" : "group-tool"] as const) : null;

function AnswerParts({ run }: { run?: RoomRun }) {
  const t = useT();
  const d = useDraft();
  // Failed calls by index, for the group header: the runtime's own tally does not count isError.
  const parts = useAuiState((s) => s.message.parts);
  const failed = (indices: readonly number[]) => indices.filter((i) => (parts[i] as { isError?: boolean } | undefined)?.isError).length;
  return (
    <MessagePrimitive.GroupedParts groupBy={groupBy} indicator="empty">
      {({ part, children }) => {
        switch (part.type) {
          case "indicator":
            return <Thinking run={run} />;
          case "text":
            return part.text ? <div className="text-[15px] [overflow-wrap:anywhere] whitespace-pre-wrap">{part.text}</div> : <></>;
          case "group-reasoning":
            return <Thought running={part.status.type === "running"}>{children}</Thought>;
          case "reasoning":
            return <div className="whitespace-pre-wrap">{part.text}</div>;
          case "group-brief":
            return (
              <div className="mt-2">
                <ToolCallGroup title={t.blocks.wroteBrief(part.indices.length)} icons={[<NotebookPen key="brief" size={11} />]}>
                  {children}
                </ToolCallGroup>
              </div>
            );
          case "group-tool":
            return (
              <div className="mt-2">
                <ToolCallGroup title={t.blocks.usedTools(part.indices.length)} failed={failed(part.indices)} icons={[<Wrench key="tool" size={11} />]}>
                  {children}
                </ToolCallGroup>
              </div>
            );
          case "tool-call": {
            if (part.toolName === BRIEF_WRITE) {
              const f = fieldOf(String((part.args as { field?: string }).field ?? ""));
              return <ToolCall icon={<ArrowRight size={13} />} title={label(d, f)} status="done" onOpen={() => focusField(f)} openLabel={t.blocks.openField(label(d, f))} />;
            }
            return <ToolPart part={part} />;
          }
          default:
            return <></>;
        }
      }}
    </MessagePrimitive.GroupedParts>
  );
}

// A call of a tool as the core reports it: the name, what it got and what came back, all of it.
function ToolPart({ part }: { part: { toolName: string; args: unknown; result?: unknown; isError?: boolean; status: { type: string } } }) {
  const status: StepStatus = part.isError ? "error" : part.result !== undefined ? "done" : part.status.type === "requires-action" ? "waiting" : "running";
  const show = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v, null, 2));
  const args = (part.args ?? {}) as Record<string, unknown>;
  return (
    <ToolCall
      icon={<Wrench size={13} />}
      title={part.toolName}
      status={status}
      message={part.isError ? show(part.result) : undefined}
      input={Object.fromEntries(Object.entries(args).map(([k, v]) => [k, show(v)]))}
      inputText={show(args)}
      output={!part.isError && part.result !== undefined ? <pre className="whitespace-pre-wrap [overflow-wrap:anywhere]">{show(part.result)}</pre> : undefined}
      outputText={part.result !== undefined ? show(part.result) : undefined}
    />
  );
}

// The model's reasoning, folded like in other chats: "Thinking" with a light while it goes, then a
// line that opens to the thoughts.
function Thought({ running, children }: { running: boolean; children: React.ReactNode }) {
  const t = useT();
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <div className="mb-2">
      <button type="button" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)} className="flex items-center gap-1 text-[13px] text-muted-foreground transition-colors hover:text-foreground">
        <Shimmer active={running}>{running ? t.chat.thinking : t.chat.thoughts}</Shimmer>
        <ChevronDown size={14} aria-hidden className={cn("transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
      </button>
      <Collapse id={id} open={open}>
        <div className="mt-2 space-y-2 border-l pl-3.5 text-[13px] leading-relaxed text-muted-foreground">{children}</div>
      </Collapse>
    </div>
  );
}

// Thinking stands for an answer that has no parts yet: a line with a light running over it, and after
// a few seconds how long it has been.
function Thinking({ run }: { run?: RoomRun }) {
  const t = useT();
  const [secs, setSecs] = useState(0);
  useEffect(() => {
    const start = Date.now();
    const id = window.setInterval(() => setSecs(Math.floor((Date.now() - start) / 1000)), 1000);
    return () => window.clearInterval(id);
  }, []);
  const waiting = run?.phase === "waiting";
  return (
    <div className="text-[15px]" role="status">
      <Shimmer active={!waiting}>{waiting ? t.chat.waitingForPerson : t.chat.thinking}</Shimmer>
      {secs >= 3 && <span className="ml-2 text-[13px] tabular-nums text-faint">{t.chat.thinkingFor(secs)}</span>}
    </div>
  );
}

const iconButton =
  "grid size-8 shrink-0 place-items-center rounded-full text-muted-foreground hover:bg-surface hover:text-foreground disabled:opacity-40 disabled:hover:bg-transparent";

// The chat's prompt box is the composer block; the text lives in the assistant-ui composer, so the
// runtime sends it and dictation writes into it. Stop comes when the core can cancel a run.
// Attachments come back when the core keeps files of an object; dictation stays in the browser.
function Composer({ roomId, running, att }: { roomId: string; running: boolean; att: ReturnType<typeof useAttachments> }) {
  const t = useT();
  const aui = useAui();
  const text = useAuiState((s) => s.composer.text);
  return (
    <div className="m-3">
      <AiComposer
        value={text}
        onChange={(v) => aui.composer().setText(v)}
        onSubmit={(v) => {
          if (!att.ready) return void aui.composer().send();
          // with attachments the message goes to the core directly: the runtime knows text only
          const { sent, shown } = att.take();
          aui.composer().setText("");
          void say(roomId, v, sent, shown);
        }}
        label={t.chat.input}
        placeholder={t.chat.inputPlaceholder}
        running={running}
        onFiles={att.addFiles}
        onLink={att.addLink}
        accept="image/png,image/jpeg,image/gif,image/webp,application/pdf,text/*,.md,.log,.csv,.json,.yaml,.yml,.toml,.xml,.sql,.go,.py,.ts,.tsx,.js,.sh"
        hasAttachments={att.ready}
        blocked={att.blocked}
        notice={att.notice}
        attachments={
          att.items.length > 0 &&
          att.items.map((a) => (
            <AttachmentChip
              key={a.key}
              kind={a.kind}
              name={a.name}
              size={a.kind === "link" ? undefined : a.size}
              href={a.url}
              preview={a.preview}
              status={a.status}
              progress={a.progress}
              error={a.error}
              onRemove={() => att.remove(a.key)}
              onRetry={a.file ? () => att.retry(a.key) : undefined}
            />
          ))
        }
        trailing={
          <>
            <AuiIf condition={(s) => s.composer.dictation == null}>
              <ComposerPrimitive.Dictate className={iconButton} aria-label={t.chat.dictate} title={t.chat.dictateHint}>
                <Mic size={16} aria-hidden />
              </ComposerPrimitive.Dictate>
            </AuiIf>
            <AuiIf condition={(s) => s.composer.dictation != null}>
              <ComposerPrimitive.StopDictation className={cn(iconButton, "text-destructive")} title={t.chat.stopDictation} aria-label={t.chat.stopDictation}>
                <Square size={13} className="animate-pulse fill-current" aria-hidden />
              </ComposerPrimitive.StopDictation>
            </AuiIf>
          </>
        }
      />
    </div>
  );
}

// AnswerRating is the thumb up and down under an answer of the agent with its run, once it is written.
function AnswerRating({ roomId }: { roomId: string }) {
  const meta = useAuiState((s) => s.message.metadata.custom) as { seq?: number; rated?: boolean; rating?: "up" | "down" };
  if (!meta.rated || !meta.seq) return null;
  const seq = meta.seq;
  return (
    <div className="mt-1 flex gap-0.5">
      <Feedback value={meta.rating} onChange={(v) => void rate(roomId, seq, v)} />
    </div>
  );
}

function Bot({ children }: { children: React.ReactNode }) {
  const t = useT();
  return (
    <div className="flex items-start gap-2.5">
      <span className="grid size-8 shrink-0 place-items-center rounded-lg border bg-surface">
        <Boat size={24} />
      </span>
      <div className="min-w-0 flex-1 pt-0.5">
        <div className="mb-0.5 text-[12px] font-semibold text-foreground">{t.chat.builder}</div>
        {children}
      </div>
    </div>
  );
}

// The files and links of a sent message: pictures open large, other files download, links open in a
// new tab. They stand above the text bubble, as in other chats.
function SentAttachments({ objectId }: { objectId: string }) {
  const t = useT();
  const parts = useAuiState((s) => (s.message.metadata?.custom?.parts ?? []) as MessagePart[]);
  const [open, setOpen] = useState<{ src: string; name: string }>();
  if (!parts.length) return null;
  const images = parts.filter((p) => p.type === "file" && p.media_type.startsWith("image/")) as Extract<MessagePart, { type: "file" }>[];
  const others = parts.filter((p) => !(p.type === "file" && p.media_type.startsWith("image/")));
  return (
    <>
      {images.length > 0 && (
        <div className="flex flex-wrap justify-end gap-1.5">
          {images.map((p) => (
            <ImageTile key={p.id} src={fileUrl(objectId, p.id)} name={p.name} onOpen={() => setOpen({ src: fileUrl(objectId, p.id), name: p.name })} />
          ))}
        </div>
      )}
      {others.length > 0 && (
        <div className="flex flex-wrap justify-end gap-1.5">
          {others.map((p) =>
            p.type === "link" ? (
              <AttachmentChip key={p.url} kind="link" name={hostOf(p.url)} href={p.url} />
            ) : p.type === "file" ? (
              <a key={p.id} href={fileUrl(objectId, p.id)} download={p.name} aria-label={t.attach.download(p.name)} className="min-w-0 rounded-xl">
                <AttachmentChip kind={p.media_type === "application/pdf" ? "pdf" : "text"} name={p.name} size={p.size} />
              </a>
            ) : null,
          )}
        </div>
      )}
      <Dialog open={!!open} onOpenChange={(o) => !o && setOpen(undefined)}>
        {open && (
          <DialogContent title={open.name} closeLabel={t.attach.close} className="w-auto max-w-[min(92vw,1100px)]">
            <img src={open.src} alt={open.name} className="block max-h-[78vh] max-w-full rounded-lg object-contain" />
          </DialogContent>
        )}
      </Dialog>
    </>
  );
}

function hostOf(u: string) {
  try {
    return new URL(u).host.replace(/^www\./, "");
  } catch {
    return u;
  }
}
