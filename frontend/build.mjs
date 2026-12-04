import {spawnSync} from 'node:child_process';
import {existsSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join, sep} from 'node:path';
import {fileURLToPath} from 'node:url';
import ts from 'typescript';
import {bundleAssets} from './emit-assets.mjs';

const check = process.argv[2] === '--check';
if (process.argv.length !== (check ? 3 : 2)) {
  throw new Error('Usage: node frontend/build.mjs [--check]');
}
const staticDir = new URL('../static/', import.meta.url);

// The handwritten flash controller still calls TypeScript modules. Catch references
// to deleted functions while its remaining JavaScript is being migrated.
const flash = ts.createProgram([fileURLToPath(new URL('flashing.js', staticDir))], {
  allowJs: true, checkJs: true, noEmit: true, target: ts.ScriptTarget.ES2020
});
const nameErrors = flash.getSemanticDiagnostics().filter(item => [2304, 2448, 2454, 2552, 2580].includes(item.code));
if (nameErrors.length) {
  throw new Error(ts.formatDiagnostics(nameErrors, {
    getCurrentDirectory: ts.sys.getCurrentDirectory,
    getCanonicalFileName: name => name,
    getNewLine: () => '\n'
  }));
}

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
  for (const [file, contents] of bundleAssets(emitted)) {
    const target = new URL(file, staticDir);
    if (check) {
      // Git for Windows may materialize the same checked-in text with CRLF.
      const current = existsSync(target) ? readFileSync(target, 'utf8').replace(/\r\n/g, '\n') : '';
      if (current !== contents) stale.push(file);
    } else {
      writeFileSync(target, contents);
    }
  }
  if (stale.length) throw new Error(`Run npm --prefix frontend run build to update: ${stale.join(', ')}`);
} finally {
  rmSync(output, {recursive: true, force: true});
}
