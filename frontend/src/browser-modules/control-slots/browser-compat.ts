import {createControlSlots} from '.';

Object.assign(window, {
  DeckLabControlSlots: createControlSlots(window, () => window.dispatchEvent(new Event('decklab-wiring-saved'))),
});
