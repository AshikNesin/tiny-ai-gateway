import { defineFacet, Translations } from "@earendil-works/pi-roam/v1";
import { LanIcon, thingPage } from "@earendil-works/pi-roam/v1/web";
import { GatewayProvider } from "./contract.ts";
import { GatewayMake } from "./make.tsx";
import { messages } from "./messages.ts";
import { GatewaySettings, GatewayStatus, SETTINGS_READ, STATUS_READ } from "./settings.tsx";

export default defineFacet((_host, self) => {
	thingPage(self, GatewayProvider, {
		title: messages.message("title"),
		icon: LanIcon,
		views: [],
		configuration: true,
		make: { component: GatewayMake },
		status: { component: GatewayStatus, read: STATUS_READ },
		settings: { component: GatewaySettings, read: SETTINGS_READ },
	});
	self.contribute(Translations, messages.translations);
});
