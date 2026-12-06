import {mountDeviceAgent, type AgentBoard} from '.';

const browser = window as Window & {
  DeckLabDeviceAgent?: ReturnType<typeof mountDeviceAgent>;
  DeckLabShareSelection?: () => AgentBoard | null;
};
browser.DeckLabDeviceAgent ??= mountDeviceAgent(browser, () => browser.DeckLabShareSelection?.() ?? null);
