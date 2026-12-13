'use strict';
// Build only the opted-in Go fixture. The station process receives neither the
// developer's environment nor a live station directory. Closing stdin ends it.
const {spawn, spawnSync} = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const {createInterface} = require('node:readline');

async function startStationFixture(pkg, name, env) {
  const root = path.resolve(__dirname, '..');
  const temporary = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-browser-station-'));
  const binary = path.join(temporary, process.platform === 'win32' ? 'fixture.exe' : 'fixture');
  let child, exited, closing, cleanup;
  const remove = () => cleanup ||= fs.promises.rm(temporary,{recursive:true, force:true, maxRetries:10, retryDelay:100});
  async function stop() {
    try {
      if (!child) return;
      child.stdin.end();
      const timer = setTimeout(() => child.kill('SIGKILL'), 8000);
      try {
        const code = await exited;
        if (code !== 0) throw new Error(name + ' did not shut down cleanly');
      } finally { clearTimeout(timer); }
    } finally {
      await remove();
    }
  }
  const close = () => closing ||= stop();
  try {
    const built = spawnSync('go', ['test', '-c', '-tags', 'decklab_registry_slice', '-modfile=registry-slice.mod',
      '-mod=readonly', '-o', binary, './internal/' + pkg],
      {cwd:path.join(root, 'native', 'mcp-gateway'), env:{...process.env, CGO_ENABLED:'1'}, stdio:'inherit'});
    if (built.error || built.status !== 0) throw built.error || new Error('Cannot build ' + name);
    child = spawn(binary, ['-test.run=^' + name + '$', '-test.timeout=5m'], {cwd:root,
      env:{PATH:'/usr/bin:/bin', LANG:'C.UTF-8', ...env, HOME:temporary, TMPDIR:temporary},
      stdio:['pipe','pipe','inherit']});
    exited = new Promise(resolve => child.once('close', resolve));
    exited.then(remove).catch(() => {}); // close() also awaits the cleanup and reports any failure.
    child.stdin.on('error', error => { if (error.code !== 'EPIPE') child.kill(); });
    const lines = createInterface({input:child.stdout});
    const ready = await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(name + ' startup timeout')), 30000);
      child.once('error', reject);
      lines.once('line', line => {
        clearTimeout(timer);
        try { resolve(JSON.parse(line)); }
        catch { reject(new Error(name + ' did not report a JSON endpoint')); }
      });
      lines.once('close', () => { clearTimeout(timer); reject(new Error(name + ' stopped before reporting readiness')); });
    });
    return {child, ready, close};
  } catch (error) {
    await close().catch(() => {});
    throw error;
  }
}

module.exports = {startStationFixture};
