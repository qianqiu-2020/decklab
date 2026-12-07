import {spawnSync} from 'node:child_process';
import {mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join, sep} from 'node:path';
import {fileURLToPath} from 'node:url';
import {banner, bundleAssets, bundleFleetDashboard} from './emit-assets.mjs';

const staticDir = new URL('../static/', import.meta.url);
const fleetDirectory = new URL('../decklab_fleet/ui/', import.meta.url);
const fleetDashboard = new URL('../decklab_fleet/ui/app.js', import.meta.url);
const stationPage = new URL('../index.html', import.meta.url);

const output = mkdtempSync(join(tmpdir(), 'decklab-frontend-'));

try {
  const compiler = new URL('node_modules/typescript/bin/tsc', import.meta.url);
  const config = new URL('tsconfig.json', import.meta.url);
  const result = spawnSync(process.execPath, [fileURLToPath(compiler), '-p', fileURLToPath(config),
    '--outDir', output], {stdio: 'inherit'});
  if (result.error) throw result.error;
  if (result.status !== 0) throw new Error('TypeScript compilation failed');

  const emitted = new Map(readdirSync(output, {recursive:true})
    .filter(file => file.endsWith('.js'))
    .map(file => [file.split(sep).join('/'), readFileSync(join(output, file), 'utf8')]));
  const bundles = bundleAssets(emitted);
  mkdirSync(staticDir, {recursive:true});
  mkdirSync(fleetDirectory, {recursive:true});
  const obsolete = readdirSync(staticDir).filter(file => file.endsWith('.js') && !bundles.has(file));
  const handWritten = obsolete.filter(file => !readFileSync(new URL(file, staticDir), 'utf8').startsWith(banner));
  if (handWritten.length) throw new Error(`Remove station scripts without TypeScript sources: ${handWritten.join(', ')}`);
  const page = readFileSync(stationPage, 'utf8');
  for (const [, file] of page.matchAll(/<script\b[^>]*\bsrc=["']\/static\/([^"']+\.js)["']/g)) {
    if (!bundles.has(file)) throw new Error(`Station page loads a script without TypeScript source: ${file}`);
  }
  const assets = [...bundles].map(([file, contents]) => [new URL(file, staticDir), contents]);
  assets.push([fleetDashboard, bundleFleetDashboard()]);
  for (const [target, contents] of assets) {
    writeFileSync(target, contents);
  }
  for (const file of obsolete) {
    rmSync(new URL(file, staticDir));
  }
} finally {
  rmSync(output, {recursive: true, force: true});
}
