import { useEffect, useState } from "react";
import { Dialog, DialogContent } from "../arc/dialog/dialog";
import { useT } from "@/i18n";
import { formatSize } from "./Attachment";

// A long text pasted into a message, opened from its chip: given as it is, or by the address of the core once it was sent.
// Only the beginning of a very long one is drawn.

const SHOWN = 100_000;

export function PastedText({ text, src, onClose }: { text?: string; src?: string; onClose: () => void }) {
  const t = useT().attach;
  const [read, setRead] = useState<{ src: string; text?: string }>();
  useEffect(() => {
    if (!src) return;
    const ctl = new AbortController();
    fetch(src, { signal: ctl.signal })
      .then((r) => (r.ok ? r.text() : Promise.reject(new Error(String(r.status)))))
      .then(
        (text) => setRead({ src, text }),
        () => !ctl.signal.aborted && setRead({ src }),
      );
    return () => ctl.abort();
  }, [src]);
  const here = read?.src === src ? read : undefined;
  const whole = text ?? here?.text;
  return (
    <Dialog open={text !== undefined || !!here} onOpenChange={(o) => !o && onClose()}>
      <DialogContent title={t.pasted} closeLabel={t.close} description={whole && whole.length > SHOWN ? t.pastedCut(formatSize(new Blob([whole]).size)) : undefined}>
        {whole === undefined ? (
          <p className="text-ui text-muted-foreground">{t.pastedFailed}</p>
        ) : (
          <pre className="max-h-[60vh] overflow-auto rounded-lg border bg-surface p-3 text-small whitespace-pre-wrap [overflow-wrap:anywhere] dark:bg-background">{whole.slice(0, SHOWN)}</pre>
        )}
      </DialogContent>
    </Dialog>
  );
}
