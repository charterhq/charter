import { Building2 } from "lucide-react";
import { EmptyState } from "./arc/empty-state/empty-state";
import { useT } from "@/i18n";
import { orgHref, useOrgs } from "@/lib/org";

// NoOrganization is what a person sees who is a member of no organization of the installation, or opened
// the address of one they are not in: whom to ask, and the organizations they are in, if any.
export function NoOrganization() {
  const t = useT();
  const { orgs } = useOrgs();
  return (
    <main className="grid flex-1 place-items-center p-4">
      <EmptyState
        icon={<Building2 size={20} />}
        title={orgs.length ? t.orgs.none.otherTitle : t.orgs.none.title}
        description={orgs.length ? t.orgs.none.otherHint : t.orgs.none.hint}
        action={
          orgs.length ? (
            <div className="flex flex-wrap justify-center gap-2">
              {orgs.map((o) => (
                <a key={o.id} href={orgHref(o.slug)} className="rounded-md border px-3 py-1.5 text-[14px] hover:border-border-strong">
                  {o.name}
                </a>
              ))}
            </div>
          ) : undefined
        }
      />
    </main>
  );
}
