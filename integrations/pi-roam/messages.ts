import { gatewayPlugin } from "./plugin.ts";

/** Every text people read in the tiny-ai-gateway plugin. */
export const messages = gatewayPlugin.messages({
	en: {
		title: "tiny-ai-gateway",
		tickConfigure: "Configure gateway",
		address: "Gateway URL",
		addressPlaceholder: "http://localhost:8080",
		addressHint: "Root URL or /v1 URL (e.g. https://tiny-ai-gateway.tail....ts.net or http://localhost:8080).",
		discovering: "Looking for tiny-ai-gateway on your tailnet…",
		discoveredPick: "Detected gateways",
		discoveredKeyless: (name: string, count: number) =>
			`Found ${name} · Keyless ready (${count} ${count === 1 ? "model" : "models"}). Choose Keyless (Tailnet) below.`,
		discoveredNeedsKey: (name: string) => `Found ${name} · Virtual key required.`,
		discoveredOptionKeyless: (name: string, count: number) => `${name} · Keyless (${count})`,
		discoveredOptionKey: (name: string) => `${name} · Virtual key`,
		checkAddress: "Enter an http:// or https:// gateway URL.",
		finishSignIn: "Choose Virtual key or Keyless (Tailnet) to continue.",
		authApiKey: "Virtual key (tgw_...)",
		authKeyless: "Keyless (Tailnet)",
		authKeyPrompt: "Virtual key (tgw_...)",
		authKeyEmpty: "Enter a virtual key, or choose Keyless (Tailnet).",
		statusApiKey: "Connected · Virtual key",
		statusKeyless: "Connected · Keyless (Tailnet)",
		signInAgain: "Change key or auth mode",
		saveUrl: "Save URL",
		noAttempt: "Sign in with a virtual key or Keyless (Tailnet) before creating this provider.",
		notFound: "This tiny-ai-gateway provider has no saved configuration.",
		invalidUrl: "Gateway URL must start with http:// or https://.",
		modelsLoadFailed: "Could not list models from tiny-ai-gateway.",
		refreshFailed: "Couldn't refresh models from tiny-ai-gateway.",
		missingKey: "Virtual key is missing; sign in again.",
		keylessNotice: "Keyless mode sends no Authorization header; use it on the gateway's Tailnet listener.",
	},
});
