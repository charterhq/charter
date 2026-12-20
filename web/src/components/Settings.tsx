import AuditLog from "./AuditLog";
import Entitlements from "./Entitlements";
import Members from "./Members";
import { Sections } from "./Sections";
import { useT } from "@/i18n";

// Settings are the section of the administrators of an organization: its members, what it allows and
// its audit log.
export default function Settings() {
  const t = useT();
  return (
    <Sections
      width="max-w-4xl"
      parts={[
        { key: "members", label: t.orgs.parts.members, screen: () => <Members /> },
        { key: "limits", label: t.orgs.parts.limits, screen: () => <Entitlements /> },
        { key: "audit", label: t.orgs.parts.audit, screen: () => <AuditLog /> },
      ]}
    />
  );
}
