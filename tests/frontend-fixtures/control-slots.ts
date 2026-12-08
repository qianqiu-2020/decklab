import {createControlSlots} from '../../frontend/src/browser-modules/control-slots';

Object.assign(window, {
  DeckLabControlSlots: createControlSlots(window, () => window.dispatchEvent(new Event('decklab-wiring-saved'))),
});
