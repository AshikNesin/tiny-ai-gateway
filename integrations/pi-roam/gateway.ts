/**
 * Pure tiny-ai-gateway client logic: URL normalization, GET /v1/models fetching,
 * and mapping gateway model metadata into pi-ai Model definitions.
 *
 * Mirrors integrations/pi/gateway.ts so pi CLI and Pi Roam behave identically.
 */

import type { Api, Model } from "@earendil-works/pi-roam/v1";
import type { ProviderTypeId } from "@earendil-works/pi-roam/v1/providers";

export const PROVIDER_TYPE = "tiny-ai-gateway" as ProviderTypeId;
export const PROVIDER_NAME = "tiny-ai-gateway";
export const DEFAULT_BASE_URL = "http://localhost:8080";
export const URL_ENV_KEY = "TINY_AIGW_BASE_URL";

/**
 * Placeholder pi-ai's OpenAI and Anthropic clients accept as "a key is set"
 * when header-owned auth is used. Paired with keylessHeaders so no auth header
 * is sent over the Tailnet (ADR-0045).
 */
export const KEYLESS_PLACEHOLDER_KEY = "unused";

/** Header values of null make pi-ai drop the auth headers derived from apiKey. */
export const keylessHeaders: Record<string, null> = { Authorization: null, "x-api-key": null };

/** One entry returned by tiny-ai-gateway's GET /v1/models (ADR-0041). */
export interface GatewayModel {
	readonly id: string;
	readonly owned_by?: string;
	readonly format?: "openai" | "anthropic" | "gemini" | string;
	readonly upstream?: string;
	readonly context_length?: number;
	readonly max_output_tokens?: number;
	readonly reasoning?: boolean;
	readonly input_modalities?: readonly string[];
	readonly pricing?: {
		readonly input: number;
		readonly output: number;
		readonly cache_read: number;
		readonly cache_write: number;
	};
}

/** True when `raw` is a valid http:// or https:// URL with a host. */
export function isHttpAddress(raw: string): boolean {
	try {
		const url = new URL(raw.trim());
		return (url.protocol === "http:" || url.protocol === "https:") && url.host.length > 0;
	} catch {
		return false;
	}
}

/** The host of `raw` when it is a valid http(s) URL; undefined otherwise. */
export function hostOf(raw: string): string | undefined {
	if (!isHttpAddress(raw)) return undefined;
	return new URL(raw.trim()).host || undefined;
}

/**
 * Normalizes a gateway URL to its root: no trailing slash and no `/v1` suffix,
 * so `https://gw.ts.net/v1/` and `https://gw.ts.net` mean the same thing.
 */
export function normalizeBaseUrl(raw: string): string {
	let url = raw.trim();
	url = url.replace(/\/+$/, "");
	url = url.replace(/\/v1$/i, "");
	return url;
}

/** Fetches GET /v1/models from tiny-ai-gateway. Sends no auth header when apiKey is empty (keyless Tailnet). */
export async function fetchGatewayModels(
	config: { readonly baseUrl: string; readonly apiKey: string },
	signal?: AbortSignal,
	fetchImpl: typeof fetch = fetch,
): Promise<GatewayModel[]> {
	const url = `${config.baseUrl}/v1/models`;
	let response: Response;
	try {
		const headers: Record<string, string> = { accept: "application/json" };
		if (config.apiKey) headers.authorization = `Bearer ${config.apiKey}`;
		response = await fetchImpl(url, { headers, signal });
	} catch (error) {
		if (signal?.aborted) throw error;
		throw new Error(`Could not reach tiny-ai-gateway at ${config.baseUrl}: ${String(error)}`);
	}
	if (response.status === 401 || response.status === 403) {
		throw new Error(
			`tiny-ai-gateway at ${config.baseUrl} rejected the credentials (${response.status}). Check your virtual key (tgw_...) or Tailnet keyless settings.`,
		);
	}
	if (!response.ok) {
		throw new Error(`tiny-ai-gateway at ${config.baseUrl} answered ${response.status} to GET /v1/models.`);
	}
	const body = (await response.json()) as { data?: unknown };
	if (!body || !Array.isArray(body.data)) {
		throw new Error(`${url} did not return a model list. Is ${config.baseUrl} a tiny-ai-gateway?`);
	}
	return body.data.filter(
		(m): m is GatewayModel => typeof m === "object" && m !== null && typeof (m as GatewayModel).id === "string",
	);
}

/** Gateway provider names that pi-ai's catalog knows under another id. */
const PI_PROVIDER_ALIASES: Record<string, string> = { gemini: "google" };

/** Looks up a built-in pi-ai model definition by provider and model id. */
export type CatalogLookup = (provider: string, modelId: string) => Model<Api> | undefined;

/** The upstream provider and model behind a gateway model entry. */
export function upstreamOf(m: GatewayModel): { readonly provider: string; readonly model: string } | undefined {
	const name = m.upstream ?? m.id;
	const slash = name.indexOf("/");
	if (slash <= 0 || slash === name.length - 1) return undefined;
	return { provider: name.slice(0, slash), model: name.slice(slash + 1) };
}

/** Finds pi-ai's catalog entry for `m`, trying without a trailing date stamp too. */
export function catalogEntry(m: GatewayModel, lookup: CatalogLookup): Model<Api> | undefined {
	const up = upstreamOf(m);
	if (!up) return undefined;
	const provider = PI_PROVIDER_ALIASES[up.provider] ?? up.provider;
	const model = up.model.replace(/^models\//, "");
	return lookup(provider, model) ?? lookup(provider, model.replace(/-(\d{8}|\d{4}-\d{2}-\d{2})$/, ""));
}

const DEFAULT_CONTEXT_WINDOW = 128_000;
const DEFAULT_MAX_TOKENS = 16_384;

/** Maps one gateway model entry into a pi-ai Model definition. */
export function toPiModel(m: GatewayModel, baseUrl: string, lookup: CatalogLookup): Model<Api> {
	const known = catalogEntry(m, lookup);
	const anthropic = m.format === "anthropic";
	const reasoning = m.reasoning ?? known?.reasoning ?? false;
	const input: ("text" | "image")[] = m.input_modalities
		? m.input_modalities.includes("image")
			? ["text", "image"]
			: ["text"]
		: (known?.input ?? ["text"]);
	const cost = m.pricing
		? {
				input: m.pricing.input,
				output: m.pricing.output,
				cacheRead: m.pricing.cache_read,
				cacheWrite: m.pricing.cache_write,
			}
		: (known?.cost ?? { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 });
	const contextWindow = m.context_length || known?.contextWindow || DEFAULT_CONTEXT_WINDOW;
	const maxTokens = Math.min(m.max_output_tokens || known?.maxTokens || DEFAULT_MAX_TOKENS, contextWindow);
	const name = m.id.includes("/") && known?.name ? known.name : m.id;
	const sameSpelling = anthropic
		? known?.api === "anthropic-messages"
		: known?.api === "openai-completions" || known?.api === "openai-responses";
	const base = {
		id: m.id,
		name,
		provider: PROVIDER_TYPE,
		reasoning,
		input,
		cost,
		contextWindow,
		maxTokens,
		...(reasoning && sameSpelling && known?.thinkingLevelMap && { thinkingLevelMap: known.thinkingLevelMap }),
	};
	if (anthropic) {
		const native = known?.api === "anthropic-messages" ? known : undefined;
		return {
			...base,
			api: "anthropic-messages",
			baseUrl,
			...(native?.compat && { compat: native.compat }),
			...(native?.promptCache && { promptCache: native.promptCache }),
		} as Model<Api>;
	}
	const up = upstreamOf(m);
	return {
		...base,
		api: "openai-completions",
		baseUrl: `${baseUrl}/v1`,
		compat: {
			supportsStore: false,
			supportsDeveloperRole: false,
			supportsReasoningEffort: reasoning,
			supportsUsageInStreaming: true,
			supportsStrictMode: false,
			thinkingFormat: "openai",
			maxTokensField: up?.provider === "openai" ? "max_completion_tokens" : "max_tokens",
		},
	} as Model<Api>;
}

/** Converts a gateway model list into sorted, deduplicated pi-ai models. */
export function toPiModels(list: readonly GatewayModel[], baseUrl: string, lookup: CatalogLookup): Model<Api>[] {
	const seen = new Set<string>();
	const out: Model<Api>[] = [];
	for (const m of list) {
		if (seen.has(m.id)) continue;
		seen.add(m.id);
		out.push(toPiModel(m, baseUrl, lookup));
	}
	return out.sort((a, b) => a.id.localeCompare(b.id));
}

/** Updates a model's baseUrl to match the gateway's current root URL. */
export function withBaseUrl<T extends { api: string; baseUrl: string }>(model: T, baseUrl: string): T {
	const url = model.api === "anthropic-messages" ? baseUrl : `${baseUrl}/v1`;
	return model.baseUrl === url ? model : { ...model, baseUrl: url };
}

/**
 * Adds `include_reasoning: true` when `reasoning_effort` is set, so
 * tiny-ai-gateway's `/v1/chat/completions` streams `delta.reasoning_content`.
 */
export function addIncludeReasoning(payload: unknown): unknown {
	if (payload && typeof payload === "object" && "reasoning_effort" in payload) {
		const effort = (payload as { reasoning_effort?: unknown }).reasoning_effort;
		if (effort && effort !== "none") return { ...payload, include_reasoning: true };
	}
	return payload;
}
