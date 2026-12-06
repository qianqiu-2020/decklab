import {navigation} from './navigation';
import {records} from './records';
import {workspace} from './workspace';

export {navigation, records, workspace};

Object.assign(window, {
  DeckLabTerminalNavigation: navigation,
  DeckLabTerminalRecords: records,
  DeckLabTerminalWorkspace: workspace,
});
