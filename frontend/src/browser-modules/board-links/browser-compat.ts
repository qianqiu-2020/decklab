import {renderDeviceInfo as render} from './device-info';
import {describeUsbPath, usbRate} from './usb-labels';
import {bindUsbTopology} from './usb-topology';

const renderDeviceInfo: typeof render = (host, info, links, wiring) =>
  render(host, info, links, wiring, window.DeckLabTasks?.configuredControlRoute);

Object.assign(window, {DeckLabBoardLinks: {renderDeviceInfo, describeUsbPath, usbRate, bindUsbTopology}});
