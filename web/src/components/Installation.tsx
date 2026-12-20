import Accounts from "./Accounts";
import Organizations from "./Organizations";
import { Sections } from "./Sections";
import { useT } from "@/i18n";

// Installation is the section of the operator: the accounts and the organizations of the installation.
export default function Installation() {
  const t = useT();
  return (
    <Sections
      width="max-w-6xl"
      parts={[
        { key: "accounts", label: t.orgs.parts.accounts, screen: () => <Accounts /> },
        { key: "organizations", label: t.orgs.parts.organizations, screen: () => <Organizations /> },
      ]}
    />
  );
}
