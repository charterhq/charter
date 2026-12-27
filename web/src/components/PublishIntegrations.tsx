import { Plug } from "lucide-react";
import { useT } from "@/i18n";
import type { PublishIntegration } from "@/lib/api";
import { Rights } from "./agents/Integrations";

// PublishIntegrations is the part of the confirmation of a publication about the systems the agent will read
// with the owner's key (019): the domain, what it may read said from the operations, who sees it, and the
// first elements of the owner's own data the core read just now – the person checks it is their system.
export function PublishIntegrations({ items }: { items: PublishIntegration[] }) {
  const t = useT();
  const u = t.integrations;
  const c = t.canvas;
  if (!items.length) return null;
  return (
    <section className="mt-3 space-y-2" aria-label={c.publishSystems}>
      <h4 className="text-ui font-medium text-muted-foreground">{c.publishSystems}</h4>
      <ul className="space-y-2">
        {items.map((it) => (
          <li key={it.name} className="space-y-2.5 rounded-lg border bg-card px-3.5 py-3">
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
              <Plug size={16} className="shrink-0 text-muted-foreground" aria-hidden />
              <span className="text-item font-medium">{it.title}</span>
              <span className="text-ui text-muted-foreground">{it.domain}</span>
            </div>
            <Rights rights={it.rights} exact={it.kind === "system"} />
            <p className="text-small text-muted-foreground">{it.visible_to.length ? u.visibleTo(it.visible_to.join(", ")) : u.visibleNobody}</p>
            {it.samples.map((s) => (
              <figure key={s.function} className="space-y-1">
                <figcaption className="text-ui font-medium">{c.publishSample(it.domain)}</figcaption>
                <pre className="max-h-48 overflow-auto rounded-md border bg-muted/40 px-3 py-2 font-mono text-small leading-relaxed [overflow-wrap:anywhere] whitespace-pre-wrap">
                  {s.data}
                </pre>
                {s.records === 0 && <p className="text-small text-muted-foreground">{c.publishSampleEmpty}</p>}
                {!!s.missing?.length && <p className="text-small text-warning">{c.publishSampleMissing(s.missing.join(", "))}</p>}
                <p className="text-small text-faint">{s.cut ? c.publishSampleCut(s.function) : c.publishSampleOf(s.function)}</p>
              </figure>
            ))}
          </li>
        ))}
      </ul>
    </section>
  );
}
