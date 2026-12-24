import { Bot } from "lucide-react";
import {
  AiderLogo,
  ClaudeCodeLogo,
  ClineLogo,
  CodexLogo,
  CopilotLogo,
  HermesLogo,
  KiloCodeLogo,
  OpenCodeLogo,
  PiLogo,
  RooCodeLogo,
  type AgentIcon,
} from "@/components/agent-logos";

/** What every snippet is filled in with. */
export interface AgentContext {
  /** The gateway's origin, such as https://gw.example.com (no trailing slash). */
  base: string;
  /** A gateway key, or a placeholder when none was pasted. */
  key: string;
  /** A model name the gateway accepts: a route, a model, or provider/model. */
  model: string;
  /** True when the selected endpoint is the tailnet listener. */
  viaTailnet: boolean;
  /** True when keyless tailnet access is enabled on the selected endpoint. */
  keyless: boolean;
}

/** One numbered step: what to do, and usually something to paste. */
export interface AgentStep {
  title: string;
  body?: string;
  snippet?: { label: string; text: string };
  link?: { label: string; href: string };
}

export interface Agent {
  id: string;
  name: string;
  /** Optional short tag shown on the tile (e.g. "Extension", "Plugin"). */
  badge?: string;
  icon: AgentIcon;
  steps: (c: AgentContext) => AgentStep[];
}

/** The provider name the snippets register the gateway under, in agents that ask for one. */
const ID = "tiny-aigw";

const json = (v: unknown) => JSON.stringify(v, null, 2);

/** The part after the last slash: a model name without its provider, for agents that split on "/". */
const shortName = (model: string) => model.split("/").pop() || model;

/** Cline and Roo Code share the same "OpenAI Compatible" settings form. */
function openAICompatibleForm(c: AgentContext, docs: string): AgentStep[] {
  return [
    {
      title: "Open the provider settings",
      body: "Click the gear icon in the extension's panel and set API Provider to \"OpenAI Compatible\".",
    },
    {
      title: "Fill in the fields",
      snippet: {
        label: "Settings",
        text: `Base URL: ${c.base}/v1\nAPI Key:  ${c.key}\nModel ID: ${c.model}`,
      },
      body: "Set the context window and image support under the model's options if the defaults do not match.",
      link: { label: "Docs", href: docs },
    },
  ];
}

/**
 * Setup steps per agent, in the order the picker shows them. Each entry is
 * plain data: adding an agent means adding one object here.
 *
 * Formats were checked against each agent's docs on 2026-12-12. When one
 * changes, fix its entry here; the docs link in each entry is the source.
 */
export const AGENTS: Agent[] = [
  {
    id: "claude-code",
    name: "Claude Code",
    icon: ClaudeCodeLogo,
    steps: (c) => [
      {
        title: "Open settings.json",
        body: "Claude Code's settings file: ~/.claude/settings.json (on Windows, %USERPROFILE%\\.claude\\settings.json). Create it if it is not there yet.",
        link: { label: "Claude Code settings docs", href: "https://code.claude.com/docs/en/llm-gateway-connect" },
      },
      {
        title: "Paste or merge in the config",
        body: "If the file already has settings, merge these keys in rather than replacing what is there. Claude Code speaks the Anthropic format, so the base URL has no /v1. The Opus, Sonnet and Haiku slots all point at your model; change them one by one if you want different models.",
        snippet: {
          label: "settings.json",
          text: json({
            env: {
              ANTHROPIC_BASE_URL: c.base,
              ANTHROPIC_AUTH_TOKEN: c.key,
              ANTHROPIC_MODEL: c.model,
              ANTHROPIC_DEFAULT_OPUS_MODEL: c.model,
              ANTHROPIC_DEFAULT_SONNET_MODEL: c.model,
              ANTHROPIC_DEFAULT_HAIKU_MODEL: c.model,
            },
          }),
        },
      },
      {
        title: "Check it",
        body: "Start claude and run /status: the \"Anthropic base URL\" line should show the gateway. A non-Claude model works best effort; if its provider refuses unknown fields, add \"CLAUDE_CODE_DISABLE_EXPERIMENTAL_BETAS\": \"1\" to env.",
      },
    ],
  },
  {
    id: "pi",
    name: "Pi CLI",
    badge: "Extension",
    icon: PiLogo,
    steps: (c) => [
      {
        title: "Install the extension",
        body: "Registers tiny-ai-gateway as a native Pi provider and lists every model automatically with its context window, thinking levels, image support, and price.",
        snippet: { label: "Terminal", text: "pi install git:github.com/AshikNesin/tiny-ai-gateway" },
        link: {
          label: "Extension README",
          href: "https://github.com/AshikNesin/tiny-ai-gateway/tree/main/integrations/pi",
        },
      },
      {
        title: c.keyless ? "Connect (auto-discovered, keyless)" : "Connect to the gateway",
        body: c.keyless
          ? `Run /login tiny-ai-gateway inside Pi — it auto-discovers ${c.base} on your tailnet. Press Enter for the URL and leave the key blank for keyless Tailnet access. For scripts or pi -p, export the URL:`
          : `Run /login tiny-ai-gateway inside Pi (it auto-discovers ${c.base} on your tailnet or localhost), or set these in your shell:`,
        snippet: {
          label: "Terminal",
          text: c.keyless
            ? `export TINY_AIGW_BASE_URL=${c.base}`
            : `export TINY_AIGW_BASE_URL=${c.base}\nexport TINY_AIGW_API_KEY=${c.key}`,
        },
      },
      {
        title: "Pick a model",
        body: "Run /model inside Pi and type tiny-ai-gateway, or launch directly with a model:",
        snippet: { label: "Terminal", text: `pi --model tiny-ai-gateway/${c.model}` },
      },
    ],
  },
  {
    id: "pi-roam",
    name: "Pi Roam",
    badge: "Plugin",
    icon: PiLogo,
    steps: (c) => [
      {
        title: "Install the Pi Roam plugin",
        body: "Pi Roam's built-in Compatible endpoint does not call GET /v1/models (so it shows \"No models available\" until you add models by hand). This plugin implements Pi Roam's native ModelProvider interface and discovers all models automatically.",
        snippet: { label: "Terminal", text: "pi-roam plugin install git:github.com/AshikNesin/tiny-ai-gateway" },
        link: {
          label: "Plugin README",
          href: "https://github.com/AshikNesin/tiny-ai-gateway/tree/main/integrations/pi-roam",
        },
      },
      {
        title: c.keyless ? "Add tiny-ai-gateway (auto-discovered, keyless)" : "Add tiny-ai-gateway in Settings",
        body: c.keyless
          ? `Open Global → Settings → + New → Model provider → tiny-ai-gateway. The plugin auto-discovers ${c.base} on your tailnet and prefills the URL — click Keyless (Tailnet) and then Make.`
          : `Open Global → Settings → + New → Model provider → tiny-ai-gateway. The plugin auto-discovers ${c.base} if reachable, or paste these values and choose Virtual key:`,
        ...(c.keyless
          ? {}
          : {
              snippet: {
                label: "Provider settings",
                text: `Gateway URL: ${c.base}\nVirtual key: ${c.key}`,
              },
            }),
      },
      {
        title: "Use your models",
        body: "All routes and models appear immediately on the Connected screen with limits, thinking, and pricing, and refresh automatically every 4 hours (or via Refresh models in Settings).",
      },
    ],
  },
  {
    id: "opencode",
    name: "OpenCode",
    icon: OpenCodeLogo,
    steps: (c) => {
      const alias = shortName(c.model);
      return [
        {
          title: "Open opencode.json",
          body: "The global config is ~/.config/opencode/opencode.json; an opencode.json in a project applies to that project only. Create it if it is not there yet.",
          link: { label: "OpenCode providers docs", href: "https://opencode.ai/docs/providers/" },
        },
        {
          title: "Add the gateway as a provider",
          body: `Merge this in. Each key under models is the name you pick in OpenCode; modelID is what the gateway receives. Add one per route or model.`,
          snippet: {
            label: "opencode.json",
            text: json({
              $schema: "https://opencode.ai/config.json",
              model: `${ID}/${alias}`,
              providers: {
                [ID]: {
                  name: "tiny-ai-gateway",
                  package: "@opencode/ai/providers/openai-compatible",
                  settings: { baseURL: `${c.base}/v1`, apiKey: c.key },
                  models: { [alias]: { modelID: c.model } },
                },
              },
            }),
          },
        },
        { title: "Check it", body: `Start opencode and run /models: ${ID}/${alias} should be listed.` },
      ];
    },
  },
  {
    id: "kilo-code",
    name: "Kilo Code",
    icon: KiloCodeLogo,
    steps: (c) => [
      {
        title: "Add a custom provider",
        body: "In Kilo Code, open Settings (gear icon), go to the Providers tab and click \"Custom provider\" at the bottom.",
        link: { label: "Kilo Code docs", href: "https://kilo.ai/docs/ai-providers/openai-compatible" },
      },
      {
        title: "Fill in the fields",
        body: "Kilo reads the model list from the gateway's /v1/models; type a name by hand if yours is not there.",
        snippet: {
          label: "Custom provider",
          text: `Provider ID:  ${ID}\nDisplay name: tiny-ai-gateway\nProvider API: OpenAI Compatible\nBase URL:     ${c.base}/v1\nAPI key:      ${c.key}\nModel:        ${c.model}`,
        },
      },
    ],
  },
  {
    id: "hermes",
    name: "Hermes",
    icon: HermesLogo,
    steps: (c) => [
      {
        title: "Run the setup, or edit the config",
        body: "Run hermes model and pick \"Custom endpoint\", then enter the values below. Or put them in ~/.hermes/config.yaml yourself.",
        link: { label: "Hermes providers docs", href: "https://hermes-agent.nousresearch.com/docs/integrations/providers" },
      },
      {
        title: "Paste or merge in the config",
        snippet: {
          label: "config.yaml",
          text: `model:\n  default: ${c.model}\n  provider: custom\n  base_url: ${c.base}/v1\n  api_key: ${c.key}`,
        },
      },
    ],
  },
  {
    id: "copilot",
    name: "GitHub Copilot",
    icon: CopilotLogo,
    steps: (c) => [
      {
        title: "Add a custom endpoint",
        body: "In VS Code, run \"Chat: Manage Language Models\" from the command palette, click Add Models, then Custom Endpoint. Enter a name and your gateway key when asked; VS Code then opens chatLanguageModels.json.",
        link: {
          label: "VS Code custom endpoint docs",
          href: "https://code.visualstudio.com/docs/agent-customization/model-providers",
        },
      },
      {
        title: "Set the endpoint and model",
        body: "Make the new entry look like this, keeping the apiKey VS Code wrote. Agent mode needs toolCalling. Copilot uses these models for chat, not for inline completions.",
        snippet: {
          label: "chatLanguageModels.json",
          text: json([
            {
              name: "tiny-ai-gateway",
              vendor: "customendpoint",
              apiKey: "${input:tinyAigwKey}",
              apiType: "chat-completions",
              models: [
                {
                  id: c.model,
                  name: `${c.model} (gateway)`,
                  url: `${c.base}/v1/chat/completions`,
                  toolCalling: true,
                  vision: true,
                },
              ],
            },
          ]),
        },
      },
    ],
  },
  {
    id: "cline",
    name: "Cline",
    icon: ClineLogo,
    steps: (c) => openAICompatibleForm(c, "https://docs.cline.bot/provider-config/openai-compatible"),
  },
  {
    id: "roo-code",
    name: "Roo Code",
    icon: RooCodeLogo,
    steps: (c) =>
      openAICompatibleForm(c, "https://roocodeinc.github.io/Roo-Code/providers/openai-compatible/"),
  },
  {
    id: "aider",
    name: "Aider",
    icon: AiderLogo,
    steps: (c) => [
      {
        title: "Set the gateway in your shell",
        body: "Aider's openai/ prefix means \"an OpenAI-compatible server\"; Aider strips it and sends the rest to the gateway. Expect a warning about an unknown model: it only means Aider has no context size for it.",
        snippet: {
          label: "Terminal",
          text: `export OPENAI_API_BASE=${c.base}/v1\nexport OPENAI_API_KEY=${c.key}\naider --model openai/${c.model}`,
        },
        link: { label: "Aider docs", href: "https://aider.chat/docs/llms/openai-compat.html" },
      },
      {
        title: "Or keep it in .aider.conf.yml",
        body: "In your home folder or the repository.",
        snippet: {
          label: ".aider.conf.yml",
          text: `openai-api-base: ${c.base}/v1\nopenai-api-key: ${c.key}\nmodel: openai/${c.model}`,
        },
      },
    ],
  },
  {
    id: "codex",
    name: "Codex CLI",
    icon: CodexLogo,
    steps: () => [
      {
        title: "Not supported yet",
        body: "Codex only speaks the OpenAI Responses API (POST /v1/responses), and the gateway serves Chat Completions and Anthropic Messages, not Responses. Pointing Codex here fails with a 404. See ADR-0029.",
        link: { label: "Codex config docs", href: "https://developers.openai.com/codex/config-reference" },
      },
    ],
  },
  {
    id: "other",
    name: "Other",
    icon: Bot,
    steps: (c) => [
      {
        title: "Use the gateway as an OpenAI-compatible endpoint",
        body: "Most apps ask for a base URL, an API key and a model. Use these. The gateway lists its models at /v1/models.",
        snippet: {
          label: "OpenAI-compatible",
          text: `Base URL: ${c.base}/v1\nAPI key:  ${c.key}\nModel:    ${c.model}`,
        },
      },
      {
        title: "Or as an Anthropic-compatible endpoint",
        body: "Apps built on the Anthropic SDK take the base URL without /v1.",
        snippet: {
          label: "Anthropic-compatible",
          text: `ANTHROPIC_BASE_URL=${c.base}\nANTHROPIC_API_KEY=${c.key}`,
        },
      },
      {
        title: "Check it from a terminal",
        snippet: {
          label: "curl",
          text: c.keyless
            ? `curl ${c.base}/v1/chat/completions \\\n  -H "Content-Type: application/json" \\\n  -d '{"model": "${c.model}", "messages": [{"role": "user", "content": "Hello"}]}'`
            : `curl ${c.base}/v1/chat/completions \\\n  -H "Authorization: Bearer ${c.key}" \\\n  -H "Content-Type: application/json" \\\n  -d '{"model": "${c.model}", "messages": [{"role": "user", "content": "Hello"}]}'`,
        },
      },
    ],
  },
];
