// Colors describe the supplied cables' female ends. Never infer the signal
// from the color of a jumper soldered to the board.
export const wireColors = {
  red: {name:'红线母头', color:'#b52337'},
  white: {name:'白线母头', color:'#fff'},
  green: {name:'绿线母头', color:'#057349'},
  black: {name:'黑线母头', color:'#182127'},
};

type SwitchBoard = 'pico' | 'muse-pi-pro';
type Pad = {key:'PWR' | 'RST' | 'FDL'; wire:keyof typeof wireColors; at:[number,number]; pin:string};

// In photo order, left to right within each switch. Number all six pads
// before selecting a slot so a given solder joint always keeps its number.
const pads: Record<SwitchBoard, Pad[]> = {
  pico: [
    {key:'PWR', wire:'green', at:[423,277], pin:'PWR 左脚 · POWERKEY'},
    {key:'PWR', wire:'black', at:[438,277], pin:'PWR 右脚 · GND'},
    {key:'FDL', wire:'white', at:[453,277], pin:'FDL 左脚 · GND'},
    {key:'FDL', wire:'red', at:[469,277], pin:'FDL 右脚 · REC'},
    {key:'RST', wire:'green', at:[483,277], pin:'RST 左脚 · RESET'},
    {key:'RST', wire:'black', at:[499,277], pin:'RST 右脚 · GND'},
  ],
  'muse-pi-pro': [
    {key:'PWR', wire:'black', at:[374,520], pin:'PWR 左脚 · GND'},
    {key:'PWR', wire:'green', at:[402,520], pin:'PWR 右脚 · POWERKEY'},
    {key:'RST', wire:'black', at:[374,545], pin:'RST 左脚 · GND'},
    {key:'RST', wire:'green', at:[402,545], pin:'RST 右脚 · RESET'},
    {key:'FDL', wire:'red', at:[374,568], pin:'FDL 左脚 · 隔离触点'},
    {key:'FDL', wire:'white', at:[402,568], pin:'FDL 右脚 · 隔离触点'},
  ],
};

export function switchPads(board: SwitchBoard, power: boolean) {
  return pads[board].map((pad, i) => ({...pad, position:i+1,
    connected:pad.key === 'FDL' || pad.key === (power ? 'PWR' : 'RST')}));
}
