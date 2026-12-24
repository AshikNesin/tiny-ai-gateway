/**
 * Make form for tiny-ai-gateway in Pi Roam: auto-discovers reachable gateways
 * on the user's Tailnet (e.g. `tiny-ai-gateway.<tailnet>.ts.net`), env, and
 * localhost, prefills the URL, shows whether Keyless (Tailnet) is ready, and
 * signs in with either a virtual key (`tgw_...`) or Keyless (Tailnet).
 */

import type { InputOf } from "@earendil-works/pi-roam/v1";
import { type AttemptId, flowOf } from "@earendil-works/pi-roam/v1/auth";
import {
	InputRow,
	type MakeProps,
	PickRow,
	RowList,
	RowNote,
	useAction,
	useHeld,
	useMakeState,
	useMessages,
} from "@earendil-works/pi-roam/v1/web";
import { SignInForm } from "@earendil-works/pi-roam/v1/web/auth";
import { useEffect, useRef, useState } from "react";
import { type DiscoveredGateway, GatewayDiscovery, GatewayProvider } from "./contract.ts";
import { DEFAULT_BASE_URL, hostOf } from "./gateway.ts";
import { messages } from "./messages.ts";

const GATEWAY_FLOW = flowOf(GatewayProvider);
const DISCOVERY_PARAMS = {} as const;
const NO_READ = [] as const;

export function GatewayMake({ onState, blocked, prefill }: MakeProps<InputOf<typeof GatewayProvider>>) {
	const { t } = useMessages(messages);
	const [address, setAddress] = useState(prefill?.baseUrl ?? DEFAULT_BASE_URL);
	const [done, setDone] = useState<AttemptId | undefined>(undefined);
	const [discovered, setDiscovered] = useState<readonly DiscoveredGateway[]>([]);
	const [scanning, setScanning] = useState(true);
	const userEdited = useRef(prefill?.baseUrl !== undefined);
	const startedScan = useRef(false);

	const discoveryHold = useHeld(GatewayDiscovery, DISCOVERY_PARAMS, NO_READ);
	const discoveryRef = discoveryHold.kind === "ready" ? discoveryHold.held : undefined;
	const discoverAction = useAction(discoveryRef?.plain);

	useEffect(() => {
		if (!discoveryRef || startedScan.current) return;
		startedScan.current = true;
		void discoverAction.run(async (ctx) => {
			try {
				const found = await discoveryRef.plain.discover({}, ctx);
				setDiscovered(found);
				if (!userEdited.current && found[0] !== undefined) {
					setAddress(found[0].url);
				}
			} finally {
				setScanning(false);
			}
		});
	}, [discoveryRef, discoverAction]);

	const host = hostOf(address);
	const matched = discovered.find((gw) => gw.url === address.trim());

	useMakeState(onState, () => {
		if (host === undefined) return { kind: "missing", line: t("checkAddress") };
		if (done === undefined) return { kind: "missing", line: t("finishSignIn") };
		return {
			kind: "ready",
			input: { baseUrl: address.trim(), attempt: done },
			name: host,
		};
	}, [address, done, host, t]);

	const handleAddressChange = (value: string) => {
		userEdited.current = true;
		setAddress(value);
	};

	const handlePickDiscovered = (url: string) => {
		userEdited.current = true;
		setAddress(url);
	};

	const note = scanning
		? t("discovering")
		: matched
			? matched.keyless
				? t("discoveredKeyless", matched.name, matched.modelCount)
				: t("discoveredNeedsKey", matched.name)
			: t("addressHint");

	return (
		<div data-tiny-aigw-make={blocked ? "blocked" : ""} inert={blocked}>
			<RowList>
				{discovered.length > 1 ? (
					<PickRow
						data={{ "data-tiny-aigw-make-discovered": "" }}
						label={t("discoveredPick")}
						onPick={handlePickDiscovered}
						options={discovered.map((gw) => ({
							value: gw.url,
							label: gw.keyless
								? t("discoveredOptionKeyless", gw.name, gw.modelCount)
								: t("discoveredOptionKey", gw.name),
						}))}
						presentation="dropdown"
						value={matched?.url ?? discovered[0]!.url}
					/>
				) : null}
				<InputRow
					data={{ "data-tiny-aigw-make-address": "" }}
					label={t("address")}
					onChange={handleAddressChange}
					placeholder={t("addressPlaceholder")}
					value={address}
				/>
			</RowList>
			<RowNote>{note}</RowNote>
			<SignInForm
				flow={GATEWAY_FLOW}
				name={t("title")}
				onDone={setDone}
				onUndone={() => setDone(undefined)}
				press="choices"
			/>
		</div>
	);
}
