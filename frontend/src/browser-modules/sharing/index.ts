import {shareOrigin} from './address';
import {createAgentGrantDialog} from './agent-controller';
import {createCollaboration} from './collaboration';
import type {Access, SelectedBoard} from './model';
import {createPageSharing} from './page-controller';

export function mountSharing(dialog: HTMLDialogElement, selected: SelectedBoard) {
  dialog.dataset.sharingMounted = 'true';
  let access: Access = {};
  let loaded = false;
  const readAccess = () => access;
  const collaborationDialog = window.document.getElementById('collaboration-dialog') as HTMLDialogElement | null;
  const agent = createAgentGrantDialog(dialog, readAccess, selected, () => collaboration?.open());
  const collaboration = collaborationDialog && createCollaboration(collaborationDialog, readAccess, () => agent.open('all'));
  const page = createPageSharing(readAccess, () => loaded, selected, agent.open, target => collaboration?.open(target));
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
      collaboration?.accessChanged();
      page.accessChanged();
    },
  };
}
