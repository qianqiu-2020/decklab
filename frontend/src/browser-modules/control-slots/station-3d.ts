// Loaded only while inspecting the 3D view. The planner owns all layout and cable data.
import * as T from 'three';
import {OrbitControls} from 'three/examples/jsm/controls/OrbitControls.js';
import {GLTFLoader} from 'three/examples/jsm/loaders/GLTFLoader.js';
import {MeshoptDecoder} from 'meshoptimizer/meshopt_decoder.module.js';
import {build, disposeObjects, position, prepareRack} from './station-geometry';
import type {Plan, StationView} from './station-planner';
import {musePiPro, type LineKind, type Point3} from './station-plan';

export interface ViewOptions extends StationView {
  kind: LineKind | 'all';
  angle: number;
  travel: number;
  inspect?: boolean;
  project?: (pointToScreen:(p:Point3) => number[]) => void;
}

// The last two views isolate the board from the frame. In particular the
// downward-facing Pico power socket cannot be seen from above a stacked tray.
function closeUp({focus, angle, kind, plan}: ViewOptions) {
  const pcb = angle === 5;
  const com = plan.boards[focus-1]?.board === 'CoM260';
  const target = (p: Point3, offset: Point3, span: number, height: number) =>
    ({target:position(p), offset, span, height});
  if (pcb) {
    if (kind === 'control') return target([0,1,23],[12,85,610],72,51);
    if (kind === 'controller') return target([9,74,21],[220,310,-500],85,62);
    return target([0,36,23],kind === 'power' ? [370,660,225] : [330,410,560],146,125);
  }
  const line = plan.routes.find(r => r.layer === focus && r.kind === kind);
  const bay = plan.boards[focus-1];
  if (bay?.board === musePiPro) {
    if (kind === 'control') return target([22,28,bay.z],[10,540,158],42,32);
    if (kind === 'uart') return target([25,79,bay.z+5],[40,515,175],43,33);
    if (kind === 'usb' || kind === 'power') return target([-31,83.79,bay.z],[-480,285,96],65,48);
    if (kind !== 'lan') return target([0,50,bay.z],[-195,490,240],152,136);
  }
  if (line && (kind === 'control' || kind === 'uart')) {
    if (com) return target([-14,92,line.conductors[0].points[0][2]],[45,310,-520],87,57);
    if (kind === 'control') return target([line.port === 0 ? 37 : 31,97,line.conductors[0].points[0][2]],[60,540,190],58,43);
    return target([43,32,line.conductors[0].points[0][2]-3],[95,-660,-245],55,41);
  }
  if (line && kind === 'lan') return target(line.points[0],[158,280,452],94,70);
  if (line && kind === 'power' && !com) return target(line.points[0],[230,-490,365],78,64);
  if (line) return target(line.points[0],[140,195,530],86,67);
  return target([0,52,plan.boards[focus-1].z],com ? [165,430,270] : [150,-490,245],182,153);
}

export async function loadRack(signal: AbortSignal) {
  const response = await fetch('/static/wiring/u4-rack.glb', {signal});
  if (!response.ok) throw new Error('Rack model HTTP ' + response.status);
  const loader = new GLTFLoader().setMeshoptDecoder(MeshoptDecoder);
  const {scene, scenes} = await loader.parseAsync(await response.arrayBuffer(), '');
  signal.throwIfAborted();
  // The K1 board lives in its own scene so a standalone GLB viewer does
  // not draw a second board on top of the default Pico.
  if (scenes[1]) scene.add(...scenes[1].children);
  prepareRack(scene);
  return scene;
}

export function mount(canvas: HTMLCanvasElement, rack: T.Group, failed: () => void) {
  const renderer = new T.WebGLRenderer({canvas, antialias:true});
  renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2));
  const camera = new T.OrthographicCamera(-1, 1, 1, -1, 1, 6000);
  const controls = new OrbitControls(camera, canvas);
  controls.maxPolarAngle = Math.PI/2 - .02;
  controls.minZoom = .45;
  controls.maxZoom = 5;
  const scene = new T.Scene();
  const desk = new T.Group();
  scene.background = new T.Color('#edf3f7');
  const sun = new T.DirectionalLight('#fffaf2', 2.02);
  sun.position.set(-280, 860, 390);
  // The desk is static while orbiting. Render a single shadow map per cable layout.
  const ground = new T.Mesh(new T.PlaneGeometry(6000, 4000), new T.ShadowMaterial({opacity:.12, color:'#294563'}));
  ground.rotation.x = -Math.PI / 2;
  ground.position.y = -5.61;
  ground.receiveShadow = true;
  sun.castShadow = renderer.shadowMap.enabled = true;
  renderer.shadowMap.type = T.PCFSoftShadowMap;
  renderer.shadowMap.autoUpdate = false;
  sun.shadow.mapSize.set(1024, 1024);
  Object.assign(sun.shadow.camera, {left:-880, right:2048, top:760, bottom:-890, far:2500});
  sun.shadow.camera.updateProjectionMatrix();
  sun.shadow.bias = -.0004;
  scene.add(rack, desk, ground, sun, new T.HemisphereLight(0xffffff, 0xe3eeff, 2.1));

  let frame = 0;
  let next: ViewOptions;
  let previous: ViewOptions | undefined;
  let fit = true;
  function schedule() {
    if (frame) return;
    frame = requestAnimationFrame(() => {
      try {
        const {plan, focus, angle, kind, travel, inspect} = next;
        const moved = !previous || inspect !== previous.inspect || plan.hub !== previous.plan.hub || plan.pc !== previous.plan.pc ||
          plan.switchX !== previous.plan.switchX || plan.acrylic !== previous.plan.acrylic ||
          plan.bays !== previous.plan.bays || plan.slot0 !== previous.plan.slot0;
        const selection = kind !== previous?.kind || focus !== previous?.focus;
        if (moved) build(desk, plan, inspect);
        if (moved || selection || angle !== previous?.angle || travel !== previous?.travel) {
          renderer.shadowMap.needsUpdate = true;
          const selected = plan.boards[focus-1];
          const board = angle === 4 && focus > 0 && selected.board !== 'empty';
          const pcb = angle === 5;
          const rackOnly = angle === 7;
          const peripheral = angle === 8 || angle === 9;
          const pulling = angle === 6 && focus > 0 && selected.board !== 'empty';
          ground.visible = !(board || pcb);
          controls.maxPolarAngle = board ? Math.PI-.02 : Math.PI/2-.02;
          scene.traverse(obj => {
            if (obj instanceof T.Mesh && obj !== ground) obj.castShadow = true;
            const {kind:wire, layer, part} = obj.userData;
            const lead = obj.parent?.userData;
            const disconnected = pulling && lead?.layer === focus && lead.kind !== 'dcIn';
            if (part) {
              obj.visible = peripheral ? false : board ? layer === focus && part !== 'tray' && !(kind === 'control' && part === 'cooler')
                : !pcb || part === 'pcb1';
              if ((part === 'tray' && plan.boards[layer-1].board === 'empty') ||
                  (obj.userData.board && obj.userData.board !== plan.boards[layer-1].board) ||
                  (obj.userData.acrylic !== undefined && obj.userData.acrylic !== plan.acrylic[layer-1])) {
                obj.visible = false;
              }
              // Named hardware groups are in metres under the scaled GLB root.
              const slide = pulling && layer === focus;
              obj.parent!.position.z = obj.userData.rest + (slide ? travel/1000 : 0);
              if (part === 'tray' && obj instanceof T.Mesh && obj.morphTargetInfluences) {
                obj.morphTargetInfluences[0] = slide ? 1 : 0;
              }
            } else if (obj.parent?.name === 'Desk') {
              obj.visible = peripheral ? obj.name === (angle === 9 ? 'Ethernet-switch' : 'Hub-10') : (wire !== 'supply' ||
                (kind === 'power' || kind === 'all') && (pulling || !focus || focus === layer));
            } else if (obj.name === 'Lead' && obj instanceof T.Mesh) {
              // Show only the near end of the cable in a connector close-up.
              // Tube segments are sampled at one millimetre along the jacket.
              const geo = obj.geometry as T.TubeGeometry;
              const {radialSegments,tubularSegments} = geo.parameters;
              const count = radialSegments*6;
              const route = obj.parent!.userData.kind;
              const ethernet = inspect && route === 'lan' && board;
              const keep = rackOnly ? Math.min(24,tubularSegments) : ethernet ? Math.min(185,tubularSegments)
                : board || pcb ? Math.min(55,tubularSegments) : tubularSegments;
              const end = pcb ? route === 'dcIn' || route === 'power' : route === 'control';
              obj.visible = !disconnected && !peripheral;
              geo.setDrawRange(end ? count*(tubularSegments-keep) : 0,count*keep);
            } else if (obj.name === 'Board-end') {
              // Leave only the short soldered tails on the board.
              const tail = selected?.board === 'Pico' && (lead?.kind === 'power' || lead?.kind === 'control') ||
                selected?.board === musePiPro && lead?.kind === 'control';
              obj.visible = !pcb && !peripheral && (!disconnected || tail);
              obj.position.z = disconnected ? travel : 0;
              for (const child of obj.children) {
                if (child.name === 'DC-plug' || child.name === 'Fixed-half') child.visible = !disconnected;
              }
            } else if (obj.name === 'PCB1-end') {
              obj.visible = !board && !peripheral && (!rackOnly || kind === 'controller');
            } else if (obj.name === 'Desk' || obj.name === 'Desk-end') {
              obj.visible = !board && !pcb && !rackOnly;
            } else if (obj.name === 'PCB1-jacks') {
              obj.visible = !board && !peripheral;
            } else if (wire) {
              if (inspect) {
                obj.visible = wire === kind && layer === focus;
                return;
              }
              const matches = kind === 'all' || kind === wire ||
                (kind === 'power' && (wire === 'dcIn' || wire === 'hubPower' ||
                  wire === 'usb' && plan.boards[layer-1].board === musePiPro));
              const onController = wire === 'control' || wire === 'controller' || wire === 'dcIn' ||
                (wire === 'power' && plan.boards[layer-1].switched);
              // Three.js only hides objects when visible is exactly false.
              obj.visible = matches && (!pcb || onController) && (!board || (layer > 0 && wire !== 'dcIn')) &&
                (pulling || !focus || !layer || layer === focus || (pcb && wire !== 'control'));
            }
          });
        }
        if (fit || moved || angle !== previous?.angle || (angle >= 4 && angle <= 6 && selection)) resetCamera(next);
        previous = next;
        renderer.render(scene, camera);
        next.project?.(p => {
          const v = position(p).project(camera);
          return [(v.x+1)*canvas.clientWidth/2, (1-v.y)*canvas.clientHeight/2];
        });
      } catch {
        failed();
      } finally {
        frame = 0;
      }
    });
  }
  function resetCamera(options: ViewOptions) {
    const {plan:{pc,switchX},angle,focus} = options;
    const {clientWidth:w, clientHeight:h} = canvas;
    if (!w || !h) return;
    renderer.setSize(w, h, false);
    const detail = angle === 7 ? {target:position([0,53,137]), offset:[285,285,1300], span:355, height:330}
      : angle === 8 ? {target:position([options.plan.hub,35,23]), offset:[-24,780,65], span:215, height:260}
      : angle === 9 ? {target:position([switchX,21,13]), offset:[35,610,795], span:218, height:131}
      : angle === 5 || (angle === 4 && focus) ? closeUp(options) : null;
    const close = angle >= 2;
    const span = angle === 6 ? 455 : close ? 385 : pc+495-switchX;
    const width = detail ? Math.max(detail.span, detail.height*w/h) : Math.max(span, (close ? 365 : angle === 1 ? 650 : 474)*w/h);
    const target = angle === 6 ? position([0,0,145]) : close ? position([0,58,142])
      : position([(pc+switchX+200)/2,137,angle===1 ? 0 : 96]);
    controls.target.copy(detail?.target ?? target);
    const offsets = [[135,655,1250], [0,1600,1], [515,470,1040], [-420,480,-1100]];
    camera.position.fromArray(detail?.offset ?? offsets[angle] ?? [870,455,710]).add(controls.target);
    Object.assign(camera, {left:-width/2, right:width/2, top:width*h/w/2, bottom:-width*h/w/2, zoom:1});
    camera.updateProjectionMatrix();
    controls.update();
    fit = false;
  }
  function reset() { fit = true; schedule(); }
  const observer = new ResizeObserver(reset);
  observer.observe(canvas);
  controls.addEventListener('change', schedule);
  canvas.addEventListener('webglcontextlost', failed);
  return {
    update(options: ViewOptions) { next = options; schedule(); },
    reset,
    dispose() {
      observer.disconnect();
      canvas.removeEventListener('webglcontextlost', failed);
      controls.dispose();
      cancelAnimationFrame(frame);
      disposeObjects(scene);
      sun.shadow.dispose();
      renderer.dispose();
      renderer.forceContextLoss();
    },
  };
}
