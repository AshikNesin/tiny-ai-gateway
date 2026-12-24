import type { JsonValue } from "@earendil-works/pi-roam/v1";
import { flowOf } from "@earendil-works/pi-roam/v1/auth";
import type { CredentialFlow } from "@earendil-works/pi-roam/v1/server/auth";
import { type AuthMode, GatewayProvider } from "./contract.ts";
import { messages } from "./messages.ts";

/** Credential stored in Pi Roam Secrets for a tiny-ai-gateway provider. */
export interface StoredGatewayCredential {
	readonly mode: AuthMode;
	readonly key: string;
}

/**
 * Sign-in flow for tiny-ai-gateway:
 *  - `api_key`: prompts for a virtual key (`tgw_...`)
 *  - `keyless`: authenticates via Tailnet identity with no key (ADR-0045)
 */
export function gatewayFlow(): CredentialFlow {
	return {
		flow: flowOf(GatewayProvider),
		methods: [
			{ method: "api_key", label: messages.message("authApiKey") },
			{ method: "keyless", label: messages.message("authKeyless") },
		],
		failures: "own",
		run: async (interaction, { method }) => {
			if (method === "keyless") {
				const credential: JsonValue = { mode: "keyless", key: "" };
				return credential;
			}
			const key = (await interaction.prompt({ type: "secret", message: "Virtual key (tgw_...)" })).trim();
			if (!key) throw new Error("Enter a virtual key (tgw_...), or choose Keyless (Tailnet).");
			const credential: JsonValue = { mode: "api_key", key };
			return credential;
		},
	};
}

/** Parses a credential adopted from `gatewayFlow()` or read from `Secrets`. */
export function parseStoredCredential(value: unknown): StoredGatewayCredential {
	if (typeof value === "object" && value !== null) {
		const record = value as Record<string, unknown>;
		const mode = record.mode === "keyless" ? "keyless" : "api_key";
		const key = typeof record.key === "string" ? record.key.trim() : "";
		return { mode: mode === "keyless" ? "keyless" : "api_key", key: mode === "keyless" ? "" : key };
	}
	return { mode: "api_key", key: "" };
}
