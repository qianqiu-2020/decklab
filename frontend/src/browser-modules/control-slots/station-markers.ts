import {jack, portTitle, problem, samePort, type Inspection, type Marker, type StatusResult, type Target} from './station-status';
import type {Point3} from './station-plan';
import type {Plan} from './station-planner';

const {h} = window.preact;

export function markers(plan:Plan, rack:StatusResult, selected:Target, angle:Inspection['angle']): Marker[] {
  const points: Marker[] = [];
  const overview = angle === 'rack';
  const addPort = (target: Target) => {
    const {kind,layer} = target;
    const active = samePort(target,selected);
    const empty = layer && plan.boards[layer-1].board === 'empty';
    if (empty && kind !== 'control') return;
    const binding = kind === 'control' && problem(rack.reading(target));
    const point = jack(plan,target,angle === 'peer' || !!empty || overview && binding);
    const hint = rack.reading(target);
    points.push({id:kind+layer, target, hint, tone:hint.tone, active, point,
      caption:kind === 'controller' ? 'USB 09' : portTitle(target,plan), side:'right'});
  };
  if (overview) {
    // The flat view and keyboard navigation follow the rack from top to bottom.
    for (const {bay,name,device,activity,lan,control} of [...rack.rows].reverse()) {
      const {board,layer,rail} = bay;
      if (board === 'empty') continue;
      const alert = rack.issues.find(issue => issue.layer === layer);
      const target: Target = alert ?? {layer,kind:lan.ports ? 'lan' : 'uart'};
      const tone = alert ? rack.reading(alert).tone
        : device ? activity.tone : control.tone;
      points.push({id:'bay'+layer, target, caption:name || board, tone, activity:device && activity, active:selected.layer === layer,
        point:[-52,10,rail+11], side:'left'});
      if (lan.ports && !problem(lan) && !samePort({layer,kind:'lan'},selected)) addPort({layer,kind:'lan'});
    }
    for (const issue of rack.issues) if (!samePort(issue,selected)) addPort(issue);
  }
  if (!overview || !rack.message || problem(rack.reading(selected))) addPort(selected);
  return points;
}

function markerLabel({target,caption,activity,hint}:Marker) {
  const state = activity || hint;
  return [target.layer ? target.layer+'F' : '',caption,
    state && (window.DeckLabI18n?.translate(state.label) ?? state.label),state?.detail].filter(Boolean).join(' · ');
}

export function StationMarkers({inspect}: {inspect:Inspection}) {
  return h('div', {className:'station-markers'},
    inspect.markers.map(marker => {
      const {target,side,caption,tone,id,active,activity} = marker;
      const label = markerLabel(marker);
      return h('div', {key:id, className:'station-anchor', 'data-tone':tone, 'data-side':side, 'data-active':active},
        h('svg', {'aria-hidden':'true'}, h('path',{}), h('circle',{r:side === 'left' ? 3.5 : 8, onClick:() => inspect.pick(target,side === 'right')})),
        h('button', {type:'button', 'data-mark':id, 'aria-pressed':active,
          'aria-label':label, title:label, onClick:() => inspect.pick(target,side === 'right')},
          h('b', {'aria-hidden':'true'}, side === 'left' ? target.layer+'F' : tone === 'warn' || tone === 'bad' ? '!' : tone === 'good' ? '✓' : '◎'),
          h('span', {'data-i18n-ignore':''},caption),
          activity && h('em', {'data-tone':activity.tone},activity.label)));
    }));
}

// Position the HTML controls after each WebGL frame, including orbit, zoom and
// resize. Move the labels along each edge so a top view never stacks them.
export function placeMarkers(root: HTMLElement, pins:Marker[], project:(p:Point3) => number[]) {
  const w = root.clientWidth, h = root.clientHeight;
  if (!w || !h) return;
  const anchors = Array.from(root.querySelectorAll<HTMLElement>('.station-anchor'));
  const labels = pins.flatMap((pin,i) => {
    const el = anchors[i];
    if (!el) return [];
    const [x,y] = project(pin.point);
    el.hidden = x < 0 || x > w || y < 0 || y > h;
    return el.hidden ? [] : [{el, x, y, left:pin.side === 'left'}];
  });
  for (const left of [true,false]) {
    const list = labels.filter(p => p.left === left).sort((a,b) => a.y-b.y);
    // The recenter button occupies the upper left corner.
    const top = left ? 68 : 22;
    const bottom = left ? 30 : 22;
    const gap = Math.min(left ? 54 : 38, (h-bottom-top)/Math.max(list.length-1,1));
    let before = top-gap;
    for (const [i,{el,x,y}] of list.entries()) {
      const button = el.querySelector('button')!;
      const cy = before = Math.max(before+gap, Math.min(h-bottom-(list.length-1-i)*gap,y));
      const edge = w < 490 ? 6 : 14;
      const tx = left ? edge : w-edge-button.offsetWidth;
      const start = left ? tx+button.offsetWidth-1 : tx+1;
      const dx = start+(x-start)*.32, end = start+(x-start)*.68;
      button.style.transform = 'translate('+tx+'px,'+cy+'px) translateY(-50%)';
      const circle = el.querySelector('circle')!;
      circle.setAttribute('cx',String(x));
      circle.setAttribute('cy',String(y));
      el.querySelector('path')!.setAttribute('d','M'+start+','+cy+' H'+dx+' L'+end+','+y+' H'+x);
    }
  }
}
