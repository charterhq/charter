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
import { ArrowRight, ChevronDown, Mic, NotebookPen, Plus, Square } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { DropdownMenu } from "./arc/dropdown-menu/dropdown-menu";
import { AiComposer } from "./blocks/AiComposer";
import { Shimmer } from "./blocks/Shimmer";
import { ToolCall, ToolCallGroup } from "./blocks/ToolCall";
import { Boat } from "./Mascot";
import { locale, useT, type Messages } from "@/i18n";
import type { Message } from "@/lib/api";
import { fieldOf, focusField, label, openRoom, say, selectRoom, useDraft, type Room, type RoomRun } from "@/lib/store";
import { cn } from "@/lib/utils";

export function Chat() {
  const t = useT();
  const d = useDraft();
  const room = d.rooms.find((r) => r.id === d.room);

  return (
    <section className="flex min-h-0 flex-1 flex-col rounded-xl border bg-card shadow-panel">
      <div className="flex items-center gap-2 border-b px-3 py-2">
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

function convert(m: Message): ThreadMessageLike {
  return {
    role: m.role === "agent" ? "assistant" : "user",
    content: [{ type: "text", text: m.text }],
    id: m.message_id || `seq-${m.seq}`,
    createdAt: new Date(m.at),
    metadata: { custom: { fields: m.fields } },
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
      <ThreadPrimitive.Root className="flex min-h-0 flex-1 flex-col">
        <ThreadPrimitive.Viewport className="flex min-h-0 flex-1 flex-col gap-3 overflow-y-auto p-4">
          <ThreadPrimitive.Messages>
            {({ message }) =>
              // While a run is under way the runtime adds an empty answer; the run card stands for it.
              message.role !== "user" && !message.content.some((p) => p.type === "text" && p.text) ? null : message.role === "user" ? (
                <MessagePrimitive.Root className="flex min-w-0 max-w-[85%] flex-col items-end gap-1.5 self-end">
                  <div className="max-w-full rounded-xl rounded-br-sm border bg-surface px-3 py-2 text-[15px] [overflow-wrap:anywhere] whitespace-pre-wrap">
                    <MessagePrimitive.Parts />
                  </div>
                </MessagePrimitive.Root>
              ) : (
                <MessagePrimitive.Root className="animate-[fade-in_.2s_ease-out]">
                  <Bot fields={(message.metadata.custom?.fields as string[] | undefined) ?? []}>
                    <MessagePrimitive.Parts />
                  </Bot>
                </MessagePrimitive.Root>
              )
            }
          </ThreadPrimitive.Messages>
          {/* The answer replaces the line as soon as it comes; the end of the run comes a moment later. */}
          {room.running && room.messages.at(-1)?.role !== "agent" && <Thinking run={room.run} />}
        </ThreadPrimitive.Viewport>
        <Composer running={room.running} />
      </ThreadPrimitive.Root>
    </AssistantRuntimeProvider>
  );
}

// Thinking stands for the answer while the builder works on it: a line with a light running over it,
// and after a few seconds how long it has been. It shows only what is known: a model step has no parts
// to show yet. Tool calls and steps get their own blocks when the core reports them.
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
    <div className="flex animate-[fade-in_.2s_ease-out] items-center gap-2.5" role="status">
      <span className="grid size-8 shrink-0 place-items-center rounded-lg border bg-surface">
        <Boat size={24} />
      </span>
      <span className="text-[15px]">
        <Shimmer active={!waiting}>{waiting ? t.chat.waitingForPerson : t.chat.thinking}</Shimmer>
        {secs >= 3 && <span className="ml-2 text-[13px] tabular-nums text-faint">{t.chat.thinkingFor(secs)}</span>}
      </span>
    </div>
  );
}

const iconButton =
  "grid size-8 shrink-0 place-items-center rounded-full text-muted-foreground hover:bg-surface hover:text-foreground disabled:opacity-40 disabled:hover:bg-transparent";

// The chat's prompt box is the composer block; the text lives in the assistant-ui composer, so the
// runtime sends it and dictation writes into it. Stop comes when the core can cancel a run.
// Attachments come back when the core keeps files of an object; dictation stays in the browser.
function Composer({ running }: { running: boolean }) {
  const t = useT();
  const aui = useAui();
  const text = useAuiState((s) => s.composer.text);
  return (
    <div className="m-3">
      <AiComposer
        value={text}
        onChange={(v) => aui.composer().setText(v)}
        onSubmit={() => aui.composer().send()}
        label={t.chat.input}
        placeholder={t.chat.inputPlaceholder}
        running={running}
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

function Bot({ children, fields }: { children: React.ReactNode; fields: string[] }) {
  const t = useT();
  const d = useDraft();
  const cards = [...new Set(fields.map(fieldOf))];
  return (
    <div className="flex items-start gap-2.5">
      <span className="grid size-8 shrink-0 place-items-center rounded-lg border bg-surface">
        <Boat size={24} />
      </span>
      <div className="min-w-0 pt-0.5 text-[15px] [overflow-wrap:anywhere] whitespace-pre-wrap">
        <div className="mb-0.5 text-[12px] font-semibold text-foreground">{t.chat.builder}</div>
        {children}
        {cards.length > 0 && (
          // What the builder wrote to the brief with this answer, as calls of its one tool.
          <div className="mt-2 whitespace-normal">
            <ToolCallGroup title={t.blocks.wroteBrief(cards.length)} icons={[<NotebookPen key="brief" size={11} />]}>
              {cards.map((f) => (
                <ToolCall
                  key={f}
                  icon={<ArrowRight size={13} />}
                  title={label(d, f)}
                  status="done"
                  onOpen={() => focusField(f)}
                  openLabel={t.blocks.openField(label(d, f))}
                />
              ))}
            </ToolCallGroup>
          </div>
        )}
      </div>
    </div>
  );
}
