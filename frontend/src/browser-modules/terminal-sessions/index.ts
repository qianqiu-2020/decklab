import {createAdbConnection} from './adb-connection';
import {createActivity, renderActivity} from './activity';
import {createArchiveTabs} from './archive-tabs';
import {create} from './controls';
import * as serialInput from './input-owner';
import {createSessionList} from './session-list';
import * as ssh from './ssh-connection';
import {mount as mountTaskStatus} from './task-status';

export const terminalSessions = {
  create, createAdbConnection, createActivity, createArchiveTabs, createSessionList, renderActivity,
  serialInput, ssh, mountTaskStatus,
};

Object.assign(window, {DeckLabTerminalSessions:terminalSessions});
