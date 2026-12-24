import assert from "node:assert/strict";
import { describe, it } from "node:test";
import type { Api, Model } from "@earendil-works/pi-roam/v1";
import {
	addIncludeReasoning,
	type CatalogLookup,
	fetchGatewayModels,
	type GatewayModel,
	hostOf,
	isHttpAddress,
	normalizeBaseUrl,
	PROVIDER_TYPE,
	toPiModel,
	toPiModels,
	withBaseUrl,
} from "../gateway.ts";

const emptyLookup: CatalogLookup = () => undefined;

describe("URL helpers", () => {
	it("validates http and https URLs", () => {
		assert.equal(isHttpAddress("https://tiny-ai-gateway.tail8073d.ts.net"), true);
		assert.equal(isHttpAddress("http://localhost:8080/v1"), true);
		assert.equal(isHttpAddress("ftp://example.com"), false);
		assert.equal(isHttpAddress("not-a-url"), false);
		assert.equal(hostOf("https://tiny-ai-gateway.tail8073d.ts.net/v1"), "tiny-ai-gateway.tail8073d.ts.net");
		assert.equal(hostOf("not-a-url"), undefined);
	});

	it("normalizes trailing slashes and /v1", () => {
		assert.equal(normalizeBaseUrl("https://gw.ts.net/v1/"), "https://gw.ts.net");
		assert.equal(normalizeBaseUrl("http://localhost:8080///"), "http://localhost:8080");
		assert.equal(normalizeBaseUrl("https://gw.ts.net/V1"), "https://gw.ts.net");
	});
});

describe("fetchGatewayModels", () => {
	it("sends Bearer token when apiKey is set", async () => {
		let seenAuth: string | null = null;
		let seenUrl = "";
		const models = await fetchGatewayModels(
			{ baseUrl: "https://gw.ts.net", apiKey: "tgw_secret" },
			undefined,
			async (input, init) => {
				seenUrl = String(input);
				seenAuth = new Headers(init?.headers).get("authorization");
				return new Response(JSON.stringify({ object: "list", data: [{ id: "smart", format: "anthropic" }] }), {
					status: 200,
					headers: { "content-type": "application/json" },
				});
			},
		);
		assert.equal(seenUrl, "https://gw.ts.net/v1/models");
		assert.equal(seenAuth, "Bearer tgw_secret");
		assert.equal(models.length, 1);
		assert.equal(models[0]?.id, "smart");
	});

	it("omits Authorization header in keyless Tailnet mode", async () => {
		let hasAuth = true;
		const models = await fetchGatewayModels(
			{ baseUrl: "https://gw.ts.net", apiKey: "" },
			undefined,
			async (_u, init) => {
				hasAuth = new Headers(init?.headers).has("authorization");
				return new Response(JSON.stringify({ object: "list", data: [{ id: "openai/gpt-5", format: "openai" }] }), {
					status: 200,
					headers: { "content-type": "application/json" },
				});
			},
		);
		assert.equal(hasAuth, false);
		assert.equal(models[0]?.id, "openai/gpt-5");
	});

	it("throws a clear error on 401", async () => {
		await assert.rejects(
			fetchGatewayModels({ baseUrl: "https://gw.ts.net", apiKey: "bad" }, undefined, async () => {
				return new Response("unauthorized", { status: 401 });
			}),
			/rejected the credentials \(401\)/,
		);
	});
});

describe("toPiModel and toPiModels", () => {
	it("routes Anthropic models to /v1/messages and OpenAI models to /v1/chat/completions", () => {
		const claude: GatewayModel = {
			id: "anthropic/claude-sonnet-4-6",
			format: "anthropic",
			upstream: "anthropic/claude-sonnet-4-6",
			context_length: 200_000,
			max_output_tokens: 64_000,
			reasoning: true,
			input_modalities: ["text", "image"],
			pricing: { input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 },
		};
		const gpt: GatewayModel = {
			id: "openai/gpt-5",
			format: "openai",
			upstream: "openai/gpt-5",
			context_length: 400_000,
			max_output_tokens: 128_000,
			reasoning: true,
		};

		const list = toPiModels([gpt, claude, claude], "https://gw.ts.net", emptyLookup);
		assert.equal(list.length, 2);
		assert.equal(list[0]?.id, "anthropic/claude-sonnet-4-6");
		assert.equal(list[0]?.api, "anthropic-messages");
		assert.equal(list[0]?.baseUrl, "https://gw.ts.net");
		assert.equal(list[0]?.provider, PROVIDER_TYPE);
		assert.deepEqual(list[0]?.input, ["text", "image"]);
		assert.deepEqual(list[0]?.cost, { input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75 });

		assert.equal(list[1]?.id, "openai/gpt-5");
		assert.equal(list[1]?.api, "openai-completions");
		assert.equal(list[1]?.baseUrl, "https://gw.ts.net/v1");
		assert.equal((list[1]?.compat as { maxTokensField?: string })?.maxTokensField, "max_completion_tokens");
	});

	it("keeps route aliases as their own display name even when upstream is in pi's catalog", () => {
		const catalogModel = {
			id: "claude-sonnet-4-6",
			name: "Claude Sonnet 4.6",
			api: "anthropic-messages",
			provider: "anthropic",
			baseUrl: "https://api.anthropic.com",
			reasoning: true,
			input: ["text", "image"],
			cost: { input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75 },
			contextWindow: 200_000,
			maxTokens: 64_000,
		} as Model<Api>;

		const route = toPiModel(
			{ id: "smart", format: "anthropic", upstream: "anthropic/claude-sonnet-4-6" },
			"https://gw.ts.net",
			(p, id) => (p === "anthropic" && id === "claude-sonnet-4-6" ? catalogModel : undefined),
		);
		assert.equal(route.name, "smart");
		assert.equal(route.contextWindow, 200_000);
		assert.equal(route.reasoning, true);
	});
});

describe("withBaseUrl and addIncludeReasoning", () => {
	it("updates baseUrl according to model api", () => {
		const anthropic = { api: "anthropic-messages", baseUrl: "http://old:8080" };
		const openai = { api: "openai-completions", baseUrl: "http://old:8080/v1" };
		assert.equal(withBaseUrl(anthropic, "https://new.ts.net").baseUrl, "https://new.ts.net");
		assert.equal(withBaseUrl(openai, "https://new.ts.net").baseUrl, "https://new.ts.net/v1");
	});

	it("adds include_reasoning when reasoning_effort is active", () => {
		assert.deepEqual(addIncludeReasoning({ model: "openai/o3", reasoning_effort: "high" }), {
			model: "openai/o3",
			reasoning_effort: "high",
			include_reasoning: true,
		});
		assert.deepEqual(addIncludeReasoning({ model: "openai/o3", reasoning_effort: "none" }), {
			model: "openai/o3",
			reasoning_effort: "none",
		});
	});
});
