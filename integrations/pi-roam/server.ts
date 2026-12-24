/**
 * Server facet for tiny-ai-gateway in Pi Roam.
 *
 * Registers:
 *  - `gatewayFlow()` in `CredentialFlows` (Virtual key or Keyless Tailnet)
 *  - `GatewayStore` (URL, Secrets token, auth mode, cached model catalog)
 *  - `GatewayCatalog` (per-provider live catalog with background refresh + on-demand Refresh)
 *  - `GatewayProvider` (`ModelProvider` thing implementation)
 *  - `ModelDefinitions` contribution (serves pi-ai model JSON to session workers)
 */

import {
	type Api,
	allow,
	type Caller,
	type Ctx,
	constant,
	defineFacet,
	deny,
	type EpochMs,
	invalid,
	type JsonValue,
	type Model,
	method,
	obj,
	type PersonId,
	type PiRoamPrincipal,
	PluginError,
	reportError,
	unknown,
} from "@earendil-works/pi-roam/v1";
import { flowOf } from "@earendil-works/pi-roam/v1/auth";
import {
	DEFAULT_PROMPT_CACHE,
	ModelCatalog,
	ModelId,
	type ModelInfo,
	type ModelProviderInfo,
	ModelsRefreshedAt,
	PromptCache,
	ProviderId,
	type RequestAuth,
} from "@earendil-works/pi-roam/v1/providers";
import { loadProvider, thingServer } from "@earendil-works/pi-roam/v1/server";
import { CredentialFlows, saveSignInCredential } from "@earendil-works/pi-roam/v1/server/auth";
import {
	CheckSchedule,
	type ModelDefinitionSource,
	ModelDefinitions,
	ModelRows,
	modelDefinition,
	modelInfo,
	modelRows,
	setPromptCache,
	usableModels,
} from "@earendil-works/pi-roam/v1/server/providers";
import { Secrets, withSecret } from "@earendil-works/pi-roam/v1/server/secrets";
import { GatewayDiscovery, GatewayProvider } from "./contract.ts";
import { discoverGateways } from "./discover.ts";
import { gatewayFlow, parseStoredCredential, type StoredGatewayCredential } from "./flow.ts";
import {
	type CatalogLookup,
	fetchGatewayModels,
	isHttpAddress,
	KEYLESS_PLACEHOLDER_KEY,
	keylessHeaders,
	normalizeBaseUrl,
	PROVIDER_NAME,
	PROVIDER_TYPE,
	toPiModels,
	URL_ENV_KEY,
} from "./gateway.ts";
import { messages } from "./messages.ts";
import { gatewayPlugin } from "./plugin.ts";
import { EMPTY_CATALOG, GatewayStore, type StoredCatalog, serveGatewayStore } from "./store.ts";

/** How often a held gateway provider refreshes its model list in the background. */
const REFRESH_INTERVAL_MS = 4 * 60 * 60 * 1000;
/** Retry delay after a failed background refresh. */
const RETRY_DELAY_MS = 15 * 60 * 1000;
/** Per-request timeout for GET /v1/models. */
const FETCH_TIMEOUT_MS = 15_000;
/** Shorter timeout during initial creation so Make stays responsive. */
const INITIAL_FETCH_TIMEOUT_MS = 5_000;

const NO_MODELS: readonly ModelInfo[] = [];
const LISTED: ModelCatalog = { kind: "listed" };
const NEVER_REFRESHED: ModelsRefreshedAt = { kind: "never" };

const PromptCacheValue = gatewayPlugin.thingValue(GatewayProvider, "prompt-cache", {
	version: 1,
	schema: PromptCache,
	empty: DEFAULT_PROMPT_CACHE,
});

/** Local per-provider catalog object: exposes model rows, definitions, status, and refresh. */
const GatewayCatalog = gatewayPlugin.local("catalog", {
	version: 1,
	params: { provider: ProviderId },
	members: {
		rows: ModelRows,
		catalog: ModelCatalog,
		refreshedAt: ModelsRefreshedAt,
		definition: method(obj({ model: ModelId }), unknown()),
		refresh: method(obj({})),
	},
});

/** Cached built-in pi-ai models per provider name, loaded lazily to enrich gateway facts. */
const builtinModelsByProvider = new Map<string, ReadonlyMap<string, Model<Api>>>();

async function ensureBuiltinProviders(providerNames: ReadonlySet<string>): Promise<void> {
	for (const name of providerNames) {
		if (builtinModelsByProvider.has(name)) continue;
		try {
			const loaded = await loadProvider(name);
			if (loaded) {
				const byId = new Map<string, Model<Api>>();
				for (const m of loaded.getModels()) {
					if ((m.type ?? "chat") === "chat") byId.set(m.id, m as Model<Api>);
				}
				builtinModelsByProvider.set(name, byId);
				continue;
			}
		} catch {
			// Provider not in pi-ai's built-in list; gateway metadata alone is used.
		}
		builtinModelsByProvider.set(name, new Map());
	}
}

const lookupBuiltin: CatalogLookup = (provider, modelId) => builtinModelsByProvider.get(provider)?.get(modelId);

function personOf(by: Caller | { readonly kind: string; readonly person?: PersonId }): PersonId {
	if (by.kind === "person" && "person" in by && typeof by.person === "string") return by.person as PersonId;
	throw invalid("args", "tiny-ai-gateway: a person must sign in to this provider", {
		message: messages.message("noAttempt"),
	});
}

async function readSecretCredential(
	provider: ProviderId,
	token: string,
	ctx: Ctx<PiRoamPrincipal>,
): Promise<StoredGatewayCredential> {
	const secrets = await ctx.get(Secrets, {});
	return withSecret(
		secrets,
		{ thing: provider, token },
		(buf) => {
			const text = new TextDecoder().decode(buf);
			try {
				return parseStoredCredential(JSON.parse(text));
			} catch {
				return { mode: "api_key", key: "" };
			}
		},
		ctx,
	);
}

async function fetchAndMapModels(
	baseUrl: string,
	apiKey: string,
	timeoutMs: number,
	signal?: AbortSignal,
): Promise<Model<Api>[]> {
	const timeout = AbortSignal.timeout(timeoutMs);
	const combined = signal ? AbortSignal.any([signal, timeout]) : timeout;
	const raw = await fetchGatewayModels({ baseUrl, apiKey }, combined);
	const upstreamProviders = new Set<string>();
	for (const m of raw) {
		const name = m.upstream ?? m.id;
		const slash = name.indexOf("/");
		if (slash > 0) {
			const p = name.slice(0, slash);
			upstreamProviders.add(p === "gemini" ? "google" : p);
		}
	}
	await ensureBuiltinProviders(upstreamProviders);
	return toPiModels(raw, baseUrl, lookupBuiltin);
}

/** Parses persisted catalog models into usable chat models + summaries + definition map. */
function parseStoredModels(
	catalog: StoredCatalog,
	provider: ProviderId,
): {
	readonly infos: readonly ModelInfo[];
	readonly definitions: ReadonlyMap<string, JsonValue>;
} {
	if (catalog.models.length === 0) return { infos: NO_MODELS, definitions: new Map() };
	const kept = usableModels(catalog.models, `tiny-ai-gateway (${provider})`);
	const infos: ModelInfo[] = [];
	const definitions = new Map<string, JsonValue>();
	for (const m of kept) {
		if ((m.type ?? "chat") !== "chat") continue;
		const chat = m as Model<Api>;
		infos.push(modelInfo(chat));
		definitions.set(chat.id, modelDefinition(chat));
	}
	return { infos, definitions };
}

/** `ModelDefinitions` contribution so `SessionModels` can serve model definitions to session workers. */
const GATEWAY_MODEL_DEFINITIONS: ModelDefinitionSource = {
	kind: GatewayProvider.name,
	definition: async (provider, model, ctx) => {
		const catalog = await ctx.get(GatewayCatalog, { provider });
		return ((await catalog.definition({ model }, ctx)) ?? undefined) as JsonValue | undefined;
	},
};

export default defineFacet((host, self) => {
	serveGatewayStore(host);
	const flow = flowOf(GatewayProvider);

	host.serve(
		GatewayDiscovery,
		() => ({
			discover: async (_args, ctx) => discoverGateways({ signal: ctx.abortSignal }),
		}),
		{
			admit: (_params, principal) =>
				constant(
					principal.kind === "person" || principal.kind === "server"
						? allow({})
						: deny("tiny-ai-gateway: discovery is for people only"),
				),
		},
	);

	host.serve(GatewayCatalog, ({ provider }, object) => {
		const store = object.get(GatewayStore, {});
		const row = object.liveQuery(store.rows.one, { provider }, { first: 1 });
		const lastError = object.writable<string | null>(null);
		const schedule = new CheckSchedule();
		let inFlight: Promise<void> | undefined;
		let failedRetryAt = 0;

		const updateSchedule = () => {
			const current = row.value.rows[0];
			if (current === undefined) {
				schedule.dueAt(Number.POSITIVE_INFINITY);
			} else if (failedRetryAt > 0) {
				schedule.dueAt(failedRetryAt);
			} else if (current.catalog.checkedAt === 0) {
				schedule.dueAt(0);
			} else {
				schedule.dueAt(current.catalog.checkedAt + REFRESH_INTERVAL_MS);
			}
		};

		const runRefresh = async (ctx: Ctx<PiRoamPrincipal>, throwOnError: boolean): Promise<void> => {
			if (inFlight !== undefined) return inFlight;
			const work = (async () => {
				try {
					const creds = await store.credentialsOf({ provider }, ctx);
					if (creds === null) {
						throw new PluginError(
							gatewayPlugin.id("not-found"),
							"tiny-ai-gateway: provider configuration missing",
							{ message: messages.message("notFound") },
						);
					}
					const secret = await readSecretCredential(provider, creds.token, ctx);
					const apiKey = secret.mode === "keyless" ? "" : secret.key;
					const models = await fetchAndMapModels(creds.baseUrl, apiKey, FETCH_TIMEOUT_MS, ctx.abortSignal);
					const serialized = models.map((m) => modelDefinition(m));
					const checkedAt = Date.now() as EpochMs;
					await store.saveCatalog({ provider, catalog: { models: serialized, checkedAt } }, ctx);
					failedRetryAt = 0;
					lastError.set(null);
					schedule.dueAt(checkedAt + REFRESH_INTERVAL_MS);
				} catch (error) {
					const detail = error instanceof Error ? error.message : String(error);
					failedRetryAt = Date.now() + RETRY_DELAY_MS;
					lastError.set(detail);
					schedule.dueAt(failedRetryAt);
					if (throwOnError) {
						throw new PluginError(gatewayPlugin.id("refresh-failed"), detail, {
							message: messages.message("refreshFailed"),
						});
					}
					reportError("tiny-ai-gateway.refresh", error);
				} finally {
					inFlight = undefined;
				}
			})();
			inFlight = work;
			return work;
		};

		object.on(row, () => {
			updateSchedule();
		});
		object.onLive((ctx) => {
			updateSchedule();
			void schedule
				.run(async () => {
					await runRefresh(ctx, false);
				}, ctx)
				.catch(() => {});
		});

		let cachedCatalog: StoredCatalog | undefined;
		let cachedParsed: { readonly infos: readonly ModelInfo[]; readonly definitions: ReadonlyMap<string, JsonValue> } =
			{
				infos: NO_MODELS,
				definitions: new Map(),
			};
		const parsedOf = (catalog: StoredCatalog | undefined) => {
			if (catalog === undefined) return { infos: NO_MODELS, definitions: new Map<string, JsonValue>() };
			if (cachedCatalog !== catalog) {
				cachedCatalog = catalog;
				cachedParsed = parseStoredModels(catalog, provider);
			}
			return cachedParsed;
		};

		return {
			rows: modelRows(
				object,
				object.derive([row], ([result]) => [...parsedOf(result.rows[0]?.catalog).infos]),
			),
			catalog: object.derive([row, lastError], ([result, err]): ModelCatalog => {
				const found = result.rows[0];
				if (err !== null && (found === undefined || found.catalog.models.length === 0)) {
					return { kind: "failed", message: messages.message("modelsLoadFailed"), details: err };
				}
				return LISTED;
			}),
			refreshedAt: object.derive([row], ([result]): ModelsRefreshedAt => {
				const found = result.rows[0];
				if (found === undefined || found.catalog.checkedAt === 0) return NEVER_REFRESHED;
				return { kind: "refreshed", at: found.catalog.checkedAt };
			}),
			definition: async ({ model }) => parsedOf(row.value.rows[0]?.catalog).definitions.get(model) ?? null,
			refresh: async (_args, ctx) => {
				await runRefresh(ctx, true);
				return null;
			},
		};
	});

	thingServer(host, GatewayProvider, {
		policy: { restrict: {} },
		values: [PromptCacheValue],
		implement: ({ thing: provider, caller, self: object }) => {
			const store = object.get(GatewayStore, {});
			const row = object.liveQuery(store.rows.one, { provider }, { first: 1 });
			const catalog = object.get(GatewayCatalog, { provider });
			const promptCache = PromptCacheValue.at(object, provider);
			return {
				info: object.derive(
					[catalog.catalog],
					([cat]): ModelProviderInfo => ({
						providerType: PROVIDER_TYPE,
						providerName: PROVIDER_NAME,
						method: "api_key",
						status: "signedIn",
						catalog: cat,
					}),
				),
				models: object.list("models", catalog.rows).value,
				modelsRefreshedAt: object.derive([catalog.refreshedAt], ([at]) => at),
				promptCache: promptCache.value,
				baseUrl: object.derive([row], ([result]) => result.rows[0]?.baseUrl ?? ""),
				authMode: object.derive([row], ([result]) => result.rows[0]?.authMode ?? "api_key"),
				authorize: async (_args, ctx): Promise<RequestAuth> => {
					const creds = await store.credentialsOf({ provider }, ctx);
					if (creds === null) {
						throw new PluginError(
							gatewayPlugin.id("not-found"),
							"tiny-ai-gateway: provider configuration missing",
							{ message: messages.message("notFound") },
						);
					}
					const secret = await readSecretCredential(provider, creds.token, ctx);
					if (secret.mode === "keyless") {
						return {
							auth: { apiKey: KEYLESS_PLACEHOLDER_KEY, headers: { ...keylessHeaders } },
							env: { [URL_ENV_KEY]: creds.baseUrl },
							source: "Keyless (Tailnet)",
						};
					}
					if (!secret.key) {
						throw new PluginError(gatewayPlugin.id("missing-key"), "tiny-ai-gateway: virtual key missing", {
							message: messages.message("missingKey"),
						});
					}
					return {
						auth: { apiKey: secret.key },
						env: { [URL_ENV_KEY]: creds.baseUrl },
						source: "Virtual key",
					};
				},
				signInAgain: async ({ attempt }, ctx) => {
					const person = personOf(caller);
					const { token, metadata } = await saveSignInCredential(
						{ person, attempt, flow, thing: provider, binding: "unbound" },
						(credential) => {
							const parsed = parseStoredCredential(credential);
							return { value: parsed, metadata: parsed.mode };
						},
						ctx,
					);
					await store.replaceCredential({ provider, token, authMode: metadata }, ctx);
					await catalog.refresh({}, ctx).catch(() => {});
					return null;
				},
				refreshModels: (_args, ctx) => catalog.refresh({}, ctx),
				setPromptCache: (change, ctx) => setPromptCache(promptCache, change, ctx),
				setBaseUrl: async ({ baseUrl }, ctx) => {
					if (!isHttpAddress(baseUrl)) {
						throw invalid("args", "tiny-ai-gateway: baseUrl must start with http:// or https://", {
							message: messages.message("invalidUrl"),
						});
					}
					const normalized = normalizeBaseUrl(baseUrl);
					await store.setBaseUrl({ provider, baseUrl: normalized }, ctx);
					await catalog.refresh({}, ctx).catch(() => {});
					return normalized;
				},
			};
		},
		making: async ({ thing: provider, input, by }, ctx) => {
			const person = personOf(by);
			if (!isHttpAddress(input.baseUrl)) {
				throw invalid("args", "tiny-ai-gateway: baseUrl must start with http:// or https://", {
					message: messages.message("invalidUrl"),
				});
			}
			const baseUrl = normalizeBaseUrl(input.baseUrl);
			const { token, metadata } = await saveSignInCredential(
				{ person, attempt: input.attempt, flow, thing: provider, binding: "unbound" },
				(credential) => {
					const parsed = parseStoredCredential(credential);
					return { value: parsed, metadata: parsed };
				},
				ctx,
			);
			// Fetch the model list eagerly so the Connected screen shows models immediately.
			let initialCatalog: StoredCatalog = EMPTY_CATALOG;
			try {
				const apiKey = metadata.mode === "keyless" ? "" : metadata.key;
				const models = await fetchAndMapModels(baseUrl, apiKey, INITIAL_FETCH_TIMEOUT_MS, ctx.abortSignal);
				initialCatalog = {
					models: models.map((m) => modelDefinition(m)),
					checkedAt: Date.now() as EpochMs,
				};
			} catch {
				// Leave empty; GatewayCatalog will retry and report the error if still unreachable.
			}
			const store = await ctx.get(GatewayStore, {});
			await store.create(
				{
					provider,
					baseUrl,
					token,
					authMode: metadata.mode,
					catalog: initialCatalog,
				},
				ctx,
			);
		},
		deleted: async (provider, ctx) => {
			const store = await ctx.get(GatewayStore, {});
			await store.remove({ provider }, ctx);
		},
	});

	self.contribute(CredentialFlows, [gatewayFlow()]);
	self.contribute(ModelDefinitions, [GATEWAY_MODEL_DEFINITIONS]);
});
