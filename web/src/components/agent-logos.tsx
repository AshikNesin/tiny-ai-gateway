import type { ComponentType } from "react";
import { cn } from "@groot/ui/lib/utils";

/** Anything the agent grid can draw as a tile icon: a logo below, or a lucide icon. */
export type AgentIcon = ComponentType<{ className?: string }>;

/**
 * The agents' official logos, as SVG files in web/public/agents/ (sources
 * in ADR-0030). They are files, not inline components, because one (Hermes)
 * is a 116 KB drawing that would weigh down every page; a file is loaded
 * only when its tile shows, and then cached.
 *
 * A one-colour logo is used as a CSS mask over a box filled with the text
 * colour, so it follows the light and dark themes like an icon font. A logo
 * whose colour is part of the brand (Claude's orange) is shown as it is.
 */
function logo(id: string, colored = false): AgentIcon {
  const url = `${import.meta.env.BASE_URL}agents/${id}.svg`;
  if (colored) {
    return ({ className }) => <img src={url} alt="" aria-hidden className={cn("size-5 object-contain", className)} />;
  }
  return ({ className }) => (
    <span
      aria-hidden
      className={cn("inline-block size-5 bg-current", className)}
      style={{
        maskImage: `url(${url})`,
        maskSize: "contain",
        maskRepeat: "no-repeat",
        maskPosition: "center",
      }}
    />
  );
}

export const ClaudeCodeLogo = logo("claude-code", true);
export const PiLogo = logo("pi");
export const OpenCodeLogo = logo("opencode");
export const KiloCodeLogo = logo("kilo-code");
export const HermesLogo = logo("hermes");
export const CopilotLogo = logo("copilot");
export const ClineLogo = logo("cline");
export const RooCodeLogo = logo("roo-code");
export const AiderLogo = logo("aider");
export const CodexLogo = logo("codex");
