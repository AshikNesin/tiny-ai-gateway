/**
 * The part of the extension that knows tiny-ai-gateway: where it is, how to
 * read its model list, and how a listed model becomes a pi model. Nothing
 * here imports pi at run time, so the tests run with plain `node --test`.
 *
 * The gateway's GET /v1/models describes each model (ADR-0041):
 *
 *   {"id": "anthropic/claude-opus-4-7", "format": "anthropic",
 *    "upstream": "anthropic/claude-opus-4-7", "context_length": 1000000,
 *    "max_output_tokens": 128000, "reasoning": true,
 *    "input_modalities": ["text", "image"],
 *    "pricing": {"input": 5, "output": 25, "cache_read": 0.5, "cache_write": 6.25}}
 *
 * Every field but `id` may be missing.
 */
import type { Api, Model } from "@earendil-works/pi-ai";

export const PROVIDER_ID = "tiny-ai-gateway";
export const PROVIDER_NAME = "tiny-ai-gateway";
/** Where `tiny-ai-gateway serve` listens by default. */
export const DEFAULT_BASE_URL = "http://localhost:8080";

/**
 * Environment variables, in pi's `<PROVIDER>_API_KEY` / `<PROVIDER>_BASE_URL`
 * shape. The second name of each pair is the one this repository's own docs
 * already use for a client (learn/00-start-here.md exports TINY_AIGW_KEY).
 */
export const KEY_ENV = ["TINY_AIGW_API_KEY", "TINY_AIGW_KEY"] as const;
export const URL_ENV = ["TINY_AIGW_BASE_URL", "TINY_AIGW_URL"] as const;
/** The name under which a /login stores the URL in the credential's env. */
export const URL_CREDENTIAL_ENV = URL_ENV[0];

/** One entry of GET /v1/models. */
export interface GatewayModel {
	id: string;
	owned_by?: string;
	format?: "openai" | "anthropic" | "gemini" | string;
	upstream?: string;
	context_length?: number;
	max_output_tokens?: number;
	reasoning?: boolean;
	input_modalities?: string[];
	pricing?: { input: number; output: number; cache_read: number; cache_write: number };
}

/**
 * Placeholder pi's OpenAI and Anthropic clients accept as "a key is set"
 * when header-owned auth is used. Keyless tailnet requests pair it with
 * keylessHeaders, which removes the auth headers before sending.
 */
export const KEYLESS_PLACEHOLDER_KEY = "unused";

/** Header values of null make pi's clients drop the auth headers they add from the key. */
export const keylessHeaders: Record<string, null> = { Authorization: null, "x-api-key": null };

/** Where the gateway is and the virtual key to use, once resolved. */
export interface GatewayConfig {
	baseUrl: string;
	/** The virtual key, or "" for keyless access over the tailnet. */
	apiKey: string;
	/** True when no key is set and the gateway is reached keyless over the tailnet. */
	keyless: boolean;
	/** For pi's status line: where the key came from. */
	source: string;
}

/**
 * The gateway's root URL: no trailing slash and no `/v1`, so that
 * "http://gw:8080/v1/" and "http://gw:8080" mean the same thing.
 */
export function normalizeBaseUrl(url: string): string {
	let u = url.trim();
	if (!/^https?:\/\//i.test(u)) u = `http://${u}`;
	u = u.replace(/\/+$/, "");
	u = u.replace(/\/v1$/, "");
	return u;
}

/** The first of `names` that `env` has a non-empty value for. */
async function firstEnv(
	env: (name: string) => Promise<string | undefined> | string | undefined,
	names: readonly string[],
): Promise<{ name: string; value: string } | undefined> {
	for (const name of names) {
		const value = (await env(name))?.trim();
		if (value) return { name, value };
	}
	return undefined;
}

/**
 * Resolves the gateway from a stored credential (written by `/login`) and the
 * environment. Each field is taken from the credential first, as pi's own
 * providers do. Without a key the provider is not configured: the gateway
 * always wants one (ADR-0025), unless a URL is configured explicitly (via
 * TINY_AIGW_BASE_URL/TINY_AIGW_URL or a stored /login). Then the gateway is
 * used keyless, which its tailnet listener allows for the tailnet's own
 * machines (ADR-0045). Without a URL, the default local address is used.
 */
export async function resolveConfig(
	credential: { key?: string; env?: Record<string, string | undefined> } | undefined,
	env: (name: string) => Promise<string | undefined> | string | undefined,
): Promise<GatewayConfig | undefined> {
	const storedKey = credential?.key?.trim();
	const envKey = storedKey ? undefined : await firstEnv(env, KEY_ENV);
	const apiKey = storedKey || envKey?.value;
	const storedUrl = credential?.env?.[URL_CREDENTIAL_ENV]?.trim();
	const envUrl = storedUrl ? undefined : await firstEnv(env, URL_ENV);
	const explicitUrl = storedUrl || envUrl?.value;
	if (!apiKey && !explicitUrl) return undefined;
	return {
		baseUrl: normalizeBaseUrl(explicitUrl || DEFAULT_BASE_URL),
		apiKey: apiKey ?? "",
		keyless: !apiKey,
		source: apiKey
			? storedKey
				? "stored credential"
				: (envKey?.name ?? "environment")
			: "keyless tailnet (" + (storedUrl ? "stored credential" : envUrl?.name) + ")",
	};
}

/**
 * Reads GET /v1/models. An error names the fix where it can, since this is
 * usually the first request a new user's setup makes.
 */
export async function fetchGatewayModels(
	config: Pick<GatewayConfig, "baseUrl" | "apiKey">,
	signal?: AbortSignal,
	fetchImpl: typeof fetch = fetch,
): Promise<GatewayModel[]> {
	const url = `${config.baseUrl}/v1/models`;
	let response: Response;
	try {
		const headers: Record<string, string> = { accept: "application/json" };
		// Keyless tailnet access: send no key. A presented key is always
		// checked as a key and never falls back to keyless.
		if (config.apiKey) headers.authorization = `Bearer ${config.apiKey}`;
		response = await fetchImpl(url, { headers, signal });
	} catch (error) {
		if (signal?.aborted) throw error;
		throw new Error(`Could not reach tiny-ai-gateway at ${config.baseUrl}. Is it running? (${String(error)})`);
	}
	if (response.status === 401 || response.status === 403) {
		throw new Error(
			`tiny-ai-gateway at ${config.baseUrl} rejected the key (${response.status}). Use a virtual key (tgw_...) from the admin page or "tiny-ai-gateway keys create".`,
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

/**
 * Gateway provider names that pi's catalog knows under another id. Any
 * other name is looked up as it is, so a provider named "groq" or "xai"
 * finds pi's entry too. Mirrors the gateway's own pricing aliases.
 */
const PI_PROVIDER_ALIASES: Record<string, string> = { gemini: "google" };

/** Finds pi's built-in description of a model, or undefined. */
export type CatalogLookup = (provider: string, modelId: string) => Model<Api> | undefined;

/** The upstream provider and model a gateway model goes to. */
export function upstreamOf(m: GatewayModel): { provider: string; model: string } | undefined {
	const name = m.upstream ?? m.id;
	const slash = name.indexOf("/");
	if (slash <= 0 || slash === name.length - 1) return undefined;
	return { provider: name.slice(0, slash), model: name.slice(slash + 1) };
}

/** pi's catalog entry for the model behind `m`, trying the name without a trailing date too. */
export function catalogEntry(m: GatewayModel, lookup: CatalogLookup): Model<Api> | undefined {
	const up = upstreamOf(m);
	if (!up) return undefined;
	const provider = PI_PROVIDER_ALIASES[up.provider] ?? up.provider;
	const model = up.model.replace(/^models\//, "");
	return lookup(provider, model) ?? lookup(provider, model.replace(/-(\d{8}|\d{4}-\d{2}-\d{2})$/, ""));
}

/** What pi assumes for a model nobody describes: pi's own models.json defaults. */
const DEFAULT_CONTEXT_WINDOW = 128_000;
const DEFAULT_MAX_TOKENS = 16_384;

/**
 * Turns one gateway model into a pi model.
 *
 * Which API: a model whose provider speaks Anthropic's format goes through
 * POST /v1/messages, which forwards the request unchanged (ADR-0019), so
 * prompt caching and signed thinking blocks keep working. Every other model
 * goes through POST /v1/chat/completions, which forwards OpenAI-format
 * providers unchanged and translates for the rest.
 *
 * Which facts: the gateway's own facts come first (its prices are the ones
 * it records, its limits account for fallbacks). pi's built-in catalog fills
 * what the gateway does not know, and for Anthropic models it also supplies
 * the protocol details pi's Anthropic client needs (adaptive thinking,
 * thinking levels), exactly as for pi's built-in anthropic provider.
 */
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
	// A name with no slash is a route or a configured model: show its id, so
	// "fast" reads as "fast" and not as the model behind it today.
	const name = m.id.includes("/") && known?.name ? known.name : m.id;
	// Thinking levels are spelled per API: Anthropic's effort, OpenAI's
	// reasoning_effort. Borrow pi's map only when it is spelled for the API
	// this model will use.
	const sameSpelling = anthropic
		? known?.api === "anthropic-messages"
		: known?.api === "openai-completions" || known?.api === "openai-responses";
	const base = {
		id: m.id,
		name,
		provider: PROVIDER_ID,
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
			// Facts about the gateway's /v1/chat/completions, not the model:
			// it reports usage when asked, takes reasoning_effort, and
			// answers with the system role everywhere.
			supportsStore: false,
			supportsDeveloperRole: false,
			supportsReasoningEffort: reasoning,
			supportsUsageInStreaming: true,
			supportsStrictMode: false,
			thinkingFormat: "openai",
			// OpenAI's own API wants max_completion_tokens (its reasoning
			// models reject max_tokens); the gateway itself takes either,
			// and other OpenAI-compatible providers know max_tokens best.
			maxTokensField: up?.provider === "openai" ? "max_completion_tokens" : "max_tokens",
		},
	} as Model<Api>;
}

/** The gateway's whole list as pi models, sorted by id, duplicates dropped. */
export function toPiModels(list: GatewayModel[], baseUrl: string, lookup: CatalogLookup): Model<Api>[] {
	const seen = new Set<string>();
	const out: Model<Api>[] = [];
	for (const m of list) {
		if (seen.has(m.id)) continue;
		seen.add(m.id);
		out.push(toPiModel(m, baseUrl, lookup));
	}
	return out.sort((a, b) => a.id.localeCompare(b.id));
}

/**
 * The model's URL for the gateway at `baseUrl`. Models are stored with the
 * URL they were listed from; a request uses the URL configured now, so a
 * changed /login takes effect before the next catalog refresh.
 */
export function withBaseUrl<T extends { api: string; baseUrl: string }>(model: T, baseUrl: string): T {
	const url = model.api === "anthropic-messages" ? baseUrl : `${baseUrl}/v1`;
	return model.baseUrl === url ? model : { ...model, baseUrl: url };
}

/**
 * Asks the gateway for reasoning text along with reasoning. The gateway's
 * chat endpoint sends `delta.reasoning_content` only when the request has
 * `include_reasoning: true`, its one extension to OpenAI's format; it drops
 * the field before forwarding to OpenAI itself.
 */
export function addIncludeReasoning(payload: unknown): unknown {
	if (payload && typeof payload === "object" && "reasoning_effort" in payload) {
		const effort = (payload as { reasoning_effort?: unknown }).reasoning_effort;
		if (effort && effort !== "none") return { ...payload, include_reasoning: true };
	}
	return payload;
}
