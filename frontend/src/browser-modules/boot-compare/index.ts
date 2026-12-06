import {createBootComparison} from './controller';

const dialog = document.getElementById('boot-compare-dialog') as HTMLDialogElement | null;
if (dialog) window.DeckLabBootCompare = createBootComparison(dialog, window.preact, (input, init) => window.fetch(input, init));
