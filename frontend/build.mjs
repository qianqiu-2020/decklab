import {spawnSync} from 'node:child_process';
import {existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join, sep} from 'node:path';
import {fileURLToPath} from 'node:url';
import {bundleAssets, bundleFleetDashboard} from './emit-assets.mjs';

const check = process.argv[2] === '--check';
if (process.argv.length !== (check ? 3 : 2)) {
  throw new Error('Usage: node frontend/build.mjs [--check]');
}
const staticDir = new URL('../static/', import.meta.url);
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

  const stale = [];
  const emitted = new Map(readdirSync(output, {recursive:true})
    .filter(file => file.endsWith('.js'))
    .map(file => [file.split(sep).join('/'), readFileSync(join(output, file), 'utf8')]));
  const bundles = bundleAssets(emitted);
  const handWritten = readdirSync(staticDir).filter(file => file.endsWith('.js') && !bundles.has(file));
  if (handWritten.length) throw new Error(`Remove station scripts without TypeScript sources: ${handWritten.join(', ')}`);
  const page = readFileSync(stationPage, 'utf8');
  for (const [, file] of page.matchAll(/<script\b[^>]*\bsrc=["']\/static\/([^"']+\.js)["']/g)) {
    if (!bundles.has(file)) throw new Error(`Station page loads a script without TypeScript source: ${file}`);
  }
  const assets = [...bundles].map(([file, contents]) => [new URL(file, staticDir), contents]);
  assets.push([fleetDashboard, bundleFleetDashboard(emitted)]);
  for (const [target, contents] of assets) {
    if (check) {
      // Git for Windows may materialize the same checked-in text with CRLF.
      const current = existsSync(target) ? readFileSync(target, 'utf8').replace(/\r\n/g, '\n') : '';
      if (current !== contents) stale.push(fileURLToPath(target));
    } else {
      writeFileSync(target, contents);
    }
  }
  if (stale.length) throw new Error(`Run npm --prefix frontend run build to update: ${stale.join(', ')}`);
} finally {
  rmSync(output, {recursive: true, force: true});
}
