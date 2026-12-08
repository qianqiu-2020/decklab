import {mountTitanXSetup} from '../../frontend/src/browser-modules/titanx-setup/controller';

const dialog = document.getElementById('titanx-setup') as HTMLDialogElement | null;
if (dialog) {
  const setup = mountTitanXSetup(dialog, window);
  Object.assign(window, {DeckLabTitanX:{open:() => setup.open(), openBoard:setup.open}});
}
