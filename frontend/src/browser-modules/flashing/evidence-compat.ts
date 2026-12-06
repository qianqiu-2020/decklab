// An already open older workbench checks this marker before loading flashing.js.
const browser = window as Window & {DeckLabFlashEvidence?: object};
browser.DeckLabFlashEvidence ??= {};

export {};
