/**
 * tiny-ai-gateway as a pi provider.
 *
 *   pi install git:github.com/AshikNesin/tiny-ai-gateway
 *   pi            then  /login tiny-ai-gateway   (gateway URL + virtual key)
 *
 * or, without /login: TINY_AIGW_API_KEY=tgw_... TINY_AIGW_BASE_URL=http://host:8080
 *
 * Every model the key may use appears in /model as tiny-ai-gateway/<id>.
 * Requests go through pi's own Anthropic Messages and OpenAI Chat
 * Completions clients, so streaming, tool calls, thinking and usage work as
 * they do with pi's built-in providers. See README.md and
 * docs/adr/0041-pi-extension.md in the repository.
 */
import {
	type Api,
	type ApiKeyCredential,
	type Model,
	type Provider,
	type RefreshModelsContext,
	type SimpleStreamOptions,
	type StreamOptions,
	type TranscriptContext,
} from "@earendil-works/pi-ai";
// Only these pi-ai entry points are given to extensions: the root, /compat,
// /models, /oauth and /providers/all. Deeper paths load in a checkout with
// node_modules but fail in an installed package.
import { anthropicMessagesApi, openAICompletionsApi } from "@earendil-works/pi-ai/compat";
import { getBuiltinModels } from "@earendil-works/pi-ai/providers/all";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";
import { discoverGateways } from "./discover.ts";
import {
	addIncludeReasoning,
	type CatalogLookup,
	DEFAULT_BASE_URL,
	fetchGatewayModels,
	KEYLESS_PLACEHOLDER_KEY,
	keylessHeaders,
	normalizeBaseUrl,
	PROVIDER_ID,
	PROVIDER_NAME,
	resolveConfig,
	toPiModels,
	URL_CREDENTIAL_ENV,
	URL_ENV,
	withBaseUrl,
} from "./gateway.ts";

/** How long a model-list request may take before pi moves on. */
const LIST_TIMEOUT_MS = 10_000;
/** The same, while pi is starting and waits for the answer. */
const STARTUP_TIMEOUT_MS = 3_000;
/** A cached list older than this is read again at startup. */
const STALE_MS = 5 * 60_000;
/** A list read this recently is not read again. */
const RECENT_MS = 30_000;

/** pi's built-in catalog, as a lookup by provider and model id. */
const builtinByProvider = new Map<string, Map<string, Model<Api>>>();
const lookupBuiltin: CatalogLookup = (provider, modelId) => {
	let byId = builtinByProvider.get(provider);
	if (!byId) {
		let all: Model<Api>[] = [];
		try {
			all = getBuiltinModels(provider as Parameters<typeof getBuiltinModels>[0]) as Model<Api>[];
		} catch {
			// a provider pi does not know
		}
		byId = new Map(all.map((m) => [m.id, m]));
		builtinByProvider.set(provider, byId);
	}
	return byId.get(modelId);
};

function isOffline(): boolean {
	const v = process.env.PI_OFFLINE?.trim().toLowerCase();
	return v !== undefined && v !== "" && v !== "0" && v !== "false";
}

export function createGatewayProvider(): Provider {
	let models: Model<Api>[] = [];
	// The list /login just read, kept for the refresh that follows a login:
	// pi runs that one without network, and the list is already here.
	let fromLogin: Model<Api>[] | undefined;
	let lastFetch = 0;
	const anthropic = anthropicMessagesApi();
	const openai = openAICompletionsApi();

	const streamsFor = (model: Model<Api>) => (model.api === "anthropic-messages" ? anthropic : openai);

	// The URL configured now wins over the one the catalog was listed from.
	const prepare = <O extends StreamOptions | undefined>(model: Model<Api>, options: O): [Model<Api>, O] => {
		const url = options?.env?.[URL_CREDENTIAL_ENV];
		const m = url ? withBaseUrl(model, normalizeBaseUrl(url)) : model;
		if (m.api !== "openai-completions") return [m, options];
		const onPayload = options?.onPayload;
		const wrapped = {
			...options,
			onPayload: async (payload: unknown, pm: Model<Api>) =>
				addIncludeReasoning((await onPayload?.(payload, pm)) ?? payload),
		} as O;
		return [m, wrapped];
	};

	const provider: Provider = {
		id: PROVIDER_ID,
		name: PROVIDER_NAME,
		baseUrl: DEFAULT_BASE_URL,
		auth: {
			apiKey: {
				name: "tiny-ai-gateway virtual key",
				login: async (interaction) => {
					const envUrl = URL_ENV.map((n) => process.env[n]).find((v) => v?.trim());
					const found = await discoverGateways({ signal: interaction.signal }).catch(() => []);
					const detected = found[0];
					if (detected) {
						const detail = detected.keyless
							? `keyless ready, ${detected.modelCount} models`
							: "virtual key required";
						interaction.notify({
							type: "info",
							message: `tiny-ai-gateway: found ${detected.url} (${detected.source}, ${detail}).`,
						});
					}
					const defaultUrl = envUrl || detected?.url || DEFAULT_BASE_URL;
					const entered = await interaction.prompt({
						type: "text",
						message: "tiny-ai-gateway URL",
						placeholder: defaultUrl,
					});
					const baseUrl = normalizeBaseUrl(entered.trim() || defaultUrl);
					const matched = found.find((g) => g.url === baseUrl);
					const apiKey = (
						await interaction.prompt({
							type: "secret",
							message: matched?.keyless
								? "Virtual key (leave blank for keyless Tailnet)"
								: "Virtual key (tgw_..., or leave blank for keyless Tailnet)",
						})
					).trim();
					// Check URL and credentials now, so a typo shows up here and not on the first prompt.
					const list = await fetchGatewayModels({ baseUrl, apiKey }, interaction.signal);
					fromLogin = toPiModels(list, baseUrl, lookupBuiltin);
					lastFetch = Date.now();
					const mode = apiKey ? "" : " (keyless Tailnet)";
					interaction.notify({ type: "info", message: `tiny-ai-gateway: ${list.length} models available${mode}.` });
					return { type: "api_key", key: apiKey, env: { [URL_CREDENTIAL_ENV]: baseUrl } };
				},
				check: async ({ ctx, credential }) => {
					const c = await resolveConfig(credential, (n) => ctx.env(n));
					return c ? { type: "api_key", source: c.source } : undefined;
				},
				resolve: async ({ ctx, credential }) => {
					const c = await resolveConfig(credential, (n) => ctx.env(n));
					if (!c) return undefined;
					// No baseUrl here: it would replace each model's own, and
					// Anthropic models use the root while the others use /v1.
					return {
						// Keyless: pi's clients refuse a request with no key at
						// all, so give them a placeholder and drop the auth
						// headers it would send (the gateway rejects a bogus key).
						auth: c.keyless
							? { apiKey: KEYLESS_PLACEHOLDER_KEY, headers: { ...keylessHeaders } }
							: { apiKey: c.apiKey },
						env: { ...credential?.env, [URL_CREDENTIAL_ENV]: c.baseUrl },
						source: c.source,
					};
				},
			},
		},
		getModels: () => models,
		refreshModels: async (context: RefreshModelsContext) => {
			if (context.stored) {
				const restored = context.stored.models.filter(
					(m): m is Model<Api> => m.provider === PROVIDER_ID && (m.type ?? "chat") === "chat",
				);
				if (!(await context.publish({ update: () => (models = restored) }))) return;
			}
			if (fromLogin) {
				const list = fromLogin;
				fromLogin = undefined;
				await context.publish({ persist: { models: list, checkedAt: Date.now() }, update: () => (models = list) });
				if (!context.allowNetwork) return;
			}
			if (context.signal.aborted) return;
			const credential = context.credential?.type === "api_key" ? (context.credential as ApiKeyCredential) : undefined;
			// Refreshes get no AuthContext; pi's default one is process.env.
			const config = await resolveConfig(credential, (n) => process.env[n]);
			if (!config) return;
			const cached = context.stored?.models.filter((m) => m.provider === PROVIDER_ID) ?? [];
			const checkedAt = context.stored?.checkedAt ?? 0;
			let timeout = LIST_TIMEOUT_MS;
			if (context.allowNetwork) {
				// Interactive pi asks again right after its cache-only start;
				// a list read moments ago is still the list.
				if (!context.force && Date.now() - lastFetch < RECENT_MS) return;
			} else {
				// pi refreshes catalogs from the network only in interactive and
				// RPC mode, so `pi -p` would keep a stale list forever. Ask the
				// gateway anyway (it is the user's own server, not pi.dev) when
				// the cache is missing, old, or from another gateway; never
				// when pi is offline.
				const stale =
					cached.length === 0 ||
					Date.now() - checkedAt > STALE_MS ||
					cached.some((m) => withBaseUrl(m, config.baseUrl) !== m);
				if (!stale || isOffline()) return;
				timeout = STARTUP_TIMEOUT_MS;
			}
			const signal = AbortSignal.any([context.signal, AbortSignal.timeout(timeout)]);
			let list: Model<Api>[];
			try {
				list = toPiModels(await fetchGatewayModels(config, signal), config.baseUrl, lookupBuiltin);
			} catch (error) {
				// At startup a gateway that is down must not hide the cached
				// list; pi reports errors from its own network refreshes.
				if (!context.allowNetwork && cached.length > 0) return;
				throw error;
			}
			if (context.signal.aborted) return;
			lastFetch = Date.now();
			await context.publish({ persist: { models: list, checkedAt: lastFetch }, update: () => (models = list) });
		},
		stream: (model, context: TranscriptContext, options) => {
			const [m, o] = prepare(model, options);
			return streamsFor(m).stream(m as never, context, o as never);
		},
		streamSimple: (model, context: TranscriptContext, options?: SimpleStreamOptions) => {
			const [m, o] = prepare(model, options);
			return streamsFor(m).streamSimple(m as never, context, o);
		},
	};
	return provider;
}

export default function tinyAiGateway(pi: ExtensionAPI) {
	pi.registerProvider(createGatewayProvider());
}
