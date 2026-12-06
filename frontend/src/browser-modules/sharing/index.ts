import {shareOrigin} from './address';
import {createAgentGrantDialog} from './agent-controller';
import type {Access, SelectedBoard} from './model';
import {createPageSharing} from './page-controller';
import {reply} from './transport';

export interface Sharing {
  selectionChanged(): void;
}

function mount(dialog: HTMLDialogElement): Sharing {
  const browser = window as Window & {
    DeckLabShareSelection?: SelectedBoard;
    DeckLabI18n: Window['DeckLabI18n'] & {setDefaultLocale?(locale?: string): void};
  };
  const selected = () => browser.DeckLabShareSelection?.();
  let access: Access = {};
  let loaded = false;
  const readAccess = () => access;
  const agent = createAgentGrantDialog(dialog, readAccess, selected);
  const page = createPageSharing(readAccess, () => loaded, selected, agent.open);
  browser.DeckLabPageShareOrigin = () => shareOrigin(access);

  async function loadAccess() {
    try {
      access = await reply<Access>(await browser.fetch('/api/access', {cache:'no-store'}), '读取授权失败');
      loaded = true;
      browser.DeckLabI18n?.setDefaultLocale?.(access.default_language);
      agent.update();
    } catch (_) {
      access = {};
      loaded = false;
    }
    page.paint();
  }

  page.paint();
  void loadAccess();
  return {selectionChanged:page.selectionChanged};
}

const dialog = window.document.getElementById('agent-share-dialog') as HTMLDialogElement | null;
if (dialog) Object.assign(window, {DeckLabSharing:mount(dialog)});
