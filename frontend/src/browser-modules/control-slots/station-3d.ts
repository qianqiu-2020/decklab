// Loaded only while inspecting the 3D view. The planner owns all layout and cable data.
import * as T from 'three';
import {OrbitControls} from 'three/examples/jsm/controls/OrbitControls.js';
import {GLTFLoader} from 'three/examples/jsm/loaders/GLTFLoader.js';
import {MeshoptDecoder} from 'meshoptimizer/meshopt_decoder.module.js';
import {build, disposeObjects, position, prepareRack} from './station-geometry';
import type {Plan, StationView} from './station-planner';
import type {LineKind} from './station-plan';

export interface ViewOptions extends StationView {
  kind: LineKind | 'all';
  angle: number;
}

export async function loadRack(signal: AbortSignal) {
  const response = await fetch('/static/wiring/u4-rack.glb', {signal});
  if (!response.ok) throw new Error('Rack model HTTP ' + response.status);
  const loader = new GLTFLoader().setMeshoptDecoder(MeshoptDecoder);
  const {scene} = await loader.parseAsync(await response.arrayBuffer(), '');
  signal.throwIfAborted();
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
  ground.position.y = -1;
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
        const {plan, focus, angle, kind} = next;
        const moved = !previous || plan.hub !== previous.plan.hub || plan.pc !== previous.plan.pc ||
          plan.switchX !== previous.plan.switchX;
        if (moved) build(desk, plan);
        if (moved || kind !== previous?.kind || focus !== previous?.focus) {
          renderer.shadowMap.needsUpdate = true;
          scene.traverse(obj => {
            if (obj instanceof T.Mesh && obj !== ground) obj.castShadow = true;
            const {kind:wire, layer} = obj.userData;
            if (!wire || wire === 'supply') return;
            const matches = kind === 'all' || kind === wire || (kind === 'controller' && wire === 'control') ||
              (kind === 'power' && (wire === 'dcIn' || wire === 'hubPower'));
            obj.visible = matches && (!focus || !layer || layer === focus);
          });
        }
        if (fit || moved || angle !== previous?.angle) resetCamera(plan, angle);
        previous = next;
        renderer.render(scene, camera);
      } catch {
        failed();
      } finally {
        frame = 0;
      }
    });
  }
  function resetCamera({hub, pc, switchX}: Plan, angle: number) {
    const {clientWidth:w, clientHeight:h} = canvas;
    if (!w || !h) return;
    renderer.setSize(w, h, false);
    const close = angle >= 2;
    const span = close ? 385 : pc+495-switchX;
    const width = Math.max(span, (close ? 365 : angle === 1 ? 650 : 474)*w/h);
    const target = close ? position([0,58,136]) : position([(pc+switchX+200)/2,137,angle===1 ? 0 : 96]);
    controls.target.copy(target);
    const offsets = [[135,655,1250], [0,1600,1], [515,470,1040], [-420,480,-1100]];
    camera.position.fromArray(offsets[angle]).add(target);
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
