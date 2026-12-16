import {caseAuthorAccess} from '../../frontend/src/browser-modules/board-tests/team-author-access';
import {mountSharing} from '../../frontend/src/browser-modules/sharing';
import type {Access, SelectedBoard} from '../../frontend/src/browser-modules/sharing/model';
import {reply} from '../../frontend/src/browser-modules/sharing/transport';

const browser = window as Window & {DeckLabShareSelection?: SelectedBoard};
Object.assign(browser, {caseAuthorAccess});
const dialog = document.getElementById('agent-share-dialog') as HTMLDialogElement | null;
if (dialog && !dialog.dataset.sharingMounted) {
  const sharing = mountSharing(dialog, () => browser.DeckLabShareSelection?.());
  Object.assign(browser, {DeckLabSharing: sharing, DeckLabPageShareOrigin: sharing.origin});
  void browser.fetch('/api/access', {cache:'no-store'}).then(res => reply<Access>(res, '读取授权失败'))
    .then(sharing.updateAccess).catch(() => {});
}
