import { useAction } from "@groot/shell/lib/feedback";
import { gw, keys } from "./api";

/**
 * Turn body storage on or off for a key (ADR-0028). Storing bodies keeps
 * prompts and answers on disk, so turning it on asks first; turning it off
 * does not. `name` finds a key's name for the question.
 */
export function useLogBodies(name: (id: string) => string) {
  return useAction(
    ({ id, on }: { id: string; on: boolean }) => gw.setLogBodies(id, on),
    {
      confirm: ({ id, on }) =>
        on
          ? {
              title: `Store bodies for ${name(id)}?`,
              description:
                "Every prompt and answer sent with this key is saved in the gateway's database, up to 256 KB each, and kept for the days set in Settings. Anyone with the admin token can read them.",
              confirmLabel: "Store bodies",
            }
          : null,
      success: (_, { id, on }) =>
        on
          ? `Storing bodies for ${name(id)}`
          : `No longer storing bodies for ${name(id)}`,
      errorTitle: "Could not change the key",
      fallback: "Unable to change the key",
      invalidate: [keys.keys],
    },
  );
}
