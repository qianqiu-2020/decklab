import {boardControl, type BoardControlOptions, type OpenControlSlots} from '.';
import type {View} from './model';

const browser = window as Window & {DeckLabControlSlots?: {open: OpenControlSlots}};
function create<CurrentView extends View>(
  options: Omit<BoardControlOptions<CurrentView>, 'openSlots'> & {openSlots?: OpenControlSlots},
) {
  return boardControl.create({
    ...options,
    openSlots: options.openSlots ?? ((...args) => browser.DeckLabControlSlots?.open(...args)),
  });
}

Object.assign(window, {DeckLabBoardControl: {create}});
