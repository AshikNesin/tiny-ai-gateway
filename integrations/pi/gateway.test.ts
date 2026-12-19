// Run with `npm test` (node --test) in integrations/pi. No dependencies:
// gateway.ts imports pi's types only.
import assert from "node:assert/strict";
import { test } from "node:test";
import type { Api, Model } from "@earendil-works/pi-ai";
import {
	addIncludeReasoning,
	type CatalogLookup,
	fetchGatewayModels,
	type GatewayModel,
	normalizeBaseUrl,
	resolveConfig,
	toPiModel,
	toPiModels,
	withBaseUrl,
} from "./gateway.ts";

const BASE = "http://gw:8080";

// A slice of pi's built-in catalog, shaped like its entries.
const catalog: Record<string, Partial<Model<Api>>> = {
	"anthropic/claude-opus-4-7": {
		id: "claude-opus-4-7",
		name: "Claude Opus 4.7",
		api: "anthropic-messages",
		reasoning: true,
		input: ["text", "image"],
		cost: { input: 5, output: 25, cacheRead: 0.5, cacheWrite: 6.25 },
		contextWindow: 1_000_000,
		maxTokens: 128_000,
		thinkingLevelMap: { xhigh: "xhigh", max: "max" },
		compat: { forceAdaptiveThinking: true },
		promptCache: { short: 300 },
	} as Partial<Model<Api>>,
	"anthropic/claude-haiku-4-5": {
		id: "claude-haiku-4-5",
		name: "Claude Haiku 4.5",
		api: "anthropic-messages",
		reasoning: true,
		input: ["text", "image"],
		cost: { input: 1, output: 5, cacheRead: 0.1, cacheWrite: 1.25 },
		contextWindow: 200_000,
		maxTokens: 64_000,
	},
	"openai/gpt-5.5": {
		id: "gpt-5.5",
		name: "GPT-5.5",
		api: "openai-responses",
		reasoning: true,
		input: ["text", "image"],
		cost: { input: 5, output: 30, cacheRead: 0.5, cacheWrite: 0 },
		contextWindow: 272_000,
		maxTokens: 128_000,
		thinkingLevelMap: { xhigh: "xhigh" },
		compat: { supportsLongCacheRetention: true },
	} as Partial<Model<Api>>,
	"google/gemini-3-pro": {
		id: "gemini-3-pro",
		name: "Gemini 3 Pro",
		api: "google-generative-ai",
		reasoning: true,
		input: ["text", "image"],
		cost: { input: 2, output: 12, cacheRead: 0.2, cacheWrite: 0 },
		contextWindow: 1_048_576,
		maxTokens: 65_536,
		thinkingLevelMap: { low: "LOW", high: "HIGH" },
	} as Partial<Model<Api>>,
};
const lookup: CatalogLookup = (p, id) => catalog[`${p}/${id}`] as Model<Api> | undefined;
const noCatalog: CatalogLookup = () => undefined;

test("normalizeBaseUrl accepts the forms people paste", () => {
	for (const u of ["http://gw:8080", "http://gw:8080/", "http://gw:8080/v1", "http://gw:8080/v1/", " gw:8080 "]) {
		assert.equal(normalizeBaseUrl(u), "http://gw:8080", u);
	}
	assert.equal(normalizeBaseUrl("https://ai.example.com/gw/v1"), "https://ai.example.com/gw");
});

test("resolveConfig: a stored /login wins, the environment fills in, no key is not configured", async () => {
	const env = (vars: Record<string, string>) => (n: string) => vars[n];
	assert.equal(await resolveConfig(undefined, env({})), undefined);
	// A URL alone means keyless access over the tailnet.
	assert.deepEqual(await resolveConfig(undefined, env({ TINY_AIGW_BASE_URL: BASE })), {
		baseUrl: BASE,
		apiKey: "",
		keyless: true,
		source: "keyless tailnet (TINY_AIGW_BASE_URL)",
	});

	assert.deepEqual(await resolveConfig(undefined, env({ TINY_AIGW_API_KEY: "tgw_a" })), {
		baseUrl: "http://localhost:8080",
		apiKey: "tgw_a",
		keyless: false,
		source: "TINY_AIGW_API_KEY",
	});
	// The repository's own names work too; pi's shape comes first.
	assert.deepEqual(await resolveConfig(undefined, env({ TINY_AIGW_KEY: "tgw_b", TINY_AIGW_URL: `${BASE}/v1` })), {
		baseUrl: BASE,
		apiKey: "tgw_b",
		keyless: false,
		source: "TINY_AIGW_KEY",
	});
	assert.equal(
		(await resolveConfig(undefined, env({ TINY_AIGW_API_KEY: "tgw_a", TINY_AIGW_KEY: "tgw_b" })))?.apiKey,
		"tgw_a",
	);
	// A stored credential wins field by field.
	const stored = { key: "tgw_stored", env: { TINY_AIGW_BASE_URL: "https://gw.example.com" } };
	assert.deepEqual(
		await resolveConfig(stored, env({ TINY_AIGW_API_KEY: "tgw_env", TINY_AIGW_BASE_URL: BASE })),
		{ baseUrl: "https://gw.example.com", apiKey: "tgw_stored", keyless: false, source: "stored credential" },
	);
	assert.equal(
		(await resolveConfig({ key: "tgw_stored" }, env({ TINY_AIGW_BASE_URL: BASE })))?.baseUrl,
		BASE,
		"a credential without a URL takes the environment's",
	);
});

test("an Anthropic-format model goes through /v1/messages with pi's Anthropic details", () => {
	const m = toPiModel(
		{
			id: "anthropic/claude-opus-4-7",
			format: "anthropic",
			upstream: "anthropic/claude-opus-4-7",
			context_length: 1_000_000,
			max_output_tokens: 128_000,
			reasoning: true,
			input_modalities: ["text", "image"],
			pricing: { input: 5, output: 25, cache_read: 0.5, cache_write: 6.25 },
		},
		BASE,
		lookup,
	);
	assert.deepEqual(m, {
		id: "anthropic/claude-opus-4-7",
		name: "Claude Opus 4.7",
		provider: "tiny-ai-gateway",
		api: "anthropic-messages",
		baseUrl: BASE, // the Anthropic client adds /v1/messages
		reasoning: true,
		input: ["text", "image"],
		cost: { input: 5, output: 25, cacheRead: 0.5, cacheWrite: 6.25 },
		contextWindow: 1_000_000,
		maxTokens: 128_000,
		thinkingLevelMap: { xhigh: "xhigh", max: "max" },
		compat: { forceAdaptiveThinking: true },
		promptCache: { short: 300 },
	});
});

test("the gateway's facts win over pi's catalog", () => {
	// A route whose fallback has a smaller window, with a configured price.
	const m = toPiModel(
		{
			id: "fast",
			format: "anthropic",
			upstream: "anthropic/claude-haiku-4-5-20251001", // dated: found without the date
			context_length: 100_000,
			max_output_tokens: 8_000,
			reasoning: false, // the configuration turned reasoning off
			input_modalities: ["text"],
			pricing: { input: 0.5, output: 2, cache_read: 0.05, cache_write: 0.6 },
		},
		BASE,
		lookup,
	);
	assert.equal(m.name, "fast", "a route keeps its own name");
	assert.equal(m.contextWindow, 100_000);
	assert.equal(m.maxTokens, 8_000);
	assert.equal(m.reasoning, false);
	assert.equal(m.thinkingLevelMap, undefined);
	assert.deepEqual(m.input, ["text"]);
	assert.deepEqual(m.cost, { input: 0.5, output: 2, cacheRead: 0.05, cacheWrite: 0.6 });
});

test("an OpenAI-format model goes through /v1/chat/completions", () => {
	const m = toPiModel({ id: "openai/gpt-5.5", format: "openai", upstream: "openai/gpt-5.5" }, BASE, lookup);
	assert.equal(m.api, "openai-completions", "the gateway has no Responses API");
	assert.equal(m.baseUrl, `${BASE}/v1`);
	// Facts the gateway left out come from pi's catalog.
	assert.equal(m.name, "GPT-5.5");
	assert.equal(m.reasoning, true);
	assert.equal(m.contextWindow, 272_000);
	assert.deepEqual(m.cost, { input: 5, output: 30, cacheRead: 0.5, cacheWrite: 0 });
	assert.deepEqual(m.thinkingLevelMap, { xhigh: "xhigh" }, "reasoning_effort is spelled the same in both OpenAI APIs");
	assert.deepEqual(m.compat, {
		supportsStore: false,
		supportsDeveloperRole: false,
		supportsReasoningEffort: true,
		supportsUsageInStreaming: true,
		supportsStrictMode: false,
		thinkingFormat: "openai",
		maxTokensField: "max_completion_tokens",
	});
});

test("a Gemini model is translated by the gateway; pi's Gemini-only thinking levels are not borrowed", () => {
	const m = toPiModel({ id: "gemini/gemini-3-pro", format: "gemini", upstream: "gemini/gemini-3-pro" }, BASE, lookup);
	assert.equal(m.api, "openai-completions");
	assert.equal(m.name, "Gemini 3 Pro", "gemini is google in pi's catalog");
	assert.equal(m.reasoning, true);
	assert.equal(m.thinkingLevelMap, undefined);
	assert.equal((m.compat as { maxTokensField?: string }).maxTokensField, "max_tokens");
});

test("a model nobody describes gets pi's defaults", () => {
	const m = toPiModel({ id: "local/llama-9b", format: "openai" }, BASE, noCatalog);
	assert.equal(m.name, "local/llama-9b");
	assert.equal(m.reasoning, false);
	assert.deepEqual(m.input, ["text"]);
	assert.deepEqual(m.cost, { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 });
	assert.equal(m.contextWindow, 128_000);
	assert.equal(m.maxTokens, 16_384);
	assert.equal((m.compat as { supportsReasoningEffort?: boolean }).supportsReasoningEffort, false);
	// A bare allowlist name has no format: the chat endpoint takes anything.
	assert.equal(toPiModel({ id: "some-model" }, BASE, noCatalog).api, "openai-completions");
});

test("maxTokens never exceeds the context window", () => {
	const m = toPiModel({ id: "x/y", context_length: 8_000, max_output_tokens: 32_000 }, BASE, noCatalog);
	assert.equal(m.maxTokens, 8_000);
});

test("toPiModels sorts and drops duplicate ids", () => {
	const list: GatewayModel[] = [{ id: "b/m" }, { id: "a/m" }, { id: "b/m" }];
	assert.deepEqual(
		toPiModels(list, BASE, noCatalog).map((m) => m.id),
		["a/m", "b/m"],
	);
});

test("withBaseUrl points a stored model at the gateway configured now", () => {
	const a = toPiModel({ id: "anthropic/x", format: "anthropic" }, BASE, noCatalog);
	const o = toPiModel({ id: "openai/x", format: "openai" }, BASE, noCatalog);
	assert.equal(withBaseUrl(a, "https://new").baseUrl, "https://new");
	assert.equal(withBaseUrl(o, "https://new").baseUrl, "https://new/v1");
	assert.equal(withBaseUrl(o, BASE), o, "unchanged when it already matches");
});

test("addIncludeReasoning asks for reasoning text only when reasoning is on", () => {
	assert.deepEqual(addIncludeReasoning({ model: "m", reasoning_effort: "high" }), {
		model: "m",
		reasoning_effort: "high",
		include_reasoning: true,
	});
	assert.deepEqual(addIncludeReasoning({ model: "m" }), { model: "m" });
	assert.deepEqual(addIncludeReasoning({ model: "m", reasoning_effort: "none" }), {
		model: "m",
		reasoning_effort: "none",
	});
});

test("fetchGatewayModels reads the list and names the fix when it cannot", async () => {
	const reply =
		(status: number, body: unknown): typeof fetch =>
		async (input, init) => {
			assert.equal(String(input), `${BASE}/v1/models`);
			assert.equal((init?.headers as Record<string, string>).authorization, "Bearer tgw_k");
			return new Response(JSON.stringify(body), { status });
		};
	const cfg = { baseUrl: BASE, apiKey: "tgw_k" };
	assert.deepEqual(
		await fetchGatewayModels(cfg, undefined, reply(200, { object: "list", data: [{ id: "a/b" }, { nope: 1 }] })),
		[{ id: "a/b" }],
	);
	await assert.rejects(fetchGatewayModels(cfg, undefined, reply(401, {})), /rejected the key.*virtual key/);
	await assert.rejects(fetchGatewayModels(cfg, undefined, reply(200, { hello: 1 })), /not return a model list/);
	const down: typeof fetch = async () => {
		throw new TypeError("fetch failed");
	};
	await assert.rejects(fetchGatewayModels(cfg, undefined, down), /Could not reach tiny-ai-gateway at http:\/\/gw:8080/);
});

test("fetchGatewayModels sends no authorization header when keyless", async () => {
	let seen: Record<string, string> | undefined;
	const spy: typeof fetch = async (_input, init) => {
		seen = init?.headers as Record<string, string>;
		return new Response(JSON.stringify({ data: [{ id: "a" }] }), { status: 200 });
	};
	await fetchGatewayModels({ baseUrl: BASE, apiKey: "" }, undefined, spy);
	assert.equal(seen && "authorization" in seen, false);
});
