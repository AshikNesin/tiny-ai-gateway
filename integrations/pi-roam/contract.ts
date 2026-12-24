import { arr, bool, editor, int, method, obj, oneOf, Server, type Static, str } from "@earendil-works/pi-roam/v1";
import { AttemptId } from "@earendil-works/pi-roam/v1/auth";
import { ModelProvider } from "@earendil-works/pi-roam/v1/providers";
import { messages } from "./messages.ts";
import { gatewayPlugin } from "./plugin.ts";

export { messages } from "./messages.ts";

/** How this gateway provider authenticates to tiny-ai-gateway. */
export const AuthMode = oneOf("api_key", "keyless");
export type AuthMode = Static<typeof AuthMode>;

/** A reachable tiny-ai-gateway discovered on Tailnet, environment, or localhost. */
export const DiscoveredGateway = obj({
	url: str(),
	name: str(),
	source: oneOf("tailnet", "env", "local"),
	keyless: bool(),
	modelCount: int(),
});
export type DiscoveredGateway = Static<typeof DiscoveredGateway>;

/** Server-side discovery of reachable tiny-ai-gateway instances for the Make form. */
export const GatewayDiscovery = gatewayPlugin.remote("discovery", {
	version: 1,
	params: {},
	hostAddress: () => Server(),
	admission: obj({}),
	state: {},
	methods: {
		discover: method(obj({}), arr(DiscoveredGateway)),
	},
});

/**
 * A tiny-ai-gateway model provider in Pi Roam.
 *
 * Implements `pi.providers.model-provider`: discovers every model the key (or
 * keyless Tailnet caller) may use from `GET /v1/models`, routes Anthropic
 * models through `/v1/messages` and all others through `/v1/chat/completions`.
 */
export const GatewayProvider = gatewayPlugin.thing("gateway", {
	implements: ModelProvider,
	version: 1,
	make: { atLeast: editor, for: "people" },
	input: obj({
		baseUrl: str({ min: 1, max: 2000 }),
		attempt: AttemptId,
	}),
	state: {
		baseUrl: str(),
		authMode: AuthMode,
	},
	methods: {
		/** Updates the gateway's base URL and refreshes its model list. */
		setBaseUrl: method(obj({ baseUrl: str({ min: 1, max: 2000 }) }), str()),
	},
	ticks: {
		configure: {
			label: messages.message("tickConfigure"),
			gives: ["setBaseUrl"],
		},
	},
});
