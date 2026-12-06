import {createFileTransfer} from '.';

Object.assign(window, {DeckLabFileTransfer: createFileTransfer(window, {
  fetch: window.DeckLabUI.fetch,
  formatBytes: window.DeckLabUI.formatBytes,
  dialog: document.getElementById('file-transfer-dialog') as HTMLDialogElement,
  reviewDialog: document.getElementById('ft-review-dialog') as HTMLDialogElement,
})});
