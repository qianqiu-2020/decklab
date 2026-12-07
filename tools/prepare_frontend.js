'use strict';

const {spawnSync} = require('node:child_process');
const path = require('node:path');

const python = process.env.PYTHON || (process.platform === 'win32' ? 'python' : 'python3');
const result = spawnSync(python, [path.join(__dirname, 'frontend_assets.py')], {stdio: 'inherit'});
if (result.error) throw result.error;
if (result.status !== 0) throw new Error('Could not prepare the DeckLab browser assets');
