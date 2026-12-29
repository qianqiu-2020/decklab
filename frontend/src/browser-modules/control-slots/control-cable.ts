import {wireColors} from './control-contacts';

const {h} = window.preact;

type Contact = {wire:keyof typeof wireColors; position:number};

// Draw only one Board socket. The cable colors end at the female connectors.
// A board's own tails may have completely different insulation colors.
export function ControlCable({slot, leads, header}: {slot:string; leads:Contact[]; header:boolean}) {
  const order = ['red','white','green','black'];
  const sockets = header ? leads : [...leads].sort((a,b) => order.indexOf(a.wire) - order.indexOf(b.wire));
  const controller = header ? 'translate(0 -19)' : undefined;
  const pinX = (n:number) => 208 + 20*(n-1);
  return h('svg', {className:'wiring-control-cable', viewBox:'0 0 454 204', role:'img',
    'aria-label':header
      ? 'ESP32 的一个 Board 口接一根专用 USB 控制线。红白绿黑四个母头分别插到 J14 对应的公针。'
      : 'ESP32 专用线的四个母头按线色区分。板端公头按按键和焊脚位置区分，飞线颜色不限。'},
    h('g', {fill:'#16334f', 'font-size':18, 'font-weight':650, 'text-anchor':'middle'},
      h('text', {x:85, y:25}, 'ESP32 · PCB1'),
      h('text', {x:253, y:25}, '母头看线色'),
      h('text', {x:389, y:25}, header ? 'J14 看位置' : '公头看焊点')),
    // The USB-A body and strain relief share a single outer jacket.
    h('g', {transform:controller},
      h('rect', {x:9, y:56, width:85, height:114, rx:7, fill:'#0b6156'}),
      h('path', {d:'M17 76H40L58 94M17 148H40L58 130', fill:'none', stroke:'#5ca892', 'stroke-width':3}),
      h('rect', {x:21, y:82, width:88, height:62, rx:4, fill:'#96a6b6', stroke:'#586876', 'stroke-width':2}),
      h('path', {d:'M24 86H90L83 95H24Z', fill:'#dfe7ed'}),
      h('rect', {x:85, y:87, width:23, height:52, rx:3, fill:'#091525'}),
      h('rect', {x:93, y:94, width:53, height:38, rx:6, fill:'#283746'}),
      h('path', {d:'M99 99H139M99 104H139', stroke:'#566673', 'stroke-width':2}),
      h('text', {x:52, y:119, 'text-anchor':'middle', fill:'#102c44', 'font-weight':700, 'font-size':16}, 'USB-A'),
      h('text', {x:61, y:194, 'text-anchor':'middle', fill:'#16334f', 'font-weight':650, 'font-size':18}, 'Board'+slot)),
    // J14 is a single header. Keep all 12 pins in the same order as the photo.
    header && h('g', {className:'wiring-j14-pins'},
      h('rect', {x:194, y:171, width:248, height:24, rx:3, fill:'#283747'}),
      Array.from({length:12}, (_,i) => h('rect', {key:i, 'data-pin':i+1, x:pinX(i+1)-2, y:150, width:4, height:21,
        rx:1, fill:'#eeb85e', stroke:'#926425'}))),
    sockets.map(({wire, position}, i) => {
      const color = wireColors[wire].color;
      const x = pinX(position);
      const y = 50 + i * 42;
      const path = header
        ? 'M166 '+(99-4*i)+' C197 '+(82-15*i)+' '+x+' '+(82-15*i)+' '+x+' 94'
        : 'M166 '+(113+(y-113)*.15)+' C205 '+(113+(y-113)*.15)+' 205 '+y+' 242 '+y;
      const socket = header ? 'translate('+x+' 91) rotate(90) scale(.72) translate(-239 0)' : 'translate(0 '+y+')';
      return h('g', {key:wire, 'data-contact':wire},
        h('path', {d:path, fill:'none', stroke:'#495664', 'stroke-width':9}),
        h('path', {d:path, fill:'none', stroke:color, 'stroke-width':6.5}),
        h('g', {transform:socket},
          h('rect', {x:239, y:-10, width:52, height:20, rx:2, fill:'#283747'}),
          h('rect', {x:244, y:-8, width:6, height:16, fill:color}),
          h('path', {d:'M254 -5H279', stroke:'#5e6b76', 'stroke-width':3}),
          h('rect', {x:281, y:-9, width:13, height:18, rx:2, fill:'#45586a'}),
          h('rect', {x:285, y:-4, width:7, height:8, fill:'#08121b', stroke:'#ecc481'}),
          h('path', {d:'M299 0H318', stroke:'#8595a5', 'stroke-dasharray':'3 3', 'stroke-width':2})),
        !header && h('g', {transform:'translate(0 '+y+')'},
          h('path', {d:'M355 -3H325L321 0L325 3H355Z', fill:'#eeb85e', stroke:'#926425'}),
          h('path', {d:'M364 0H430', stroke:'#8796a6', 'stroke-width':5}),
          h('rect', {x:352, y:-9, width:39, height:18, rx:2, fill:'#283747'})),
        h('g', {transform:header ? 'translate('+x+' 183) scale(.66)' : 'translate(430 '+y+')'},
          h('circle', {r:14, fill:'#15528b'}),
          h('text', {y:6, 'text-anchor':'middle', 'font-size':17, 'font-weight':700,
            fill:'#fff'}, String(position))));
    }),
    h('g', {transform:controller},
      h('rect', {x:141, y:99, width:38, height:28, rx:4, fill:'#1b2734'}),
      h('path', {d:'M149 101V125M155 101V125M161 101V125', stroke:'#536270', 'stroke-width':3})));
}
