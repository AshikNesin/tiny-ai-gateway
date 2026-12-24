import {
	arr,
	EpochMs,
	eq,
	type FacetHost,
	type JsonValue,
	json,
	method,
	nul,
	obj,
	type PiRoamPrincipal,
	queries,
	query,
	type Static,
	str,
	union,
	unknown,
} from "@earendil-works/pi-roam/v1";
import { ProviderId } from "@earendil-works/pi-roam/v1/providers";
import { AuthMode } from "./contract.ts";
import { gatewayPlugin } from "./plugin.ts";

/** Persisted catalog for one gateway provider: pi-ai model definitions + fetch timestamp (0 = never fetched). */
export const StoredCatalog = obj({
	models: arr(unknown()),
	checkedAt: EpochMs,
});
export type StoredCatalog = Static<typeof StoredCatalog>;

export const EMPTY_CATALOG: StoredCatalog = { models: [], checkedAt: 0 as EpochMs };

/** Public (non-secret) view of a gateway row returned by the live query. */
export const GatewayRow = obj({
	provider: ProviderId,
	baseUrl: str(),
	authMode: AuthMode,
	catalog: StoredCatalog,
});
export type GatewayRow = Static<typeof GatewayRow>;

/** Internal table storing each gateway provider's URL, Secrets token, auth mode, and cached model catalog. */
const Gateways = gatewayPlugin.table("gateways", {
	version: 1,
	columns: {
		provider: ProviderId,
		baseUrl: str(),
		token: str(),
		authMode: str(),
		catalog: json(StoredCatalog, { version: 1 }),
	},
	key: ["provider"],
});

/** Server-only store for tiny-ai-gateway providers. */
export const GatewayStore = gatewayPlugin.local("store", {
	version: 1,
	params: {},
	members: {
		rows: queries(GatewayRow, { one: obj({ provider: ProviderId }) }),
		create: method(
			obj({
				provider: ProviderId,
				baseUrl: str(),
				token: str(),
				authMode: AuthMode,
				catalog: StoredCatalog,
			}),
		),
		replaceCredential: method(
			obj({
				provider: ProviderId,
				token: str(),
				authMode: AuthMode,
			}),
		),
		setBaseUrl: method(obj({ provider: ProviderId, baseUrl: str() })),
		saveCatalog: method(obj({ provider: ProviderId, catalog: StoredCatalog })),
		remove: method(obj({ provider: ProviderId })),
		/** Server-only lookup of the Secrets token, baseUrl, and authMode for request authorization and model refresh. */
		credentialsOf: method(
			obj({ provider: ProviderId }),
			union([nul(), obj({ baseUrl: str(), token: str(), authMode: AuthMode })]),
		),
	},
});

function toAuthMode(value: string): AuthMode {
	return value === "keyless" ? "keyless" : "api_key";
}

/** Serves `GatewayStore` on the server host. */
export function serveGatewayStore(host: FacetHost<PiRoamPrincipal>): void {
	host.serve(GatewayStore, (_params, self) => {
		const gateways = self.table(Gateways);
		return {
			rows: self.queries(
				gateways,
				{
					map: ({ provider, baseUrl, authMode, catalog }) => ({
						provider,
						baseUrl,
						authMode: toAuthMode(authMode),
						catalog,
					}),
					reads: ["provider", "baseUrl", "authMode", "catalog"],
				},
				{
					one: ({ provider }: { provider: ProviderId }) =>
						query(Gateways).where((row) => eq(row.provider, provider)),
				},
			),
			create: ({ provider, baseUrl, token, authMode, catalog }, ctx) =>
				self.tx(async (tx) => {
					tx.put(gateways, { provider, baseUrl, token, authMode, catalog });
					return null;
				}, ctx),
			replaceCredential: ({ provider, token, authMode }, ctx) =>
				self.tx(async (tx) => {
					const existing = await tx.get(gateways, { provider });
					if (existing === undefined) return null;
					tx.put(gateways, { ...existing, token, authMode });
					return null;
				}, ctx),
			setBaseUrl: ({ provider, baseUrl }, ctx) =>
				self.tx(async (tx) => {
					const existing = await tx.get(gateways, { provider });
					if (existing === undefined) return null;
					tx.put(gateways, { ...existing, baseUrl });
					return null;
				}, ctx),
			saveCatalog: ({ provider, catalog }, ctx) =>
				self.tx(async (tx) => {
					const existing = await tx.get(gateways, { provider });
					if (existing === undefined) return null;
					tx.put(gateways, { ...existing, catalog: catalog as StoredCatalog & JsonValue });
					return null;
				}, ctx),
			remove: ({ provider }, ctx) =>
				self.tx(async (tx) => {
					tx.delete(gateways, { provider });
					return null;
				}, ctx),
			credentialsOf: ({ provider }, ctx) =>
				self.tx(async (tx) => {
					const row = await tx.get(gateways, { provider });
					if (row === undefined) return null;
					return { baseUrl: row.baseUrl, token: row.token, authMode: toAuthMode(row.authMode) };
				}, ctx),
		};
	});
}
