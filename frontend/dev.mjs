import {randomUUID} from 'node:crypto';
import {mkdirSync, renameSync, rmSync, watch, writeFileSync} from 'node:fs';
import {join, relative, resolve, sep} from 'node:path';
import {fileURLToPath} from 'node:url';
import ts from 'typescript';
import {bundleAssets, developmentClient} from './emit-assets.mjs';

const target = process.argv[2];
if (!target || process.argv.length !== 3) {
  throw new Error('Usage: node frontend/dev.mjs <temporary asset directory>');
}
const root = fileURLToPath(new URL('../', import.meta.url));
const config = join(root, 'frontend', 'tsconfig.json');
const output = resolve(target, 'static');
const emitRoot = resolve(target, 'typescript-output');
mkdirSync(output, {recursive:true});

const revision = {watcher:randomUUID(), reload:0, styles:{}};
let bundles = new Map();
let compiledFiles = new Map();
let ready = false;

function replace(filename, contents) {
  const temporary = filename + '.tmp';
  writeFileSync(temporary, contents);
  renameSync(temporary, filename);
}

function publish() {
  if (ready) replace(resolve(target, 'revision.json'), JSON.stringify(revision));
}

function reportDiagnostic(diagnostic) {
  const host = {
    getCanonicalFileName: name => name,
    getCurrentDirectory: () => root,
    getNewLine: () => '\n',
  };
  process.stderr.write(ts.formatDiagnostic(diagnostic, host));
}

function rebuild(builder) {
  let changed = false;
  try {
    const diagnostics = [...builder.getOptionsDiagnostics(), ...builder.getSyntacticDiagnostics()];
    diagnostics.forEach(reportDiagnostic);
    if (diagnostics.some(diagnostic => diagnostic.category === ts.DiagnosticCategory.Error)) return;

    const files = new Map(compiledFiles);
    const program = builder.getProgram();
    for (const [filename, {sources}] of files) {
      if (sources.some(name => !program.getSourceFile(name))) files.delete(filename);
    }
    const result = builder.emit(undefined, (filename, contents, _bom, _error, sources) => {
      if (!filename.endsWith('.js')) return;
      const key = relative(emitRoot, filename).split(sep).join('/');
      files.set(key, {contents, sources:sources?.map(file => file.fileName) || []});
    });
    result.diagnostics.forEach(reportDiagnostic);
    if (result.emitSkipped) return;

    const next = bundleAssets(new Map([...files].map(([filename, file]) => [filename, file.contents])));
    for (const [filename, contents] of next) {
      if (contents === bundles.get(filename)) continue;
      replace(join(output, filename), contents);
      changed = true;
    }
    for (const filename of bundles.keys()) {
      if (next.has(filename)) continue;
      rmSync(join(output, filename), {force:true});
      changed = true;
    }
    const client = files.get(developmentClient)?.contents;
    if (client && client !== compiledFiles.get(developmentClient)?.contents) {
      replace(join(target, 'reload-client.js'), client);
      changed = true;
    }
    compiledFiles = files;
    bundles = next;
    if (changed) revision.reload++;
  } catch (error) {
    process.stderr.write(String(error) + '\n');
  } finally {
    // A development page can start with the checked-in JS while the first edit is invalid.
    if (changed || !ready) {
      ready = true;
      publish();
    }
  }
}

// The source browser uses fast emit. The normal build still checks the types.
const host = ts.createWatchCompilerHost(config, {outDir:emitRoot, noCheck:true}, ts.sys,
  ts.createEmitAndSemanticDiagnosticsBuilderProgram, reportDiagnostic, () => {});
host.afterProgramCreate = rebuild;
const compiler = ts.createWatchProgram(host);

let debounce;
let refreshPage = false;
const styles = new Set();

function record(path) {
  if (path.endsWith('.css')) styles.add(path);
  else refreshPage = true;
  clearTimeout(debounce);
  debounce = setTimeout(() => {
    if (refreshPage) revision.reload++;
    for (const path of styles) revision.styles[path] = (revision.styles[path] || 0) + 1;
    styles.clear();
    refreshPage = false;
    publish();
  }, 45);
}

const watchers = [
  watch(root, (_event, filename) => {
    if (!filename || filename === 'index.html') record('/index.html');
  }),
  watch(join(root, 'static'), {recursive:true}, (_event, filename) => {
    if (!filename || /\.(html|js|css|svg|png)$/.test(filename)) {
      record('/static/' + (filename || '').split(sep).join('/'));
    }
  }),
];

function stop() {
  clearTimeout(debounce);
  for (const watcher of watchers) watcher.close();
  compiler.close();
  process.exit(0);
}

process.once('SIGINT', stop);
process.once('SIGTERM', stop);
