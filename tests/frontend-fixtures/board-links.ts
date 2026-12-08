import {renderDeviceInfo} from '../../frontend/src/browser-modules/board-links/device-info';
import {describeUsbPath, usbRate} from '../../frontend/src/browser-modules/board-links/usb-labels';
import {bindUsbTopology} from '../../frontend/src/browser-modules/board-links/usb-topology';

Object.assign(window, {DeckLabBoardLinks: {renderDeviceInfo, describeUsbPath, usbRate, bindUsbTopology}});
