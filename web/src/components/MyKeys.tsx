import { useEffect, useMemo, useState } from "react";
import { linkActionsOf, Systems } from "./agents/Systems";
import { useT } from "@/i18n";
import { mySystems, type SystemItem } from "@/lib/api";

// what was shown last: the profile opens with it at once, the core replaces it quietly
let shown: SystemItem[] | undefined;
const read = () =>
  mySystems().then(
    (r) => (shown = r.items),
    () => shown ?? [], // a session of a token has no keys, and an old core no such route
  );
void read();

// MyKeys are the keys agents read links of the person with (028), whatever the conversation. Without a system whose
// links are read here there is nothing to show.
export default function MyKeys() {
  const u = useT().links;
  const [items, setItems] = useState(shown);
  const refresh = useMemo(() => () => void read().then(setItems), []);
  useEffect(refresh, [refresh]);
  const actions = useMemo(() => linkActionsOf(refresh), [refresh]);
  if (!items?.length) return null;
  return (
    <section>
      <h3 className="mb-1 text-[12px] font-semibold uppercase tracking-wider text-faint">{u.title}</h3>
      <p className="mb-3 text-[13px] text-faint">{u.intro}</p>
      <div className="overflow-hidden rounded-xl border">
        <Systems bare links items={items} actions={actions} />
      </div>
    </section>
  );
}
