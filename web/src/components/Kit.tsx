import { Approval } from "./blocks/Approval";
import { Steps, StepsDone } from "./blocks/Steps";
import { LazyMotion, domMax } from "motion/react";
import { Bell, Bold, Italic, Pencil, Trash2, Underline } from "lucide-react";
import { lazy, Suspense, useState, type ReactNode } from "react";
import { Button } from "./arc/button/button";
import { Checkbox } from "./arc/checkbox/checkbox";
import { Dialog, DialogClose, DialogContent, DialogTrigger } from "./arc/dialog/dialog";
import { DropdownMenu } from "./arc/dropdown-menu/dropdown-menu";
import { Input } from "./arc/input/input";
import { Popover, PopoverContent, PopoverTrigger } from "./arc/popover/popover";
import SegmentedControl from "./arc/segmented-control/segmented-control";
import { Select } from "./arc/select/select";
import { Switch } from "./arc/switch/switch";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "./arc/tabs/tabs";
import { Textarea } from "./arc/textarea/textarea";
import { ToastStack, ToastStackProvider, useToastStack } from "./arc/toast-stack/toast-stack";
import { ToggleGroup, ToggleGroupItem } from "./arc/toggle-group/toggle-group";
import { Tooltip } from "./arc/tooltip/tooltip";
import { KitBlocks } from "./KitBlocks";
import { PublishIntegrations } from "./PublishIntegrations";
import { Integrations } from "./agents/Integrations";
import { AddSystem } from "./agents/AddSystem";
import { Systems } from "./agents/Systems";
import { ApiError, type IntegrationItem, type PublishIntegration, type SystemItem } from "@/lib/api";
import type { ChangeStep } from "@/lib/api";

// A development page with every base component in our theme: open the UI with ?kit.
// It is loaded lazily and only in development, so it never reaches the build.

const JournalProto = lazy(() => import("./journal/JournalProto"));
const AgentsProto = lazy(() => import("./agents/AgentsProto"));

// made-up systems of a publication (spec 019): the card of a confirmation with rights and samples
const publishSystems: PublishIntegration[] = [
  {
    name: "crm",
    title: "Fake CRM",
    origin: "https://eu.crm.example.com",
    domain: "example.com",
    rights: [
      { host: "eu.crm.example.com", path: "/api/v2/deals", text: "", label: "read deals" },
      { host: "eu.crm.example.com", path: "/api/v2/me", text: "", label: "who the key is" },
    ],
    visible_to: ["sales"],
    samples: [
      {
        function: "list_deals",
        data: JSON.stringify(
          { items: [{ id: 1042, title: "Northwind renewal", stage: "proposal", amount: 12500 }, { id: 1043, title: "Contoso pilot", stage: "won", amount: 4800 }, { id: 1047, title: "Fabrikam upgrade", stage: "lead", amount: 9100 }], total: 214 },
          null,
          2,
        ),
        cut: true,
      },
    ],
  },
];

// the systems of an agent with the canaries of its version: passing, failing once, broken
const systemOf = (name: string, title: string, canary: IntegrationItem["canary"], state: IntegrationItem["state"]): IntegrationItem => ({
  name,
  title,
  state,
  origin: `https://${name}.example.com`,
  domain: "example.com",
  rights: [{ host: `${name}.example.com`, path: "/api/v2/deals", text: "", label: "read deals" }],
  visible_to: ["sales"],
  hint: "",
  fields: [{ name: "key", secret: true }],
  ops_digest: "sha256:x",
  checked_at: "2026-12-20T09:15:00Z",
  canary,
});
const kitSystems: IntegrationItem[] = [
  systemOf("crm", "Fake CRM", { ok: true, fails: 0, broken: false, problems: [], checked_at: "2026-12-20T09:15:00Z", version: "1.0.3" }, "ok"),
  systemOf("desk", "Help desk", { ok: false, fails: 1, broken: false, problems: [{ canary: "list_tickets", reason: "http_5xx" }], version: "1.0.3" }, "ok"),
  systemOf(
    "billing",
    "Billing",
    {
      ok: false,
      fails: 3,
      broken: true,
      problems: [
        { canary: "list_invoices", reason: "type", path: "/items/[]/amount" },
        { canary: "list_invoices", reason: "missing", path: "/items/[]/due_date" },
      ],
      version: "1.0.3",
    },
    "broken",
  ),
];
const noop = async () => ({}) as never;

const trackerFns = (state: SystemItem["functions"][number]["state"]): SystemItem["functions"] => [
  { name: "get_issue", title: "Read an issue", effect: "read", undo: false, state, auto_allowed: false },
  { name: "search_issues", title: "Search issues", effect: "read", undo: false, state, auto_allowed: false },
  { name: "assign_issue", title: "Assign an issue", effect: "change", undo: true, state, auto_allowed: true, mode: state === "ok" ? "auto" : undefined, origins: ["main/tickets: $.issue.key"] },
  { name: "post_message", title: "Write to a channel", effect: "change", undo: false, state, auto_allowed: true, needs_recipient: true, mode: state === "ok" ? "auto" : undefined, recipient: state === "ok" ? { arg: "channel_id", value: "c1", title: "Duty" } : undefined },
  { name: "close_issue", title: "Close an issue", effect: "change", undo: false, state, auto_allowed: false, mode: state === "ok" ? "approval" : undefined },
  { name: "delete_issue", title: "Delete an issue", effect: "change", undo: false, state: "forbidden", reason: "only people delete issues", auto_allowed: false },
];
const connected = (name: string, title: string, over: Partial<SystemItem>): SystemItem => ({
  kind: "system",
  name,
  title,
  state: "ok",
  address: `https://${name}.example.com`,
  addresses: [`https://${name}.example.com`],
  hint: "Profile, personal access tokens. Choose a term of a year.",
  fields: [{ name: "key", secret: true }],
  digest: "sha256:x",
  checked_at: "2026-12-23T09:15:00Z",
  functions: trackerFns("ok"),
  ...over,
});

function ConnectKit() {
  const [first, setFirst] = useState(connected("tracker", "Tracker", { own_address: true, addresses: [], state: "no_access", address: undefined, digest: undefined, functions: trackerFns("needs_consent") }));
  const items = [
    first,
    connected("wiki", "Wiki", { acts_as: "charter-bot", functions: trackerFns("ok").slice(0, 2) }),
    connected("repo", "Repository", { functions: trackerFns("ok").map((f, i) => (i === 1 ? { ...f, state: "changed" } : f)) }),
    connected("chat", "Chat", { state: "refused", sign_in: { host: "login.chat.example.com" }, functions: trackerFns("ok").slice(0, 1) }),
    connected("mail", "Mail", { stopped: "moving to another server", functions: trackerFns("ok").slice(0, 1) }),
    connected("code", "Code", {
      functions: [
        ...trackerFns("ok").slice(0, 1),
        { name: "list_pipeline_jobs", title: "list_pipeline_jobs", effect: "read", undo: false, state: "ok", auto_allowed: false, listed: true, words: "List the jobs of a pipeline, newest first" },
        { name: "search_code", title: "search_code", effect: "read", undo: false, state: "changed", reason: "not_listed", auto_allowed: false, listed: true },
        { name: "delete_comment", title: "Delete Comment", effect: "change", undo: false, state: "ok", mode: "approval", auto_allowed: false, listed: true, words: "Delete a comment of an issue permanently. It cannot be put back" },
      ],
    }),
    connected("crm", "CRM", {
      own: true,
      functions: [
        { name: "list_deals", title: "The latest deals", effect: "read", undo: false, state: "ok", auto_allowed: false, request: "GET /api/v2/deals?limit=50&stage={stage}", answer: ["deals.amount", "deals.company", "deals.id", "deals.title", "next_page"] },
        { name: "get_deal", title: "One deal", effect: "read", undo: false, state: "ok", auto_allowed: false, request: "GET /api/v2/deals/{id}", answer: ["stage"] },
        { name: "add_note", title: "Add a note to a deal", effect: "change", undo: false, state: "needs_consent", auto_allowed: false, request: 'POST /api/v2/deals/{id}/notes {"text":"{text}"}' },
      ],
    }),
    connected("desk", "Help desk", { state: "revoked", address: undefined, functions: trackerFns("needs_consent").slice(0, 1) }),
  ];
  const next = async (it: SystemItem) => {
    setFirst(it);
    return it;
  };
  return (
    <main className="mx-auto max-w-3xl p-4 sm:p-8">
      <Systems
        items={items}
        actions={{
          enter: async (_n, given) => {
            const { address, fields } = "key" in given || "sign_in" in given ? { address: "", fields: { key: "" } } : given;
            if (fields.key === "wrong-key") throw new ApiError(422, "not_accepted", "");
            return next({ ...first, state: "ok", acts_as: "charter-bot", address, digest: "sha256:y" });
          },
          agree: async (it, choices) => it.name === "crm" ? { ...it, functions: it.functions.map((f) => ({ ...f, state: "ok" as const })) } : next({ ...it, functions: trackerFns("ok").map((f) => ({ ...f, mode: choices[f.name]?.mode, recipient: choices[f.name]?.recipient ? { arg: "channel_id", value: choices[f.name].recipient!, title: "Duty" } : undefined })) }),
          // ?kit=connect&tried=missing|gone|ok: what came of reading the system of a draft
          tryOut: async () => {
            await new Promise((r) => setTimeout(r, 700));
            const how = new URLSearchParams(location.search).get("tried") ?? "missing";
            const list = { function: "list_deals", outcome: "ok", statuses: [200], records: how === "gone" ? 0 : 20, ...(how === "missing" && { missing: ["deals.amount"] }) };
            return { state: "ok", calls: [list, how === "gone" ? { function: "get_deal", outcome: "untried", statuses: [], of: "list_deals" } : { function: "get_deal", outcome: how === "ok" ? "ok" : "http_4xx", statuses: [how === "ok" ? 200 : 404] }], fix: { scenario: "integrate", label: "Connect a system", rev: 7 } };
          },
          fix: async () => undefined,
          recheck: async () => items[1],
          disconnect: async () => {},
        }}
      />
      <div className="mt-6">
        <AddSystem agent="sorter" onDraft={noop} />
      </div>
      <Approval
        className="mt-6"
        wait={{ id: "w1", run_id: "r1", fingerprint: "f", deadline: "2026-12-24T09:15:00Z", tool: "tracker.assign_issue", action: { issue_key: "OPS-311", assignee: "jane.doe", why: "Alerts and dashboards are hers by the table of the team" }, change: { title: "Tracker", function_title: "Assign an issue", acts_as: "charter-bot", address: "https://tracker.example.com", target: "OPS-311" } }}
        onAnswer={async () => {}}
      />
    </main>
  );
}

// StepsKit: a question about several changes on made-up data, with the rules of the core played here.
function StepsKit() {
  const tracker = { title: "Tracker", acts_as: "charter-bot", address: "https://tracker.example.com", target: "OPS-311" };
  const steps: ChangeStep[] = [
    { id: "note", title: "Write a note", function: "tracker.comment", important: false, state: "done", args: null },
    { id: "assign", title: "Assign the issue", function: "tracker.assign", important: false, state: "refused", detail: "no such person", args: null },
    { id: "create", title: "Create the issue for the team", function: "tracker.create_issue", important: true, state: "waiting", args: { summary: "No metrics on two hosts of the print service", project: "OPS" }, change: { ...tracker, function_title: "Create an issue", target: undefined } },
    { id: "label", title: "Set the label", function: "tracker.add_label", important: false, state: "waiting", args: { issue_key: "charter-value-1", label: "monitoring" }, later: [{ mark: "charter-value-1", arg: "issue_key", whole: true, step: "create", field: "key" }], needs: ["create"], change: { ...tracker, function_title: "Add a label", target: undefined, target_from: "create.key" } },
    { id: "status", title: "Change the status", function: "tracker.move", important: false, state: "waiting", args: { issue_key: "OPS-311", transition_id: "31" }, shown: { transition_id: "In progress" }, change: { ...tracker, function_title: "Change the status" } },
    { id: "tell", title: "Write to the channel", function: "chat.send", important: false, needs: ["status"], state: "waiting", args: { text: "We took OPS-311: without metrics nobody can say what is wrong with the hosts.\nThe next word is in an hour." } },
  ];
  const preview = async (ids: string[]) => {
    await new Promise((r) => setTimeout(r, 120));
    const gone = steps[2].state === "waiting" && !ids.includes("create");
    return steps.map((s): ChangeStep => {
      if (s.state !== "waiting") return s;
      if (!ids.includes(s.id)) return { ...s, state: "declined", reason: s.id !== "create" && gone ? "important" : "person", detail: gone ? "create" : "" };
      if (gone) return { ...s, state: "declined", reason: "important", detail: "create" };
      if (s.needs?.some((n) => !ids.includes(n))) return { ...s, state: "declined", reason: "needs", detail: "status" };
      return s;
    });
  };
  const wait = { id: "w1", run_id: "r1", fingerprint: "f", deadline: "2026-12-28T09:15:00Z", action: {}, steps };
  return (
    <main className="mx-auto max-w-[680px] space-y-6 p-4 sm:p-8">
      <Steps wait={wait} preview={preview} onAnswer={async (yes, ids) => void (document.title = yes ? `yes ${ids?.join(" ")}` : "no")} />
      <Steps wait={wait} why="Someone else has to answer this" onAnswer={async () => {}} />
      <div className="rounded-xl border bg-card px-4 py-3">
        <StepsDone
          steps={[
            { ...steps[0] },
            { ...steps[3], state: "unknown" },
            { ...steps[4], state: "refused", detail: "Tracker answered: no such transition" },
            { ...steps[5], state: "skipped", reason: "needs", detail: "status" },
            { ...steps[1], state: "declined", reason: "person", detail: "" },
          ]}
        />
      </div>
    </main>
  );
}

export default function Kit() {
  if (new URLSearchParams(location.search).get("kit") === "steps") return <LazyMotion features={domMax}><StepsKit /></LazyMotion>;
  // ?kit=publish: the systems in the confirmation of a publication on made-up data
  if (new URLSearchParams(location.search).get("kit") === "publish")
    return (
      <main className="mx-auto max-w-2xl p-4 sm:p-8">
        <div className="rounded-xl border bg-popover px-4 py-4 shadow-floating">
          <h3 className="text-body font-semibold">Move to "Published"</h3>
          <PublishIntegrations items={publishSystems} />
        </div>
      </main>
    );
  // ?kit=systems: the systems of an agent with their canaries on made-up data
  if (new URLSearchParams(location.search).get("kit") === "systems")
    return (
      <main className="mx-auto max-w-3xl p-4 sm:p-8">
        <Integrations items={kitSystems} actions={{ connect: noop, agree: noop, disconnect: noop, recheck: noop }} />
      </main>
    );
  // ?kit=connect: the connections of an agent to systems of the installation, in every state; the first one
  // goes through both steps, the key "wrong-key" is refused
  if (new URLSearchParams(location.search).get("kit") === "connect")
    return (
      <LazyMotion features={domMax}>
        <ConnectKit />
      </LazyMotion>
    );
  // ?kit=agents: the mockup of the section Agents (spec 012) on made-up data
  if (new URLSearchParams(location.search).get("kit") === "agents")
    return (
      <Suspense>
        <LazyMotion features={domMax}>
          <AgentsProto />
        </LazyMotion>
      </Suspense>
    );
  // ?kit=journal: the prototype of the Journal screen (spec 004) on its own page
  if (new URLSearchParams(location.search).get("kit") === "journal")
    return (
      <Suspense>
        <JournalProto />
      </Suspense>
    );
  return (
    <LazyMotion features={domMax}>
      <ToastStackProvider>
        <KitBody />
        <ToastStack />
      </ToastStackProvider>
    </LazyMotion>
  );
}

function KitBody() {
  const [dark, setDark] = useState(() => document.documentElement.classList.contains("dark"));
  const [mode, setMode] = useState("auto");
  const [model, setModel] = useState("reasoning");
  const [notify, setNotify] = useState(true);
  const [agree, setAgree] = useState(false);
  const { toast } = useToastStack();

  const toggleTheme = () => {
    document.documentElement.classList.toggle("dark");
    setDark(!dark);
  };

  return (
    <main className="mx-auto max-w-5xl space-y-6 p-8">
      <header className="flex items-center justify-between">
        <h1 className="text-headline font-semibold">Базовые компоненты</h1>
        <Button variant="secondary" size="sm" onClick={toggleTheme}>
          {dark ? "Светлая тема" : "Темная тема"}
        </Button>
      </header>

      <Section title="Кнопки">
        <Button>Подтвердить заявку</Button>
        <Button variant="secondary">Черновик</Button>
        <Button variant="ghost">Отмена</Button>
        <Button variant="danger">Остановить агента</Button>
        <Button loading>Сохраняю</Button>
        <Button size="sm" variant="secondary">
          <Pencil size={14} /> Править
        </Button>
      </Section>

      <Section title="Переключатели">
        <Switch label="Уведомлять в Mattermost" checked={notify} onCheckedChange={setNotify} />
        <Checkbox label="Агент может писать в Jira" description="Только комментарии" checked={agree} onCheckedChange={(v) => setAgree(v === true)} />
        <SegmentedControl
          label="Режим"
          value={mode}
          onValueChange={setMode}
          options={[
            { value: "auto", label: "Сам" },
            { value: "ask", label: "Спрашивать" },
            { value: "shadow", label: "Тень" },
          ]}
        />
        <ToggleGroup label="Стиль текста" type="multiple">
          <ToggleGroupItem value="b" label="Жирный">
            <Bold size={16} />
          </ToggleGroupItem>
          <ToggleGroupItem value="i" label="Курсив">
            <Italic size={16} />
          </ToggleGroupItem>
          <ToggleGroupItem value="u" label="Подчеркнутый">
            <Underline size={16} />
          </ToggleGroupItem>
        </ToggleGroup>
      </Section>

      <Section title="Меню и выбор">
        <DropdownMenu
          label="Действия"
          items={[
            { label: "Переименовать", icon: <Pencil size={14} /> },
            { label: "Подписаться", icon: <Bell size={14} /> },
            { label: "Удалить черновик", icon: <Trash2 size={14} />, destructive: true, separatorBefore: true },
          ]}
        />
        <div className="w-64">
          <Select
            label="Модель"
            value={model}
            onValueChange={setModel}
            options={[
              { value: "reasoning", label: "reasoning-light" },
              { value: "fast", label: "fast" },
              { value: "large", label: "large", disabled: true },
            ]}
          />
        </div>
        <Popover>
          <PopoverTrigger asChild>
            <Button variant="secondary">Поповер</Button>
          </PopoverTrigger>
          <PopoverContent>
            <p className="max-w-56 text-item">Значение пришло из беседы "Первый разговор", 11:10.</p>
          </PopoverContent>
        </Popover>
        <Tooltip content="Откроет бриф">
          <Button variant="ghost">Наведи</Button>
        </Tooltip>
      </Section>

      <Section title="Поля">
        <div className="grid w-full items-start gap-4 sm:grid-cols-2">
          <Input label="Название агента" placeholder="Разбор алертов" />
          <Input label="Канал" defaultValue="#alerts" error="Канал не найден" />
          <div className="sm:col-span-2">
            <Textarea label="Зачем агент" description="Своими словами, пара предложений" />
          </div>
        </div>
      </Section>

      <Section title="Вкладки">
        <Tabs defaultValue="brief" className="w-full">
          <TabsList>
            <TabsTrigger value="brief">Бриф</TabsTrigger>
            <TabsTrigger value="package">Пакет</TabsTrigger>
            <TabsTrigger value="eval">Проверка</TabsTrigger>
          </TabsList>
          <TabsContent value="brief">
            <p className="pt-3 text-item text-muted-foreground">Что агент должен делать.</p>
          </TabsContent>
          <TabsContent value="package">
            <p className="pt-3 text-item text-muted-foreground">agent.yml и промпты.</p>
          </TabsContent>
          <TabsContent value="eval">
            <p className="pt-3 text-item text-muted-foreground">Набор проверки.</p>
          </TabsContent>
        </Tabs>
      </Section>

      <Section title="Диалог и тосты">
        <Dialog>
          <DialogTrigger asChild>
            <Button variant="secondary">Открыть диалог</Button>
          </DialogTrigger>
          <DialogContent title="Подтвердить заявку?" description="Билдер заведет эпик и перейдет к описанию агента.">
            <div className="flex justify-end gap-2 pt-4">
              <DialogClose asChild>
                <Button variant="ghost">Отмена</Button>
              </DialogClose>
              <DialogClose asChild>
                <Button>Подтвердить</Button>
              </DialogClose>
            </div>
          </DialogContent>
        </Dialog>
        <Button variant="secondary" onClick={() => toast({ type: "success", title: "Заявка подтверждена", description: "Эпик заведен" })}>
          Тост: успех
        </Button>
        <Button variant="secondary" onClick={() => toast({ type: "error", title: "Не удалось сохранить", description: "Поле изменили в другой беседе" })}>
          Тост: ошибка
        </Button>
      </Section>

      <KitBlocks Section={Section} />
    </main>
  );
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  return (
    <section className="rounded-xl border bg-card p-5 shadow-panel">
      <h2 className="mb-4 text-ui font-medium text-muted-foreground">{title}</h2>
      <div className="flex flex-wrap items-center gap-3">{children}</div>
    </section>
  );
}
