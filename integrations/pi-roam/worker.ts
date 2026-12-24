/**
 * Worker facet for tiny-ai-gateway in Pi Roam.
 *
 * Registers `GatewayProvider` with the session harness and supplies its pi-ai
 * request code: Anthropic-format models go through `/v1/messages` (preserving
 * prompt caching and signed thinking blocks), and all others go through
 * `/v1/chat/completions` with `include_reasoning: true` when reasoning is on.
 */

import { type Api, defineFacet, type Model, type Provider } from "@earendil-works/pi-roam/v1";
import { anthropicMessagesApi, openAICompletionsApi, type StreamOptions } from "@earendil-works/pi-roam/v1/worker";
import { thingHarness } from "@earendil-works/pi-roam/v1/worker/harness";
import { ModelProviderCode } from "@earendil-works/pi-roam/v1/worker/providers";
import { GatewayProvider } from "./contract.ts";
import {
	addIncludeReasoning,
	normalizeBaseUrl,
	PROVIDER_NAME,
	PROVIDER_TYPE,
	URL_ENV_KEY,
	withBaseUrl,
} from "./gateway.ts";

function createWorkerProvider(): Provider {
	const anthropic = anthropicMessagesApi();
	const openai = openAICompletionsApi();
	const streamsFor = (model: Model<Api>) => (model.api === "anthropic-messages" ? anthropic : openai);

	const prepare = <O extends StreamOptions | undefined>(model: Model<Api>, options: O): [Model<Api>, O] => {
		const url = options?.env?.[URL_ENV_KEY];
		const target = url ? withBaseUrl(model, normalizeBaseUrl(url)) : model;
		if (target.api !== "openai-completions") return [target, options];
		const onPayload = options?.onPayload;
		const wrapped = {
			...options,
			onPayload: async (payload: unknown, pm: Model<Api>) =>
				addIncludeReasoning((await onPayload?.(payload, pm)) ?? payload),
		} as O;
		return [target, wrapped];
	};

	return {
		id: PROVIDER_TYPE,
		name: PROVIDER_NAME,
		auth: { apiKey: { name: "tiny-ai-gateway virtual key", resolve: async () => undefined } },
		chatApis: ["anthropic-messages", "openai-completions"],
		getModels: () => [],
		stream: (model, context, options) => {
			const [m, o] = prepare(model, options);
			return streamsFor(m).stream(m, context, o);
		},
		streamSimple: (model, context, options) => {
			const [m, o] = prepare(model, options);
			return streamsFor(m).streamSimple(m, context, o);
		},
	};
}

export default defineFacet((_host, self) => {
	thingHarness(self, GatewayProvider);
	let cached: Provider | undefined;
	self.contribute(ModelProviderCode, [
		{
			kind: GatewayProvider.name,
			load: async () => {
				cached ??= createWorkerProvider();
				return cached;
			},
		},
	]);
});
