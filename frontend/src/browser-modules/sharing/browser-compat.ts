import {mountSharing} from '.';
import type {Access, SelectedBoard} from './model';
import {reply} from './transport';

const browser = window as Window & {DeckLabShareSelection?: SelectedBoard};
const dialog = document.getElementById('agent-share-dialog') as HTMLDialogElement | null;
if (dialog && !dialog.dataset.sharingMounted) {
  const sharing = mountSharing(dialog, () => browser.DeckLabShareSelection?.());
  Object.assign(browser, {DeckLabSharing: sharing, DeckLabPageShareOrigin: sharing.origin});
  void browser.fetch('/api/access', {cache:'no-store'}).then(res => reply<Access>(res, '读取授权失败'))
    .then(sharing.updateAccess).catch(() => {});
}
