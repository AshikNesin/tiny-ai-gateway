import { useState, type FormEvent, type ReactNode } from "react";
import { Loader2 } from "lucide-react";
import { Alert, AlertDescription } from "@groot/ui/alert";
import { Button } from "@groot/ui/button";
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@groot/ui/dialog";
import { describeError, toastSuccess } from "@groot/shell/lib/feedback";
import { useQueryClient } from "@tanstack/react-query";
import { configChanged } from "@/lib/api";

/**
 * The dialog every configuration editor uses. `save` reads the form and sends
 * it; a refusal (an invalid change, or 409 when someone else changed the
 * configuration first) stays inside the dialog so nothing typed is lost.
 * Enter in a text box saves.
 */
export function ConfigDialog({
  open,
  onOpenChange,
  title,
  description,
  saved,
  save,
  submitLabel = "Save",
  cancelLabel = "Cancel",
  children,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description?: ReactNode;
  /** The success toast. */
  saved: string;
  save: () => Promise<unknown>;
  /** The submit button's text. */
  submitLabel?: string;
  cancelLabel?: string;
  children: ReactNode;
}) {
  const queryClient = useQueryClient();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      await save();
      await Promise.all(configChanged.map((queryKey) => queryClient.invalidateQueries({ queryKey })));
      toastSuccess(saved);
      onOpenChange(false);
    } catch (err) {
      setError(describeError(err, "The gateway did not save it."));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onOpenChange={(o) => {
        if (!o) setError(null);
        onOpenChange(o);
      }}
    >
      <DialogContent size="lg">
        <form onSubmit={(e) => void submit(e)} className="flex min-h-0 flex-col gap-4">
          <DialogHeader>
            <DialogTitle>{title}</DialogTitle>
            {description && <DialogDescription>{description}</DialogDescription>}
          </DialogHeader>
          <DialogBody className="space-y-4">{children}</DialogBody>
          {error && (
            <Alert variant="destructive">
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
              {cancelLabel}
            </Button>
            <Button type="submit" disabled={busy}>
              {busy && <Loader2 className="animate-spin" />}
              {submitLabel}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  );
}

/** Text box value as a number, or undefined when empty. */
export const numberOrUndefined = (v: string) => (v.trim() === "" ? undefined : Number(v));
