/**
 * Settings and status views for a tiny-ai-gateway provider in Pi Roam.
 *
 * Shows connection mode (Virtual key or Keyless Tailnet), discovered models
 * with Refresh, editable gateway URL, Sign in again (to rotate the virtual key
 * or switch auth mode), and Prompt Cache settings.
 */

import { Button, Stack, Text } from "@earendil-works/elanor-react";
import { type AttemptId, flowOf } from "@earendil-works/pi-roam/v1/auth";
import {
	ErrorLine,
	InputRow,
	RowList,
	RowNote,
	type ThingSettingsProps,
	useAction,
	useMessages,
	useMessageText,
	ValueRow,
} from "@earendil-works/pi-roam/v1/web";
import { SignInForm } from "@earendil-works/pi-roam/v1/web/auth";
import { ModelsRefreshedRow, ModelsRow, PromptCacheSettings } from "@earendil-works/pi-roam/v1/web/providers";
import { useEffect, useState } from "react";
import { GatewayProvider } from "./contract.ts";
import { isHttpAddress } from "./gateway.ts";
import { messages } from "./messages.ts";

const GATEWAY_FLOW = flowOf(GatewayProvider);

export const STATUS_READ = ["info", "authMode"] as const;
export const SETTINGS_READ = ["info", "models", "modelsRefreshedAt", "promptCache", "baseUrl", "authMode"] as const;

export function GatewayStatus({ held }: ThingSettingsProps<typeof GatewayProvider, typeof STATUS_READ>) {
	const { t } = useMessages(messages);
	const { authMode } = held.data;
	return <Text data-tiny-aigw-status={authMode}>{t(authMode === "keyless" ? "statusKeyless" : "statusApiKey")}</Text>;
}

export function GatewaySettings({
	thing,
	held,
	readOnly,
}: ThingSettingsProps<typeof GatewayProvider, typeof SETTINGS_READ>) {
	const { t } = useMessages(messages);
	const text = useMessageText();
	const { info, models, modelsRefreshedAt, promptCache, baseUrl, authMode } = held.data;

	const [draftUrl, setDraftUrl] = useState(baseUrl);
	const [showSignIn, setShowSignIn] = useState(false);

	useEffect(() => {
		setDraftUrl(baseUrl);
	}, [baseUrl]);

	const refresh = readOnly ? undefined : held.can.manage?.refreshModels;
	const refreshing = useAction(held.can.manage);
	const savingUrl = useAction(held.can.configure);
	const signingIn = useAction(held.can.manage);

	const canEditUrl = !readOnly && held.can.configure !== undefined;
	const canSignIn = !readOnly && held.can.manage !== undefined;
	const urlChanged = draftUrl.trim() !== baseUrl && isHttpAddress(draftUrl);

	const handleSignInDone = (attempt: AttemptId) => {
		void signingIn.run(async (ctx) => {
			await held.can.manage?.signInAgain({ attempt }, ctx);
			setShowSignIn(false);
		});
	};

	return (
		<Stack align="stretch" gap="small">
			<RowList data={{ "data-tiny-aigw-settings": "" }}>
				<ModelsRow models={models.rows} providerName={info.providerName} />
				<ModelsRefreshedRow
					refresh={
						refresh === undefined
							? undefined
							: { run: () => void refreshing.run((ctx) => refresh({}, ctx)), pending: refreshing.pending }
					}
					refreshedAt={modelsRefreshedAt}
				/>
				{canEditUrl ? (
					<InputRow
						data={{ "data-tiny-aigw-url": "" }}
						label={t("address")}
						onChange={setDraftUrl}
						placeholder={t("addressPlaceholder")}
						value={draftUrl}
					/>
				) : (
					<ValueRow label={t("address")} value={baseUrl} />
				)}
			</RowList>

			{canEditUrl && urlChanged ? (
				<Button
					disabled={savingUrl.pending}
					hierarchy="secondary"
					onClick={() =>
						void savingUrl.run(async (ctx) => {
							await held.can.configure?.setBaseUrl({ baseUrl: draftUrl.trim() }, ctx);
						})
					}
				>
					{t("saveUrl")}
				</Button>
			) : null}

			{authMode === "keyless" ? <RowNote>{t("keylessNotice")}</RowNote> : null}

			<ErrorLine
				text={
					refreshing.error ??
					savingUrl.error ??
					signingIn.error ??
					(info.catalog.kind === "failed" ? `${text(info.catalog.message)} ${info.catalog.details}` : undefined)
				}
			/>

			{canSignIn ? (
				showSignIn ? (
					<SignInForm
						flow={GATEWAY_FLOW}
						name={t("title")}
						onDone={handleSignInDone}
						onUndone={() => {}}
						press="choices"
					/>
				) : (
					<Button hierarchy="secondary" onClick={() => setShowSignIn(true)}>
						{t("signInAgain")}
					</Button>
				)
			) : null}

			<PromptCacheSettings
				promptCache={promptCache}
				provider={thing}
				set={readOnly ? undefined : held.can.manage?.setPromptCache}
			/>
		</Stack>
	);
}
