import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { discoverGateways, parseTailscaleStatus } from "../discover.ts";

describe("parseTailscaleStatus", () => {
	it("extracts Self and Peer entries and strips trailing dots from DNSName", () => {
		const peers = parseTailscaleStatus(
			JSON.stringify({
				Self: { HostName: "laptop", DNSName: "laptop.tail8073d.ts.net.", Online: true },
				Peer: {
					a: { HostName: "tiny-ai-gateway", DNSName: "tiny-ai-gateway.tail8073d.ts.net.", Online: true },
					b: { HostName: "offline-gw", DNSName: "tiny-ai-gateway-old.tail8073d.ts.net.", Online: false },
				},
			}),
		);
		assert.equal(peers.length, 3);
		assert.deepEqual(peers[1], {
			hostName: "tiny-ai-gateway",
			dnsName: "tiny-ai-gateway.tail8073d.ts.net",
			online: true,
		});
		assert.equal(peers[2]?.online, false);
	});

	it("returns empty array on malformed JSON", () => {
		assert.deepEqual(parseTailscaleStatus("not json"), []);
	});
});

describe("discoverGateways", () => {
	it("discovers an online tiny-ai-gateway Tailnet peer over HTTPS and detects keyless readiness", async () => {
		const found = await discoverGateways({
			env: {},
			readTailscalePeers: async () => [
				{ hostName: "laptop", dnsName: "laptop.tail8073d.ts.net", online: true },
				{ hostName: "tiny-ai-gateway", dnsName: "tiny-ai-gateway.tail8073d.ts.net", online: true },
				{ hostName: "tiny-ai-gateway-dev", dnsName: "tiny-ai-gateway-dev.tail8073d.ts.net", online: false },
			],
			fetchImpl: async (input) => {
				const url = String(input);
				if (url === "https://tiny-ai-gateway.tail8073d.ts.net/health") {
					return new Response(JSON.stringify({ status: "ok" }), { status: 200 });
				}
				if (url === "https://tiny-ai-gateway.tail8073d.ts.net/v1/models") {
					return new Response(JSON.stringify({ object: "list", data: [{ id: "smart" }, { id: "fast" }] }), {
						status: 200,
					});
				}
				throw new Error("unreachable");
			},
		});

		assert.deepEqual(found, [
			{
				url: "https://tiny-ai-gateway.tail8073d.ts.net",
				name: "tiny-ai-gateway.tail8073d.ts.net",
				source: "tailnet",
				keyless: true,
				modelCount: 2,
			},
		]);
	});

	it("falls back to HTTP on Tailnet and marks keyless=false when /v1/models returns 401", async () => {
		const found = await discoverGateways({
			env: {},
			readTailscalePeers: async () => [
				{ hostName: "tiny-ai-gateway", dnsName: "tiny-ai-gateway.tail8073d.ts.net", online: true },
			],
			fetchImpl: async (input) => {
				const url = String(input);
				if (url === "http://tiny-ai-gateway.tail8073d.ts.net/health") {
					return new Response(JSON.stringify({ status: "ok" }), { status: 200 });
				}
				if (url === "http://tiny-ai-gateway.tail8073d.ts.net/v1/models") {
					return new Response("unauthorized", { status: 401 });
				}
				throw new Error("https unavailable");
			},
		});

		assert.deepEqual(found, [
			{
				url: "http://tiny-ai-gateway.tail8073d.ts.net",
				name: "tiny-ai-gateway.tail8073d.ts.net",
				source: "tailnet",
				keyless: false,
				modelCount: 0,
			},
		]);
	});

	it("falls back to MagicDNS short name and localhost when tailscale CLI is unavailable", async () => {
		const found = await discoverGateways({
			env: {},
			readTailscalePeers: async () => [],
			fetchImpl: async (input) => {
				const url = String(input);
				if (url === "http://127.0.0.1:8080/health") {
					return new Response(JSON.stringify({ status: "ok" }), { status: 200 });
				}
				if (url === "http://127.0.0.1:8080/v1/models") {
					return new Response("unauthorized", { status: 401 });
				}
				throw new Error("unreachable");
			},
		});

		assert.deepEqual(found, [
			{
				url: "http://127.0.0.1:8080",
				name: "127.0.0.1:8080",
				source: "local",
				keyless: false,
				modelCount: 0,
			},
		]);
	});

	it("prioritizes TINY_AIGW_BASE_URL ahead of Tailnet and local", async () => {
		const found = await discoverGateways({
			env: { TINY_AIGW_BASE_URL: "https://gw.example.com/v1/" },
			readTailscalePeers: async () => [],
			fetchImpl: async (input) => {
				const url = String(input);
				if (url === "https://gw.example.com/health" || url === "http://127.0.0.1:8080/health") {
					return new Response(JSON.stringify({ status: "ok" }), { status: 200 });
				}
				if (url === "https://gw.example.com/v1/models") {
					return new Response(JSON.stringify({ data: [{ id: "m1" }] }), { status: 200 });
				}
				return new Response("unauthorized", { status: 401 });
			},
		});

		assert.equal(found.length, 2);
		assert.equal(found[0]?.url, "https://gw.example.com");
		assert.equal(found[0]?.source, "env");
		assert.equal(found[1]?.source, "local");
	});
});
