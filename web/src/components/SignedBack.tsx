import { useEffect, useState } from "react";
import { CircleAlert, CircleCheck } from "lucide-react";
import { useT } from "@/i18n";
import { signInState } from "@/lib/sign-in";

// SignedBack is all the tab shows that comes back from the page of a service: the person goes on where they were, and that
// is another tab.
export default function SignedBack() {
  const u = useT().signIn;
  const q = new URLSearchParams(location.search);
  const id = q.get("sign_in");
  const [word, setWord] = useState<string | undefined>(id ? undefined : (q.get("sign_in_error") ?? "server"));
  useEffect(() => {
    // the address says what happened to nobody else
    history.replaceState(null, "", location.pathname);
    if (!id) return;
    signInState(id).then(
      (s) => setWord(s.state === "ready" || s.state === "used" ? "ok" : s.state === "failed" ? (s.error ?? "server") : "sign_in_expired"),
      () => setWord("ok"), // it was handed in; the other tab knows more
    );
  }, [id]);
  if (!word) return null;
  const ok = word === "ok";
  return (
    <main className="grid min-h-dvh place-items-center bg-background px-6">
      <div className="max-w-sm space-y-2 text-center">
        {ok ? <CircleCheck size={28} className="mx-auto text-success" aria-hidden /> : <CircleAlert size={28} className="mx-auto text-warning" aria-hidden />}
        <h1 className="text-title font-semibold">{ok ? u.done : u.notDone}</h1>
        <p className="text-body text-muted-foreground">{ok ? u.doneText : (u.back[word] ?? u.back.server)}</p>
      </div>
    </main>
  );
}
