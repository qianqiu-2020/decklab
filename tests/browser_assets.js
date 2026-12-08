const fs = require('node:fs');
const path = require('node:path');
const {buildSync} = require('../frontend/node_modules/esbuild');

const checkout = path.resolve(__dirname, '..');
const cache = new Map();

function fixtureEntry(relative, root) {
  const match = /^\/?static\/([a-z-]+)\.js$/.exec(relative);
  if (!match) return null;
  const fixture = path.join(root, 'tests/frontend-fixtures', match[1] + '.ts');
  return fs.existsSync(fixture) ? fixture : null;
}

function hasAsset(relative, root = checkout) {
  return !!fixtureEntry(relative, root) || fs.statSync(path.join(root, relative), {throwIfNoEntry:false})?.isFile() === true;
}

// Isolated views use small browser entries that call the same components as app.js.
// Compile only what a fixture uses and keep the output out of the packaged static directory.
function readAsset(relative, root = checkout) {
  const fixture = fixtureEntry(relative, root);
  if (!fixture) return fs.readFileSync(path.join(root, relative));
  if (!cache.has(fixture)) {
    const {outputFiles} = buildSync({
      absWorkingDir:root, entryPoints:[fixture], bundle:true, format:'iife',
      target:'es2020', charset:'utf8', write:false,
    });
    cache.set(fixture, Buffer.from(outputFiles[0].contents));
  }
  return cache.get(fixture);
}

module.exports = {hasAsset, readAsset};
