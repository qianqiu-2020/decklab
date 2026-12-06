import {shareOrigin} from './address';
import {createAgentGrantDialog} from './agent-controller';
import type {Access, SelectedBoard} from './model';
import {createPageSharing} from './page-controller';

export function mountSharing(dialog: HTMLDialogElement, selected: SelectedBoard) {
  dialog.dataset.sharingMounted = 'true';
  let access: Access = {};
  let loaded = false;
  const readAccess = () => access;
  const agent = createAgentGrantDialog(dialog, readAccess, selected);
  const page = createPageSharing(readAccess, () => loaded, selected, agent.open);
  page.paint();
  return {
    selectionChanged: page.selectionChanged,
    origin: () => shareOrigin(access),
    updateAccess(snapshot: Access) {
      if (!loaded || access.default_language !== snapshot.default_language)
        window.DeckLabI18n?.setDefaultLocale?.(snapshot.default_language);
      access = snapshot;
      loaded = true;
      agent.accessChanged();
      page.accessChanged();
    },
  };
}
