import {mountTitanXSetup} from './controller';

const dialog = document.getElementById('titanx-setup') as HTMLDialogElement | null;
if (dialog) mountTitanXSetup(dialog, window);
