import type {bindUsbTopology} from '../../frontend/src/browser-modules/board-links/usb-topology';
import {deviceDirectory} from '../../frontend/src/browser-modules/device-directory/index';

const browser = window as Window & {DeckLabBoardLinks?: {bindUsbTopology: typeof bindUsbTopology}};
Object.assign(browser, {DeckLabDevices: {...deviceDirectory,
  bindUsbTopology: (...args: Parameters<typeof bindUsbTopology>) => browser.DeckLabBoardLinks?.bindUsbTopology(...args),
}});
