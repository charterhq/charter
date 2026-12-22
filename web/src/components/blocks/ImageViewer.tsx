import * as Dialog from "@radix-ui/react-dialog";
import { X } from "lucide-react";
import { useT } from "@/i18n";

// A picture opened over the whole window, as large as it fits; a small one keeps its own size. The page
// behind is dimmed and not blurred: under a blur of the whole screen every frame of an answer being written
// is blurred again, and the graphics card works as long as the picture is open.
export function ImageViewer({ image, onClose }: { image?: { src: string; name: string }; onClose: () => void }) {
  const t = useT();
  return (
    <Dialog.Root open={!!image} onOpenChange={(o) => !o && onClose()}>
      {image && (
        <Dialog.Portal>
          <Dialog.Overlay className="fixed inset-0 z-50 bg-black/85 animate-[fade-in_.12s_ease-out]" />
          <Dialog.Content
            aria-describedby={undefined}
            onClick={(e) => e.target === e.currentTarget && onClose()}
            className="dark fixed inset-0 z-50 flex flex-col items-center gap-3 p-3 text-foreground outline-none animate-[fade-in_.12s_ease-out] sm:px-6 sm:pb-6"
          >
            <div className="flex w-full shrink-0 items-center gap-3">
              <Dialog.Title className="min-w-0 flex-1 truncate text-[13px] text-muted-foreground">{image.name}</Dialog.Title>
              <Dialog.Close
                aria-label={t.attach.close}
                className="grid size-10 shrink-0 place-items-center rounded-full text-muted-foreground transition-colors hover:bg-accent hover:text-foreground"
              >
                <X size={18} aria-hidden />
              </Dialog.Close>
            </div>
            <div className="grid min-h-0 w-full flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[minmax(0,1fr)] place-items-center" onClick={(e) => e.target === e.currentTarget && onClose()}>
              <img src={image.src} alt={image.name} className="block max-h-full max-w-full rounded-lg object-contain" />
            </div>
          </Dialog.Content>
        </Dialog.Portal>
      )}
    </Dialog.Root>
  );
}
