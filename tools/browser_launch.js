'use strict';
if (!process.argv.includes('--installed-demo')) require('./prepare_frontend');
// Shared browser startup for isolated UI fixtures; retain bounded diagnostics.
const fs = require('node:fs');
const path = require('node:path');
const {spawn} = require('node:child_process');

function browserExecutable() {
  if (process.env.CHROME_BIN) return process.env.CHROME_BIN;
  if (process.platform !== 'win32') return '/usr/bin/google-chrome';
  for (const app of [['Microsoft', 'Edge', 'Application', 'msedge.exe'],
                     ['Google', 'Chrome', 'Application', 'chrome.exe']]) {
    for (const root of [process.env.ProgramFiles, process.env['ProgramFiles(x86)'], process.env.LOCALAPPDATA]) {
      if (root && fs.existsSync(path.join(root, ...app))) return path.join(root, ...app);
    }
  }
  throw new Error('Set CHROME_BIN to the installed Edge or Chrome executable');
}

async function launchBrowser(profile, extraArgs = []) {
  const chrome = spawn(browserExecutable(), [
    '--headless=new', '--no-sandbox', '--disable-dev-shm-usage', '--no-first-run',
    '--disable-gpu', '--remote-debugging-port=0', '--user-data-dir=' + profile,
    ...extraArgs, 'about:blank'], {stdio: ['ignore', 'ignore', 'pipe'], windowsHide: true});
  let diagnostics = '', launchError;
  chrome.stderr.on('data', chunk => { diagnostics = (diagnostics + chunk).slice(-8192); });
  chrome.on('error', error => { launchError = error; });
  const deadline = Date.now() + 40000;
  try {
    while (Date.now() < deadline) {
      if (launchError) throw launchError;
      if (chrome.exitCode !== null || chrome.signalCode !== null) {
        throw new Error('Chromium exited before its debugging endpoint was ready');
      }
      try {
        const port = fs.readFileSync(path.join(profile, 'DevToolsActivePort'), 'utf8').split('\n')[0];
        if (/^[0-9]+$/.test(port)) return {chrome, port};
      } catch (error) {
        if (error.code !== 'ENOENT') throw error;
      }
      await new Promise(resolve => setTimeout(resolve, 100));
    }
    throw new Error('Chromium debugging endpoint was not ready within 40 seconds');
  } catch (error) {
    chrome.kill('SIGTERM');
    throw new Error(error.message + (diagnostics ? '\nChromium stderr:\n' + diagnostics : ''));
  }
}

async function stopBrowser(chrome) {
  if (!chrome) return;
  for (const signal of ['SIGTERM', 'SIGKILL']) {
    if (chrome.exitCode !== null || chrome.signalCode !== null) return;
    const exited = await new Promise(resolve => {
      const finish = value => {
        clearTimeout(timer);
        chrome.removeListener('exit', onExit);
        resolve(value);
      };
      const onExit = () => finish(true);
      const timer = setTimeout(() => finish(false), signal === 'SIGTERM' ? 5000 : 2000);
      chrome.once('exit', onExit);
      chrome.kill(signal);
    });
    if (exited) return;
  }
  throw new Error('Chromium did not exit; its profile was retained');
}

module.exports = {browserExecutable, launchBrowser, stopBrowser};
