import { Prose } from "@/components/blocks/Prose";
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
import { ArrowRight, Check, ChevronDown, CircleAlert, FileSearch, LoaderCircle, Mic, NotebookPen, Square, Wrench } from "lucide-react";
import { useEffect, useId, useMemo, useRef, useState, type ReactNode } from "react";
import { AiComposer, type Suggestion } from "../blocks/AiComposer";
import { AttachmentChip, ImageTile } from "../blocks/Attachment";
import { Collapse } from "../blocks/Collapse";
import { DropZone } from "../blocks/DropZone";
import { Feedback } from "../blocks/Feedback";
import { ImageViewer } from "../blocks/ImageViewer";
import { PastedText } from "../blocks/PastedText";
import { Quote } from "../blocks/Quote";
import { Shimmer } from "../blocks/Shimmer";
import { StepsDone } from "../blocks/Steps";
import { ToolCall, ToolCallGroup } from "../blocks/ToolCall";
import type { StepStatus } from "../blocks/status";
import { OpenSystems, SystemsMenu, useSystems } from "./OpenSystems";
import { askedIn, asksIn, CONNECT_TOOL, onceEach } from "./asks";
import { ConnectCard, HookCard } from "./ConnectCard";
import { DraftSteps } from "./DraftSteps";
import { Earlier } from "./Earlier";
import { FoldLine, MemoryUsed } from "./Memory";
import { asksKey, LINK_TOOL, LinkCard, readIn, withoutRepeats } from "./LinkCard";
import { reopens, START_TOOL, stepNow } from "./next";
import { StartCard } from "./StartCard";
import { locale, useT } from "@/i18n";
import { fileUrl, type Message, type MessagePart, type StepEnd } from "@/lib/api";
import { PASTE_FROM, SAID_MOST, useAttachments } from "@/lib/attachments";
import { draft, fieldOf, fixAnswer, focusField, label, omitQuote, placeOf, rate, say, startThread, stopTalk, useDraft, type Room, type RoomRun } from "@/lib/store";
import { cn } from "@/lib/utils";

// One thread, or the place of a new one: the messages from the core and the prompt box under them. A place
// has no messages yet: its prompt box stands in the middle under the question, and what is sent there
// makes the thread. Each part of an answer is drawn by its block; nothing is drawn the core did not report.

// The record of brief writes a tool-call name of its own, so it renders like any other call.
const BRIEF_WRITE = "brief.write";
const READ_TOOL = "charter.read_attachment";

// An answer without parts, as an older core stored it: its text and the fields it wrote.
function partsOf(m: Message): MessagePart[] {
  if (m.parts?.length) return m.text && !m.parts.some((p) => p.type === "text") ? [...m.parts, { type: "text", text: m.text }] : m.parts;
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
    case "quote":
      return { type: "text", text: "" }; // a person's attachments, drawn by SentAttachments
  }
}

const keyOf = (m: Message) => m.message_id || `seq-${m.seq}`;

// What an answer starts or offers stands under its words, whenever the core wrote it.
// So do the card that asks for a key to read a link with and the steps an answer changed.
const isStart = (p: MessagePart) => (p.type === "data" && p.name === "steps") || (p.type === "tool-call" && (p.tool === START_TOOL || (p.tool === LINK_TOOL && !p.error && asksKey(p.output))));
const startsLast = (parts: MessagePart[]) => (parts.some(isStart) ? [...parts.filter((p) => !isStart(p)), ...parts.filter(isStart)] : parts);

function convert(m: Message): ThreadMessageLike {
  if (m.role !== "agent")
    return { role: "user", content: [{ type: "text", text: m.text }], id: keyOf(m), createdAt: new Date(m.at), metadata: { custom: { parts: m.parts ?? [] } } };
  return {
    role: "assistant",
    content: startsLast(withoutRepeats(partsOf(m))).map(toContent),
    id: keyOf(m),
    createdAt: new Date(m.at),
    status: m.status === "running" ? { type: "running" } : m.status === "failed" || m.status === "stopped" ? { type: "incomplete", reason: m.status === "failed" ? "error" : "cancelled" } : { type: "complete", reason: "stop" },
    metadata: { custom: { seq: m.seq, run: m.run_id, rated: Boolean(m.run_id) && m.status !== "running" && m.status !== "stopped", rating: m.rating } },
  };
}

// The core opens a thread with a greeting of the package. A thread here starts with the words of the
// person, so the greeting before them is not drawn; one that nobody answered yet is.
const greets = (ms: Message[], earlier?: boolean) => !earlier && ms[0]?.role === "agent" && !ms[0].run_id && !!ms[0].seq && ms[1]?.role === "user";

const endedSilently = (m: Message) => m.role === "agent" && (m.status === "failed" || m.status === "stopped") && !m.text && !m.parts?.some((p) => p.type === "text" && p.text);

const overLimit = (m: Message) => !!m.parts?.some((p) => p.type === "data" && p.name === "failure" && (p.data as { status?: string })?.status === "budget_exceeded");

// said puts the words before what the core wrote of the failure
const said = (m: Message, text: string): Message => ({ ...m, text, parts: [{ type: "text", text }, ...(m.parts ?? [])] });

const NONE: Message[] = [];

export function Talk({ room, who, start, above, suggestions, closed, tools }: {
  room?: Room;
  // on the shelf under the prompt box: who answers and what it changes
  who: ReactNode;
  // the question of a new thread
  start: ReactNode;
  // a decision that waits for people, between the messages and the prompt box
  above?: ReactNode;
  suggestions?: Suggestion[];
  // why nothing can be sent here
  closed?: string;
  // what stands in the prompt box beside "+": who answers in the thread
  tools?: ReactNode;
}) {
  const t = useT();
  const d = useDraft();
  const lang = locale(); // dictation listens in the language of the interface
  const dictation = useMemo(
    () => (WebSpeechDictationAdapter.isSupported() ? new WebSpeechDictationAdapter({ language: lang, interimResults: true }) : undefined),
    [lang],
  );
  const att = useAttachments(d.id, room?.id ?? "");
  const all = room?.messages ?? NONE;
  const earlier = !!room?.earlier;
  // a thread opened on its greeting alone keeps it when the person answers
  const [greeted] = useState(() => !earlier && !greets(all) && all.length > 0);
  const messages = useMemo(() => {
    const shown = !greeted && greets(all, earlier) ? all.slice(1) : all;
    // an answer that failed: the note of the stream says why; after a reload only the core's empty row is left
    return shown.flatMap((m) =>
      !endedSilently(m) ? [m] : m.status === "stopped" ? [{ ...m, text: t.chat.stopped }] : all.some((x) => x.message_id === `failed-${m.run_id}`) ? [] : [overLimit(m) ? said(m, t.chat.overLimit) : { ...m, text: t.chat.noAnswer }],
    );
  }, [all, earlier, greeted, t]);
  const ends = useMemo(() => new Set(new Map(all.filter((m) => m.role === "agent").map((m) => [m.run_id, m.seq])).values()), [all]);
  const cards = useMemo(() => {
    const last = all.filter((m) => m.role === "agent").at(-1);
    return asksIn(last).map((a) => a.asked.name);
  }, [all]);
  // the last message drawn that the agent does not read word for word: the line of its memory stands under it
  const boundary = room?.memory?.boundary_seq ?? 0;
  const foldId = useMemo(() => {
    const last = boundary ? messages.filter((m) => m.seq && m.seq <= boundary).at(-1) : undefined;
    return last && keyOf(last);
  }, [messages, boundary]);
  // a thread opens with its messages in place: only what comes later moves in
  const [lastSeq] = useState(() => all.reduce((n, m) => Math.max(n, m.seq), 0));
  const seen = useMemo(() => new Set(all.filter((m) => m.seq && m.seq <= lastSeq).map(keyOf)), [all, lastSeq]);
  // the messages laid out once: only they may be skipped off the screen. What comes later joins them after a moment.
  const [laid, setLaid] = useState<Set<string>>();
  const loaded = !!room?.loaded;
  const top = all[0] && keyOf(all[0]);
  const now = useRef(all);
  now.current = all;
  useEffect(() => {
    if (!loaded) return;
    const id = window.setTimeout(() => setLaid(new Set(now.current.map(keyOf))), 800);
    return () => window.clearTimeout(id);
  }, [loaded, top, all.length]);
  const row = (id: string) => cn("ws-msg min-w-0", laid?.has(id) && "ws-still", !seen.has(id) && "ws-in");
  const runtime = useExternalStoreRuntime<Message>({
    messages,
    isRunning: !!room?.running,
    isLoading: !!room && !room.loaded,
    convertMessage: convert,
    onNew: async () => {}, // the prompt box sends itself: the runtime knows text only
    adapters: { dictation },
  });
  const systems = useSystems(d.talking ? "" : d.id, d.talking ?? d.work?.agent ?? (d.name || "draft"), `${room?.id}:${all.length}`, (!!d.id || !!d.talking) && !d.reading);
  const box = (
    <div className="mx-auto w-full max-w-[680px]">
      <Composer
        room={room}
        att={att}
        suggestions={suggestions}
        closed={closed}
        tools={tools}
        footer={
          <>
            <span className="flex min-w-0 flex-1">{who}</span>
            {room?.memory && <MemoryUsed used={room.memory.used} />}
            <SystemsMenu systems={systems} />
          </>
        }
      />
      <p className="mt-2 text-center text-small text-faint">{t.ws.aiNote}</p>
    </div>
  );
  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <DropZone onFiles={att.addFiles} onFolder={() => att.setNotice(t.attach.folder)} label={t.attach.drop} hint={t.attach.dropHint} disabled={!!closed || !!d.talking} className="flex min-h-0 flex-1 flex-col">
        {room ? (
          <ThreadPrimitive.Root className="flex min-h-0 flex-1 flex-col">
            <ThreadPrimitive.Viewport className="min-h-0 flex-1 overflow-y-auto px-4 [scrollbar-gutter:stable_both-edges]">
              <div className="mx-auto flex w-full max-w-[680px] flex-col gap-7 pt-6 pb-10">
                {earlier && laid && <Earlier key={top} room={room.id} label={t.ws.earlier} auto />}
                <ThreadPrimitive.Messages>
                  {({ message }) => (
                    <>
                      {
                      // an answer the run closed without saying anything: the failure note stands for it
                      message.role !== "user" && message.status?.type !== "running" && message.content.every((p) => p.type === "text" && !p.text) ? null : connectedIn(message.metadata.custom.parts) ? (
                        <MessagePrimitive.Root className={cn(row(message.id), "flex items-start gap-2 text-ui text-muted-foreground")}>
                          <Check size={15} className="mt-0.5 shrink-0 text-success" aria-hidden />
                          <span className="min-w-0 [overflow-wrap:anywhere]">{t.connect.made(connectedIn(message.metadata.custom.parts)!)}</span>
                        </MessagePrimitive.Root>
                      ) : message.role === "user" ? (
                        <MessagePrimitive.Root className={cn(row(message.id), "flex max-w-[85%] flex-col items-end gap-1.5 self-end")}>
                          <SentAttachments objectId={d.id} />
                          {message.content.some((p) => p.type === "text" && p.text) && (
                            <div className="max-w-full rounded-xl bg-accent px-3.5 py-2 text-body leading-[1.55] whitespace-pre-wrap [overflow-wrap:anywhere]">
                              <MessagePrimitive.Parts />
                            </div>
                          )}
                        </MessagePrimitive.Root>
                      ) : (
                        <MessagePrimitive.Root className={row(message.id)}>
                          <AnswerParts run={room.run} asked={lastAsked(all)} onConnected={closed || d.reading || room.running ? undefined : (name) => void say(room.id, t.connect.done(name))} onStarted={closed || d.reading || room.running ? undefined : (label) => void say(room.id, t.start.say(label))} onKey={closed || d.reading || room.running ? undefined : (title) => void say(room.id, t.links.done(title))} />
                          {!d.reading && <AnswerRating roomId={room.id} last={ends} />}
                        </MessagePrimitive.Root>
                      )}
                      {message.id === foldId && <FoldLine room={room} />}
                    </>
                  )}
                </ThreadPrimitive.Messages>
              </div>
            </ThreadPrimitive.Viewport>
            <div className="relative shrink-0 px-4 pb-2.5 [scrollbar-gutter:stable_both-edges] before:pointer-events-none before:absolute before:inset-x-0 before:bottom-full before:h-6 before:bg-gradient-to-t before:from-card">
              {d.id && !d.talking && !d.reading && !closed && !room.running && <OpenSystems systems={systems} shown={cards} />}
              {above}
              {box}
            </div>
          </ThreadPrimitive.Root>
        ) : (
          <div className="flex min-h-0 flex-1 flex-col items-center overflow-y-auto px-4">
            <div className="ws-in my-auto w-full max-w-[680px] pt-4 pb-[12vh]">
              {start}
              {above}
              {box}
            </div>
          </div>
        )}
      </DropZone>
    </AssistantRuntimeProvider>
  );
}

// connectedIn is what a message of the core says was connected: a line of the thread, nobody said it.
function connectedIn(parts: unknown): string | undefined {
  const p = (parts as MessagePart[] | undefined)?.find((x) => x.type === "data" && x.name === "connected") as { data?: { items?: { name: string; title?: string }[] } } | undefined;
  return p?.data?.items?.map((i) => i.title || i.name).join(", ");
}

// While the runtime waits for an answer that has no parts yet, the indicator slot says Thinking.
const groupBy = (part: { type: string; toolName?: string; args?: unknown; result?: unknown; isError?: boolean }) =>
  // a connection asked for and a scenario started are cards of their own, not calls among the others
  part.type === "tool-call" && part.toolName === START_TOOL ? null : part.type === "tool-call" && part.toolName === CONNECT_TOOL && !part.isError && askedIn(part.args, part.result) ? null : part.type === "tool-call" && part.toolName === LINK_TOOL && !part.isError && readIn(part.result) ? null : part.type === "reasoning" ? (["group-reasoning"] as const) : part.type === "tool-call" ? ([part.toolName === BRIEF_WRITE ? "group-brief" : "group-tool"] as const) : null;

// fresh: the last answer of the thread; a card above it is history and does not ask the core often.
function AnswerParts({ run, asked, onConnected, onStarted, onKey }: { run?: RoomRun; asked?: Message; onConnected?: (name: string) => void; onStarted?: (label: string) => void; onKey?: (title: string) => void }) {
  const t = useT();
  const d = useDraft();
  // Failed calls by index, for the group header: the runtime's own tally does not count isError.
  const parts = useAuiState((s) => s.message.parts);
  const fresh = useAuiState((s) => s.message.isLast);
  // the words come after the parts: a card that stands under them waits, or they would push it down
  const writing = useAuiState((s) => s.message.status?.type === "running");
  // Two experts end at different times: the button of the second stays while the person goes through the first,
  // and goes away once its own result was asked for.
  const seq = useAuiState((s) => (s.message.metadata?.custom?.seq ?? 0) as number);
  const answer = useAuiState((s) => s.message.metadata?.custom?.run as string | undefined);
  const went = (text: string) => !!d.rooms.find((r) => r.id === d.room)?.messages.some((m) => m.role === "user" && m.text === text && (!m.seq || m.seq > seq));
  const failed = (indices: readonly number[]) => indices.filter((i) => (parts[i] as { isError?: boolean } | undefined)?.isError).length;
  return (
    <MessagePrimitive.GroupedParts groupBy={groupBy} indicator="empty">
      {({ part, children }) => {
        switch (part.type) {
          case "indicator":
            return <Thinking run={run} asked={asked} />;
          case "text":
            // words of a change that was not kept say that it was made: they stand back, the card above says how it is
            if (part.text && parts.some((p) => p.type === "data" && p.name === "unsaved"))
              return (
                <details className="mt-2 text-ui text-muted-foreground">
                  <summary className="w-fit cursor-pointer hover:text-foreground">{t.unsaved.said}</summary>
                  <Prose text={part.text} className="mt-1" />
                </details>
              );
            return part.text ? <Prose text={part.text} className="[.ws-calls+&]:mt-3" /> : <></>;
          case "group-reasoning":
            return <Thought running={part.status.type === "running"}>{children}</Thought>;
          case "reasoning":
            return <div className="whitespace-pre-wrap">{part.text}</div>;
          case "group-brief":
            return (
              <div className="mt-3">
                <ToolCallGroup defaultOpen={false} title={t.blocks.wroteBrief(part.indices.length)} icons={[<NotebookPen key="brief" size={11} />]}>
                  {children}
                </ToolCallGroup>
              </div>
            );
          case "group-tool":
            return (
              <div className="ws-calls [&:not(:first-child)]:mt-3">
                <ToolCallGroup defaultOpen={false} title={t.blocks.usedTools(part.indices.length)} failed={failed(part.indices)} icons={[<Wrench key="tool" size={11} />]}>
                  {children}
                </ToolCallGroup>
              </div>
            );
          case "tool-call": {
            if (part.toolName === BRIEF_WRITE) {
              const f = fieldOf(String((part.args as { field?: string }).field ?? ""));
              return <ToolCall icon={<ArrowRight size={13} />} title={label(d, f)} status="done" onOpen={() => focusField(f)} openLabel={t.blocks.openField(label(d, f))} />;
            }
            if (part.toolName === START_TOOL) return <StartCard id={part.toolCallId} fresh={fresh} args={part.args} result={part.isError ? undefined : part.result} error={part.isError ? String(part.result ?? "") : undefined} answer={onStarted ? answer : undefined} onDone={onStarted} went={(name) => went(t.start.say(name))} />;
            const ask = part.toolName === CONNECT_TOOL && !part.isError ? askedIn(part.args, part.result) : undefined;
            if (ask?.asked.kind === "webhook") return <HookCard asked={ask.asked} note={ask.note} fresh={fresh} onDone={fresh && onConnected ? () => onConnected(ask.asked.name) : undefined} />;
            if (ask) {
              // all the systems of an answer are one card, in the place of the first
              const calls = parts.filter((p) => p.type === "tool-call" && p.toolName === CONNECT_TOOL && !p.isError) as { toolCallId: string; args: unknown; result?: unknown }[];
              const asks = calls.flatMap((p) => ({ id: p.toolCallId, ask: askedIn(p.args, p.result) })).filter((a) => a.ask && a.ask.asked.kind !== "webhook");
              if (asks[0]?.id !== part.toolCallId) return <></>;
              const step = fresh ? stepNow(d) : undefined;
              return <ConnectCard asks={onceEach(asks.map((a) => a.ask!))} answer={answer} fresh={fresh} main={step?.kind === "connect" ? step.id : undefined} onDone={fresh ? onConnected : undefined} />;
            }
            const read = part.toolName === LINK_TOOL && !part.isError ? readIn(part.result) : undefined;
            if (read) return <LinkCard items={read} fresh={fresh} onDone={fresh ? onKey : undefined} />;
            return <ToolPart part={part} />;
          }
          case "data":
            return part.name === "unsaved" ? <Unsaved problem={String((part.data as { problem?: string } | undefined)?.problem ?? "")} /> : part.name === "failure" ? <Failure {...(part.data as { status: string; error?: string })} /> : part.name === "steps" ? fresh && d.id && !writing ? <DraftSteps d={d} only={(part.data as { scenarios?: string[] })?.scenarios} className="mt-3" /> : <></> : part.name === "changes" ? <Changes {...(part.data as { steps: StepEnd[] })} /> : <></>;
          default:
            return <></>;
        }
      }}
    </MessagePrimitive.GroupedParts>
  );
}

// Unsaved stands over the words of an answer whose changes the core did not keep: the agent speaks as if it did.
function Unsaved({ problem }: { problem: string }) {
  const u = useT().unsaved;
  return (
    <div role="status" className="my-3 rounded-xl border border-warning/40 bg-warning/5 px-4 py-3 text-ui">
      <p className="flex items-start gap-2 font-medium">
        <CircleAlert size={15} className="mt-0.5 shrink-0 text-warning" aria-hidden />
        {u.title}
      </p>
      <p className="mt-1 text-muted-foreground">{u.text}</p>
      {problem && (
        <details className="mt-2 text-muted-foreground">
          <summary className="cursor-pointer">{u.details}</summary>
          <p className="mt-1 whitespace-pre-wrap font-mono text-small [overflow-wrap:anywhere]">{problem}</p>
        </details>
      )}
    </div>
  );
}

// Changes are what became of the steps of the answer, in the language of the person: the same list as in the journal.
function Changes({ steps }: { steps: StepEnd[] }) {
  return (
    <section aria-label={useT().blocks.changesOf} className="mt-3 rounded-xl border bg-card px-4 py-3">
      <StepsDone steps={steps} />
    </section>
  );
}

// Failure is why an answer did not come, in the words of the core: folded, it is of no use to most people.
function Failure({ status, error }: { status: string; error?: string }) {
  return (
    <details className="mt-1.5 text-ui text-muted-foreground">
      <summary className="w-fit cursor-pointer hover:text-foreground">{useT().unsaved.details}</summary>
      <p className="mt-1 max-h-48 overflow-y-auto whitespace-pre-wrap font-mono text-small [overflow-wrap:anywhere]">{error ? `${status}: ${error}` : status}</p>
    </details>
  );
}

// A call of a tool as the core reports it: the name, what it got and what came back, all of it.
function ToolPart({ part }: { part: { toolName: string; args: unknown; result?: unknown; isError?: boolean; status: { type: string } } }) {
  const status: StepStatus = part.isError ? "error" : part.result !== undefined ? "done" : part.status.type === "requires-action" ? "waiting" : "running";
  const show = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v, null, 2));
  const args = (part.args ?? {}) as Record<string, unknown>;
  const t = useT().blocks;
  // the core opened the files people attached: said in words, as no package names this tool
  const find = Array.isArray(args.find) ? args.find.join(", ") : "";
  const title = part.toolName !== READ_TOOL ? part.toolName : find ? t.searchedFiles(find) : t.readFiles;
  return (
    <ToolCall
      icon={part.toolName === READ_TOOL ? <FileSearch size={13} /> : <Wrench size={13} />}
      title={title}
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
function Thought({ running, children }: { running: boolean; children: ReactNode }) {
  const t = useT();
  const [open, setOpen] = useState(false);
  const id = useId();
  return (
    <div className="mb-2 [&:not(:first-child)]:mt-3">
      <button type="button" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)} className="flex items-center gap-1 text-ui text-muted-foreground transition-colors hover:text-foreground">
        <Shimmer active={running}>{running ? t.chat.thinking : t.chat.thoughts}</Shimmer>
        <ChevronDown size={14} aria-hidden className={cn("transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
      </button>
      <Collapse id={id} open={open}>
        <div className="mt-2 space-y-2 border-l pl-3.5 text-ui leading-relaxed text-muted-foreground">{children}</div>
      </Collapse>
    </div>
  );
}

const lastAsked = (all: Message[]) => all.filter((m) => m.role === "user").at(-1);

// When a message was asked by the clock of this browser: a message sent here has its time, one read from the
// core has the core's. The first time seen is kept, so the core's copy of a sent message does not move it.
const askedTimes = new Map<string, number>();
function askedAt(m?: Message): number {
  const key = m?.message_id || `${m?.conversation}/${m?.seq}`;
  const known = askedTimes.get(key);
  if (known !== undefined) return known;
  const at = Math.min(Date.now(), (m && Date.parse(m.at)) || Date.now());
  askedTimes.set(key, at);
  return at;
}

// Thinking stands for an answer that has no parts yet: a line with a light running over it, and after
// a few seconds how long it has been since the person asked: leaving the thread does not start it over.
function Thinking({ run, asked }: { run?: RoomRun; asked?: Message }) {
  const t = useT();
  const start = askedAt(asked);
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, []);
  const secs = Math.max(0, Math.floor((now - start) / 1000));
  const waiting = run?.phase === "waiting";
  return (
    <div className="text-body" role="status">
      <Shimmer active={!waiting}>{waiting ? t.chat.waitingForPerson : t.chat.thinking}</Shimmer>
      {secs >= 3 && <span className="ml-2 text-ui tabular-nums text-faint">{t.chat.thinkingFor(secs)}</span>}
    </div>
  );
}

const iconButton =
  "grid size-8 shrink-0 place-items-center rounded-full text-muted-foreground hover:bg-surface hover:text-foreground disabled:opacity-40 disabled:hover:bg-transparent";

// The prompt box is the composer block; the text lives in the assistant-ui composer, so dictation writes
// into it. The answer of an agent is stopped here; a talk takes no files yet.
function Composer({ room, att, suggestions, closed, tools, footer }: { room?: Room; att: ReturnType<typeof useAttachments>; suggestions?: Suggestion[]; closed?: string; tools?: ReactNode; footer?: ReactNode }) {
  const t = useT();
  const aui = useAui();
  const text = useAuiState((s) => s.composer.text);
  const d = useDraft();
  const { starting, words, status, talking, quote: held, me, members } = d;
  const quote = room ? undefined : held;
  const others = members.map((m) => m.person).filter((p) => p !== me);
  const isNew = status === "empty";
  const [pasted, setPasted] = useState<string>();
  const changes = reopens(d);
  const set = (v: string) => aui.composer().setText(v);
  // words given elsewhere (the palette) wait in the box
  useEffect(() => {
    if (words === undefined) return;
    set(words);
    draft.set({ words: undefined });
  }, [words]); // eslint-disable-line react-hooks/exhaustive-deps
  const send = async (v: string) => {
    if (!room) {
      // the words and the files stay in place until the message went: a failed call is tried again from here
      if (await startThread(v, att.items)) {
        set("");
        att.clear();
      }
      return;
    }
    const { sent, shown } = att.ready ? att.take() : { sent: [], shown: [] };
    set("");
    if (!(await say(room.id, v, sent, shown)) && !aui.composer().getState().text) set(v);
  };
  return (
    <>
      <AiComposer
        value={text}
        onChange={set}
        onSubmit={(v) => void send(v)}
        label={t.chat.input}
        placeholder={closed ?? (isNew ? t.ws.placeholder : quote ? t.ws.fix.placeholder : talking ? t.ws.placeholderWork : changes ? t.ws.placeholderFix : t.chat.inputPlaceholder)}
        disabled={!!closed || (!room && !!starting)}
        // an answer that waits for a person is not in the way of the next message: it takes the place of the action
        running={!!room?.running && room.run?.phase !== "waiting"}
        onStop={talking && room ? () => void stopTalk() : undefined}
        onFiles={talking ? undefined : att.addFiles}
        onLink={talking ? undefined : att.addLink}
        onText={talking ? undefined : att.addText}
        textFrom={PASTE_FROM}
        tools={tools}
        footer={footer}
        accept="image/png,image/jpeg,image/gif,image/webp,application/pdf,text/*,.md,.log,.csv,.json,.yaml,.yml,.toml,.xml,.sql,.go,.py,.ts,.tsx,.js,.sh"
        hasAttachments={att.ready}
        blocked={att.blocked}
        notice={att.notice}
        suggestions={text ? undefined : suggestions}
        attachments={
          (quote || att.items.length > 0) && <>
          {quote && (
            <Quote
              title={t.ws.fix.title(placeOf(draft.get(), quote.agent)?.alias || quote.agent)}
              question={quote.question}
              answer={quote.answer}
              calls={quote.calls}
              onOmit={omitQuote}
              onRemove={() => omitQuote()}
              note={t.ws.fix.seen(others)}
            />
          )}
          {att.items.map((a) => (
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
              onOpen={a.pasted !== undefined ? () => setPasted(a.pasted) : undefined}
              onText={
                a.pasted !== undefined && a.pasted.length + text.length < SAID_MOST
                  ? () => {
                      set(text ? `${text}\n${a.pasted}` : a.pasted!);
                      att.remove(a.key);
                    }
                  : undefined
              }
            />
          ))}
          </>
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
      <PastedText text={pasted} onClose={() => setPasted(undefined)} />
    </>
  );
}

// AnswerRating is the thumb up and down under an answer of the agent with its run, once it is written.
// A run that asked a person says two things: the thumbs stand under the last.
function AnswerRating({ roomId, last }: { roomId: string; last: Set<number> }) {
  const t = useT();
  const d = useDraft();
  const [busy, setBusy] = useState(false);
  const meta = useAuiState((s) => s.message.metadata.custom) as { seq?: number; run?: string; rated?: boolean; rating?: "up" | "down" };
  if (!meta.rated || !meta.seq || !last.has(meta.seq)) return null;
  const { seq, run } = meta;
  // whoever may change the agent takes the answer to its draft
  const fixes = !!run && !!d.talking && !!d.builder && !!placeOf(d, d.talking)?.own;
  const fix = async () => {
    setBusy(true);
    const why = await fixAnswer(run!);
    if (why) draft.set({ notice: t.ws.noChange[why] ?? t.ws.noChange.invalid });
    setBusy(false);
  };
  return (
    <div className="mt-2 -ml-1.5 flex items-center gap-0.5">
      <Feedback value={meta.rating} onChange={(v) => void rate(roomId, seq, v)} />
      {fixes && (
        <button type="button" disabled={busy} onClick={() => void fix()} title={t.ws.fix.hint} className="flex h-8 items-center gap-1.5 rounded-md px-2 text-ui text-muted-foreground transition-colors hover:bg-surface hover:text-foreground disabled:pointer-events-none">
          {busy ? <LoaderCircle size={14} aria-hidden className="animate-spin" /> : <Wrench size={14} aria-hidden />} {t.ws.fix.action}
        </button>
      )}
    </div>
  );
}

// The files and links of a sent message: pictures open large, other files download, links open in a
// new tab. They stand above the text bubble, as in other chats.
function SentAttachments({ objectId }: { objectId: string }) {
  const t = useT();
  const parts = useAuiState((s) => (s.message.metadata?.custom?.parts ?? []) as MessagePart[]);
  const [open, setOpen] = useState<{ src: string; name: string }>();
  const [pasted, setPasted] = useState<string>();
  if (!parts.length) return null;
  const images = parts.filter((p) => p.type === "file" && p.media_type.startsWith("image/")) as Extract<MessagePart, { type: "file" }>[];
  const quote = parts.find((p) => p.type === "quote");
  const others = parts.filter((p) => p.type !== "quote" && !(p.type === "file" && p.media_type.startsWith("image/")));
  return (
    <>
      {quote && <Quote title={t.ws.fix.title(placeOf(draft.get(), quote.quote.agent)?.alias || quote.quote.agent)} {...quote.quote} />}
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
              p.pasted ? (
                <AttachmentChip key={p.id} kind="text" name={t.attach.pasted} size={p.size} onOpen={() => setPasted(fileUrl(objectId, p.id))} />
              ) : (
              <a key={p.id} href={fileUrl(objectId, p.id)} download={p.name} aria-label={t.attach.download(p.name)} className="min-w-0 rounded-xl">
                <AttachmentChip kind={p.media_type === "application/pdf" ? "pdf" : "text"} name={p.name} size={p.size} />
              </a>
              )
            ) : null,
          )}
        </div>
      )}
      <ImageViewer image={open} onClose={() => setOpen(undefined)} />
      <PastedText src={pasted} onClose={() => setPasted(undefined)} />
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
