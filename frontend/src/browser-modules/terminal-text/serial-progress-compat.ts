import {createSerialProgress} from './serial-progress';

// The optional Node terminal worker loads this generated script with require().
Object.assign(window, {DeckLabSerialProgress: {create: createSerialProgress}});
