import type {bindUsbTopology} from '../board-links/usb-topology';
import {deviceDirectory} from './index';

const browser = window as Window & {DeckLabBoardLinks?: {bindUsbTopology: typeof bindUsbTopology}};
Object.assign(browser, {DeckLabDevices: {...deviceDirectory,
  bindUsbTopology: (...args: Parameters<typeof bindUsbTopology>) => browser.DeckLabBoardLinks?.bindUsbTopology(...args),
}});
