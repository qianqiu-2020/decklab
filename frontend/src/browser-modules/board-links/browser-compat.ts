import {renderDeviceInfo} from './device-info';
import {describeUsbPath, usbRate} from './usb-labels';
import {bindUsbTopology} from './usb-topology';

Object.assign(window, {DeckLabBoardLinks: {renderDeviceInfo, describeUsbPath, usbRate, bindUsbTopology}});
