/**
 * Auto-discovers reachable tiny-ai-gateway instances on the user's Tailnet,
 * environment variables, and localhost.
 *
 * Discovery order:
 *  1. `TINY_AIGW_BASE_URL` / `TINY_AIGW_URL` environment variables (if set).
 *  2. Online Tailscale peers from `tailscale status --json` whose hostname
 *     matches `tiny-ai-gateway` (exact match first, then prefix/substring).
 *  3. MagicDNS short name `tiny-ai-gateway` fallback when `tailscale` CLI is
 *     unavailable but MagicDNS search domains are configured.
 *  4. Localhost (`http://127.0.0.1:8080`).
 *
 * Each candidate is probed in parallel with `/health` and a keyless
 * `GET /v1/models` check so the Make form can prefill the exact URL and tell
 * the user immediately whether Keyless (Tailnet) mode is ready.
 */

import { execFile } from "node:child_process";
import { promisify } from "node:util";
import { isHttpAddress, normalizeBaseUrl } from "./gateway.ts";

const execFileAsync = promisify(execFile);

const TAILSCALE_BINARIES = [
	"tailscale",
	"/opt/homebrew/bin/tailscale",
	"/usr/local/bin/tailscale",
	"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
] as const;

const CLI_TIMEOUT_MS = 1_500;
const PROBE_TIMEOUT_MS = 2_000;

export type DiscoverySource = "tailnet" | "env" | "local";

export interface DiscoveredGateway {
	readonly url: string;
	readonly name: string;
	readonly source: DiscoverySource;
	readonly keyless: boolean;
	readonly modelCount: number;
}

export interface TailscalePeer {
	readonly hostName: string;
	readonly dnsName: string;
	readonly online: boolean;
}

export interface DiscoverOptions {
	readonly signal?: AbortSignal;
	readonly env?: Readonly<Record<string, string | undefined>>;
	readonly fetchImpl?: typeof fetch;
	readonly readTailscalePeers?: (signal?: AbortSignal) => Promise<readonly TailscalePeer[]>;
}

/** Parses `tailscale status --json` output into normalized peer entries. */
export function parseTailscaleStatus(rawJson: string): TailscalePeer[] {
	let parsed: unknown;
	try {
		parsed = JSON.parse(rawJson);
	} catch {
		return [];
	}
	if (typeof parsed !== "object" || parsed === null) return [];
	const root = parsed as Record<string, unknown>;
	const out: TailscalePeer[] = [];

	const addPeer = (entry: unknown, defaultOnline: boolean) => {
		if (typeof entry !== "object" || entry === null) return;
		const rec = entry as Record<string, unknown>;
		const hostName = typeof rec.HostName === "string" ? rec.HostName.trim() : "";
		const dnsName = typeof rec.DNSName === "string" ? rec.DNSName.trim().replace(/\.$/, "") : "";
		const online = typeof rec.Online === "boolean" ? rec.Online : defaultOnline;
		if (hostName || dnsName) out.push({ hostName, dnsName, online });
	};

	addPeer(root.Self, true);
	if (typeof root.Peer === "object" && root.Peer !== null) {
		for (const peer of Object.values(root.Peer as Record<string, unknown>)) {
			addPeer(peer, false);
		}
	}
	return out;
}

/** Runs `tailscale status --json` trying common install paths on macOS and Linux. */
export async function defaultReadTailscalePeers(signal?: AbortSignal): Promise<TailscalePeer[]> {
	for (const bin of TAILSCALE_BINARIES) {
		if (signal?.aborted) return [];
		try {
			const { stdout } = await execFileAsync(bin, ["status", "--json"], {
				timeout: CLI_TIMEOUT_MS,
				maxBuffer: 4 * 1024 * 1024,
				signal,
			});
			return parseTailscaleStatus(stdout);
		} catch {
			// Binary not found or Tailscale not running; try next path.
		}
	}
	return [];
}

/** True when a Tailscale peer looks like a tiny-ai-gateway node. */
function gatewayMatchRank(peer: TailscalePeer): number {
	const host = peer.hostName.toLowerCase();
	const label = peer.dnsName.split(".")[0]?.toLowerCase() ?? "";
	if (host === "tiny-ai-gateway" || label === "tiny-ai-gateway") return 0;
	if (host.startsWith("tiny-ai-gateway") || label.startsWith("tiny-ai-gateway")) return 1;
	if (host.includes("ai-gateway") || label.includes("ai-gateway")) return 2;
	return -1;
}

/** Probes one base URL: checks `/health` and keyless `GET /v1/models`. */
async function probeUrl(
	baseUrl: string,
	name: string,
	source: DiscoverySource,
	fetchImpl: typeof fetch,
	signal?: AbortSignal,
): Promise<DiscoveredGateway | undefined> {
	const timeout = AbortSignal.timeout(PROBE_TIMEOUT_MS);
	const combined = signal ? AbortSignal.any([signal, timeout]) : timeout;
	try {
		const health = await fetchImpl(`${baseUrl}/health`, {
			headers: { accept: "application/json" },
			signal: combined,
		});
		if (!health.ok) return undefined;
		const body = (await health.json().catch(() => null)) as { status?: unknown } | null;
		if (body?.status !== "ok") return undefined;
	} catch {
		return undefined;
	}

	// Probe keyless GET /v1/models (no Authorization header).
	let keyless = false;
	let modelCount = 0;
	try {
		const modelsRes = await fetchImpl(`${baseUrl}/v1/models`, {
			headers: { accept: "application/json" },
			signal: combined,
		});
		if (modelsRes.ok) {
			const list = (await modelsRes.json().catch(() => null)) as { data?: unknown } | null;
			if (list && Array.isArray(list.data)) {
				keyless = true;
				modelCount = list.data.length;
			}
		}
	} catch {
		// Keyless check failed; gateway is still reachable and may require a virtual key.
	}

	return { url: baseUrl, name, source, keyless, modelCount };
}

/** Probes a hostname over https:// first, falling back to http:// if HTTPS is not enabled. */
async function probeHost(
	host: string,
	source: DiscoverySource,
	fetchImpl: typeof fetch,
	signal?: AbortSignal,
): Promise<DiscoveredGateway | undefined> {
	const https = await probeUrl(`https://${host}`, host, source, fetchImpl, signal);
	if (https) return https;
	return probeUrl(`http://${host}`, host, source, fetchImpl, signal);
}

/** Discovers reachable tiny-ai-gateway instances on Tailnet, env, and localhost. */
export async function discoverGateways(options: DiscoverOptions = {}): Promise<DiscoveredGateway[]> {
	const env = options.env ?? process.env;
	const fetchImpl = options.fetchImpl ?? fetch;
	const readPeers = options.readTailscalePeers ?? defaultReadTailscalePeers;
	const signal = options.signal;

	type Task = { readonly priority: number; readonly run: () => Promise<DiscoveredGateway | undefined> };
	const tasks: Task[] = [];
	const seenKeys = new Set<string>();

	// 1. Explicit environment URL.
	for (const envName of ["TINY_AIGW_BASE_URL", "TINY_AIGW_URL"] as const) {
		const raw = env[envName]?.trim();
		if (raw && isHttpAddress(raw)) {
			const normalized = normalizeBaseUrl(raw);
			if (!seenKeys.has(normalized)) {
				seenKeys.add(normalized);
				const host = new URL(normalized).host;
				tasks.push({ priority: 0, run: () => probeUrl(normalized, host, "env", fetchImpl, signal) });
			}
		}
	}

	// 2. Tailscale peers matching tiny-ai-gateway.
	const peers = await readPeers(signal).catch(() => []);
	const matchingPeers = peers
		.filter((p) => p.online)
		.map((p) => ({ peer: p, rank: gatewayMatchRank(p) }))
		.filter((x) => x.rank >= 0)
		.sort((a, b) => a.rank - b.rank || a.peer.dnsName.localeCompare(b.peer.dnsName));

	for (const { peer, rank } of matchingPeers) {
		const host = peer.dnsName || peer.hostName;
		if (!host || seenKeys.has(host.toLowerCase())) continue;
		seenKeys.add(host.toLowerCase());
		tasks.push({ priority: 10 + rank, run: () => probeHost(host, "tailnet", fetchImpl, signal) });
	}

	// 3. MagicDNS short name fallback if Tailscale CLI returned no matching peer.
	if (matchingPeers.length === 0 && !seenKeys.has("tiny-ai-gateway")) {
		seenKeys.add("tiny-ai-gateway");
		tasks.push({ priority: 20, run: () => probeHost("tiny-ai-gateway", "tailnet", fetchImpl, signal) });
	}

	// 4. Local default gateway.
	const localUrl = "http://127.0.0.1:8080";
	if (!seenKeys.has(localUrl)) {
		seenKeys.add(localUrl);
		tasks.push({ priority: 30, run: () => probeUrl(localUrl, "127.0.0.1:8080", "local", fetchImpl, signal) });
	}

	const settled = await Promise.all(
		tasks.map(async (task) => ({ priority: task.priority, result: await task.run().catch(() => undefined) })),
	);

	const deduped = new Map<string, { priority: number; gw: DiscoveredGateway }>();
	for (const { priority, result } of settled) {
		if (!result) continue;
		const prev = deduped.get(result.url);
		if (!prev || priority < prev.priority) deduped.set(result.url, { priority, gw: result });
	}

	return [...deduped.values()]
		.sort((a, b) => {
			if (a.priority !== b.priority) return a.priority - b.priority;
			if (a.gw.keyless !== b.gw.keyless) return a.gw.keyless ? -1 : 1;
			return a.gw.name.localeCompare(b.gw.name);
		})
		.map((x) => x.gw);
}
