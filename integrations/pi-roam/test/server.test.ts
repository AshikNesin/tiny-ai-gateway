import assert from "node:assert/strict";
import { cp, mkdtemp, readdir, rm } from "node:fs/promises";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import type { AddressInfo } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { after, before, describe, it } from "node:test";
import { BACKGROUND_CONTEXT as context, type PiRoamPrincipal, type Reference, until } from "@earendil-works/pi-roam/v1";
import { type AttemptId, CredentialSignIn, flowOf } from "@earendil-works/pi-roam/v1/auth";
import { ModelProvider, type ProviderId } from "@earendil-works/pi-roam/v1/providers";
import { FileVaultKind } from "@earendil-works/pi-roam/v1/secrets";
import { OneThing } from "@earendil-works/pi-roam/v1/server";
import { ModelDefinitions } from "@earendil-works/pi-roam/v1/server/providers";
import { ids, owner, type TestServer, testServer, thingsStore } from "@earendil-works/pi-roam/v1/testing";
import { GatewayProvider } from "../contract.ts";
import { KEYLESS_PLACEHOLDER_KEY, keylessHeaders, URL_ENV_KEY } from "../gateway.ts";

/** Local stand-in for tiny-ai-gateway serving GET /v1/models. */
let modelsPayload: object[] = [];
const seenAuthHeaders: (string | undefined)[] = [];
let gatewayUrl = "";
const fakeGateway = createServer((req: IncomingMessage, res: ServerResponse) => {
	if (req.url === "/v1/models" && req.method === "GET") {
		seenAuthHeaders.push(req.headers.authorization);
		res.writeHead(200, { "content-type": "application/json" });
		res.end(JSON.stringify({ object: "list", data: modelsPayload }));
		return;
	}
	res.writeHead(404);
	res.end();
});

const FLOW = flowOf(GatewayProvider);

async function completeSignIn(
	s: TestServer,
	principal: Extract<PiRoamPrincipal, { kind: "person" }>,
	method: "api_key" | "keyless",
	key?: string,
): Promise<AttemptId> {
	return s.host.root(
		async (ctx) => {
			const signIn = await ctx.get(CredentialSignIn, {});
			const attempt = await signIn.start({ flow: FLOW, method }, ctx);
			if (method === "api_key") {
				await until(
					signIn.attempt,
					(a) => a !== null && a.attempt === attempt && a.status === "working" && a.prompt !== null,
					ctx,
				);
				const current = signIn.attempt.value;
				assert.ok(current && current.status === "working" && current.prompt, "expected secret prompt");
				await signIn.answer({ prompt: current.prompt.prompt, value: key ?? "" }, ctx);
			}
			await until(signIn.attempt, (a) => a !== null && a.attempt === attempt && a.status === "done", ctx);
			return attempt;
		},
		context,
		{ principal },
	);
}

describe("tiny-ai-gateway Pi Roam plugin", () => {
	let s: TestServer | undefined;
	let stagedDir: string | undefined;
	let things: Awaited<ReturnType<typeof thingsStore>>;
	let alice: Extract<PiRoamPrincipal, { kind: "person" }>;

	before(async () => {
		await new Promise<void>((resolve) => {
			fakeGateway.listen(0, "127.0.0.1", () => {
				fakeGateway.unref();
				const addr = fakeGateway.address() as AddressInfo;
				gatewayUrl = `http://127.0.0.1:${addr.port}`;
				resolve();
			});
		});

		// Stage a clean copy of the plugin directory without node_modules so
		// Chord's plugin scanner does not walk into @earendil-works/pi-roam's
		// own built-in plugins inside devDependencies.
		const pluginRoot = new URL("..", import.meta.url).pathname;
		stagedDir = await mkdtemp(join(tmpdir(), "tiny-aigw-plugin-"));
		for (const entry of await readdir(pluginRoot)) {
			if (entry === "node_modules" || entry === "test" || entry === ".npmrc") continue;
			await cp(join(pluginRoot, entry), join(stagedDir, entry), { recursive: true });
		}

		s = await testServer({ plugins: [stagedDir] }, context);
		things = await thingsStore(s.host, context);
		alice = await owner(s, context);
		// Wait for pi.secrets' built-in file vault seed to settle before writing credentials.
		await s.host.root(async (ctx) => {
			const vault = await ctx.get(OneThing, { kind: FileVaultKind.name });
			await until(vault.thing, (id) => id !== "", ctx);
		}, context);
	});

	after(async () => {
		try {
			await s?.close(context);
		} finally {
			if (stagedDir) await rm(stagedDir, { recursive: true, force: true });
			await new Promise<void>((resolve) => fakeGateway.close(() => resolve()));
		}
	});

	it("discovers models immediately on connect with a virtual key and authorizes requests", async () => {
		assert.ok(s);
		modelsPayload = [
			{
				id: "anthropic/claude-sonnet-4-6",
				format: "anthropic",
				upstream: "anthropic/claude-sonnet-4-6",
				context_length: 200_000,
				max_output_tokens: 64_000,
				reasoning: true,
				input_modalities: ["text", "image"],
				pricing: { input: 3, output: 15, cache_read: 0.3, cache_write: 3.75 },
			},
			{
				id: "openai/gpt-5",
				format: "openai",
				upstream: "openai/gpt-5",
				context_length: 400_000,
				max_output_tokens: 128_000,
				reasoning: true,
			},
		];
		seenAuthHeaders.length = 0;

		const attempt = await completeSignIn(s, alice, "api_key", "tgw_test_key");
		const made = await things.make(
			{
				kind: GatewayProvider.name,
				name: "My Gateway",
				workspace: things.pi,
				input: { baseUrl: `${gatewayUrl}/v1/`, attempt },
				by: { kind: "person", person: alice.person },
			},
			context,
		);
		const provider = ids.thing(made, ModelProvider) as ProviderId;

		assert.deepEqual(seenAuthHeaders, ["Bearer tgw_test_key"]);

		await s.host.root(
			async (ctx) => {
				const ref: Reference<typeof GatewayProvider.contract> = await ctx.get(
					GatewayProvider.contract,
					{ workspace: things.pi, thing: provider },
					{ readyTimeout: 5000 },
				);
				assert.equal(ref.baseUrl.value, gatewayUrl);
				assert.equal(ref.authMode.value, "api_key");
				assert.equal(ref.info.value.status, "signedIn");

				const watch = await ref.models.watch(context);
				assert.deepEqual(
					watch.value.rows.map((r) => r.model),
					["anthropic/claude-sonnet-4-6", "openai/gpt-5"],
				);
				await watch.stop();

				// A person does not hold the agent `use` tick (`authorize`).
				assert.equal(ref.authorize, undefined);

				// ModelDefinitions serves the full pi-ai definition to session workers.
				const defs = (await s!.host.registry(ModelDefinitions, ctx)).value.get(GatewayProvider.name)?.value;
				assert.ok(defs, "expected ModelDefinitions entry for GatewayProvider");
				const claudeDef = (await defs.definition(provider, "anthropic/claude-sonnet-4-6" as never, ctx)) as Record<
					string,
					unknown
				>;
				assert.equal(claudeDef.api, "anthropic-messages");
				assert.equal(claudeDef.baseUrl, gatewayUrl);

				// Refresh picks up newly added models.
				modelsPayload = [
					...modelsPayload,
					{ id: "smart", format: "anthropic", upstream: "anthropic/claude-sonnet-4-6" },
				];
				await ref.refreshModels!({}, ctx);
				const watchAfter = await ref.models.watch(context);
				assert.deepEqual(
					watchAfter.value.rows.map((r) => r.model),
					["anthropic/claude-sonnet-4-6", "openai/gpt-5", "smart"],
				);
				await watchAfter.stop();
			},
			context,
			{ principal: alice },
		);

		// Authorize runs under server/worker principal (agent `use` tick).
		await s.host.root(async (ctx) => {
			const ref = await ctx.get(
				GatewayProvider.contract,
				{ workspace: things.pi, thing: provider },
				{ readyTimeout: 5000 },
			);
			const auth = await ref.authorize!({}, ctx);
			assert.equal(auth.auth.apiKey, "tgw_test_key");
			assert.equal(auth.env?.[URL_ENV_KEY], gatewayUrl);
		}, context);
	});

	it("supports keyless Tailnet mode with no Authorization header", async () => {
		assert.ok(s);
		modelsPayload = [{ id: "smart", format: "openai" }];
		seenAuthHeaders.length = 0;

		const attempt = await completeSignIn(s, alice, "keyless");
		const made = await things.make(
			{
				kind: GatewayProvider.name,
				name: "Tailnet Gateway",
				workspace: things.pi,
				input: { baseUrl: gatewayUrl, attempt },
				by: { kind: "person", person: alice.person },
			},
			context,
		);
		const provider = ids.thing(made, ModelProvider) as ProviderId;

		assert.deepEqual(seenAuthHeaders, [undefined]);

		await s.host.root(
			async (ctx) => {
				const ref = await ctx.get(
					GatewayProvider.contract,
					{ workspace: things.pi, thing: provider },
					{ readyTimeout: 5000 },
				);
				assert.equal(ref.authMode.value, "keyless");
			},
			context,
			{ principal: alice },
		);

		await s.host.root(async (ctx) => {
			const ref = await ctx.get(
				GatewayProvider.contract,
				{ workspace: things.pi, thing: provider },
				{ readyTimeout: 5000 },
			);
			const auth = await ref.authorize!({}, ctx);
			assert.equal(auth.auth.apiKey, KEYLESS_PLACEHOLDER_KEY);
			assert.deepEqual(auth.auth.headers, keylessHeaders);
			assert.equal(auth.env?.[URL_ENV_KEY], gatewayUrl);
		}, context);
	});
});
