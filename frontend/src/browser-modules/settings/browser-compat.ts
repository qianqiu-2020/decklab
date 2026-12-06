import {openWorkbenchSettings, type SettingsActions} from '.';
import {validateBrowser} from './transfer';

const browser = window as Window & {DeckLabControlSlots?: {open(): Promise<void>}};
const actions: SettingsActions = {openWiring: () => browser.DeckLabControlSlots?.open()};
const open = () => openWorkbenchSettings(actions);
const trigger = document.getElementById('b-settings') as HTMLButtonElement | null;
trigger?.addEventListener('click', async () => {
  trigger.disabled = true;
  try { await open(); }
  finally { trigger.disabled = false; }
});
Object.assign(window, {DeckLabSettings: {open, validateBrowser, setActivationDetails(show: SettingsActions['showActivation']) {
  actions.showActivation = show;
}}});
