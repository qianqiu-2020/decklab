'use strict';
// Real bundled xterm + Chromium, isolated HTTP fixtures. No decklab or board access.
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const http = require('node:http');
const {launchBrowser, stopBrowser} = require('./browser_launch');
const root = path.resolve(__dirname, '..');
const profile = fs.mkdtempSync(path.join(os.tmpdir(), 'decklab-browser-'));
const mobileTerminal = process.argv.includes('--mobile-terminal-only');
const archivePreviewOwner = process.argv.includes('--archive-preview-only');
const serialIdentify = process.argv.includes('--serial-identify-only');
const wiringHint = process.argv.includes('--uart-wiring-only');
let wiringData = '';
const serialInputs = [];
const posts = [], errors = [];
const identifyPosts = [], identifyReplies = [];
const probeSettingsReplies = {GET:[], POST:[]};
const probeSettingsPosts = [], grantPosts = [], sshConnectPosts = [];
// This private fixture store survives page reloads. Only username/status metadata
// goes through /api/devices; passwords never appear in a fixture API response.
const savedSshCredentials = new Map(), sshAuthentications = [], fixtureSshSessions = [];
// Flash fixtures exercise the real UI only. No executor or physical board runs.
const flashPlans = [], flashSubmissions = [], flashRecords = [], flashRecoveryPosts = [];
const flashTargetReads = [];
const flashCalibrations = [];
const hardwarePosts = [];
const boardControlFixture = process.argv.includes('--board-control-only')
  ? require('./browser_board_control').fixture() : null;
const catalogue = process.argv.includes('--flash-catalogue-only') ? require('./browser_flash_catalogue').fixture() : null;
const inspectedCatalogue = process.argv.includes('--flash-inspected-catalogue-only')
  ? require('./browser_flash_catalogue').inspectedFixture() : null;
const companionInputs = process.argv.includes('--flash-companions-only') ? require('./browser_flash_companions').fixture() : null;
const usbBoard = process.argv.includes('--usb-board-only');
const cardFlash = usbBoard || process.argv.includes('--usb-cards-only') ? require('./browser_usb_cards').fixture() : null;
const partitionInputs = process.argv.includes('--flash-partitions-only') ? require('./browser_flash_partition_inputs').fixture() : null;
const imageInputs = process.argv.includes('--flash-image-inputs-only') ? require('./browser_flash_image_inputs').fixture() : null;
const flashTarget = process.argv.includes('--flash-target-only') ? require('./browser_flash_target').fixture() : null;
const flashActions = process.argv.includes('--flash-actions-only') ? require('./browser_flash_actions').fixture() : null;
const fastSource = process.argv.includes('--fast-source-only') ? require('./browser_fast_source').fixture() : null;
const eeprom = process.argv.includes('--flash-eeprom-only') ? require('./browser_flash_eeprom').fixture() : null;
const fileTransfer = process.argv.includes('--file-transfer-only') ? require('./browser_file_transfer').fixture() : null;
const caseEditor = process.argv.includes('--board-case-editor-only') ? require('./browser_board_case_editor').fixture() : null;
const agentReplayOnly = process.argv.includes('--agent-replay-only');
const visualHistoryOnly = process.argv.includes('--visual-history-only');
const teamCasesOnly = process.argv.includes('--team-cases-only');
const commandHistory = process.argv.includes('--command-history-only') ? require('./browser_command_history').fixture() : null;
const extensionChannels = process.argv.includes('--extension-channels-only') ? require('./browser_extension_channels').fixture() : null;
const clipboardWrites = process.argv.includes('--terminal-clipboard-only') ? [] : null;
const historyFixture = process.argv.includes('--activity-history-only') ? require('./browser_activity_history') : null;
const flashDeletedArtifacts = new Set(), flashDeletePosts = [];
const imageDeleteFixture = process.argv.includes('--flash-image-delete-only');
const flashUsbTargets = [2, 3].map(port => ({target_id:'fixture-usb-' + port,
  target_generation:'fixture-generation-' + port, label:'模拟 USB 下载设备 ' + port,
  serial:'', mode:'loader', usb:{port_path:[1, port]}}));
const flashArtifact = {id:'aaaaaaaaaaaaaaaaaaaaaaaa', name:'模拟镜像 · fixture.img', size:1048576, sha256:'a'.repeat(64)};
const alternateFlashArtifact = {id:'bbbbbbbbbbbbbbbbbbbbbbbb', name:'第二份模拟镜像 · alternate.img', size:2097152, sha256:'b'.repeat(64)};
const flashStorages = ['emmc', 'nvme'].map(id => ({id, name:id.toUpperCase(), size:8589934592,
  partitions:[{id:'rootfs', name:'rootfs', size:4294967296}]}));
const norFixturePlan = {id:'nor-final-fixture',ready:true,confirm_after_prepare:true,write_layout:true,
  writes:[{storage:'active',partition:'layout',kind:'layout',target:'mtd',size:967},
    {storage:'active',partition:'fsbl',kind:'partition',offset:131072,size:465504}],
  erase_ranges:[{storage:'active',offset:0,size:8388608}],
  warnings:['浏览器模拟：NOR 固件恢复会擦除 env；包内 EC 升级不执行。']};
const probeByKey = new Map();
const probeSettings = {mode: 'linux', command: '', default_command: "printf 'HOST=%s\\n' \"$(hostname)\""};
const terminalWorkspaceMode = process.argv.includes('--terminal-workspace-only');
let stallFirstTerminalStream = terminalWorkspaceMode;
let serialPayload = null;
const serialLiveChunks = [];
const fixtures = [
  { key: 'musepi2', serial: 'a1b2c3d4e5f60101', state: 'online', alive: true, dev: '/dev/ttyUSB0', hostname: 'bianbu-k3' },
  { key: 'riscv-118', serial: '26abd51e5bc2dbe1', state: 'offline', alive: false, last_dev: '/dev/ttyUSB4' },
  { key: 'milkv2', serial: '0061020304050607', state: 'online', alive: true, dev: '/dev/ttyUSB2', hostname: 'bianbu' },
  { key: 'milkv', serial: 'boot-0e9badc5-706a-4421-93a7-50e76cc240a6', state: 'online', alive: true, dev: '/dev/ttyUSB1', hostname: 'k1' },
  { key: 'unprovisioned-demo', serial: '', state: 'pending', alive: true, dev: '/dev/ttyUSB3', by_path: 'pci-usb-0:4.2.3' },
].map(d => ({ ...d, label: d.key, connection_id: 'test-' + d.key,
  ssh_settings: {saved: false, user: 'root'},
  bytes: 8192, probes: 0, last_seen: Date.now() / 1000,
  info: ['milkv2', 'milkv'].includes(d.key) ? { serial: d.serial, reported_serial: '0123456789ABCDEF',
    serial_source: d.key === 'milkv' ? 'boot-marker' : 'soc-sysfs', identity_status: 'provisional' } : {} }));
if (mobileTerminal) fixtures.find(item => item.key === 'milkv2').label = 'demo-pico-itx-console-02';
if (commandHistory) commandHistory.attach(fixtures[0]);
if (extensionChannels) extensionChannels.attach(fixtures);
if (wiringHint) Object.assign(fixtures[0], {bytes:0, info:{model:'SpacemiT K1 MUSE-Pi-Pro'},
  serial_health:{wiring_hint:'no-output', wiring_off:0}});
// Use the same simulated case owner and board as the native demo replay tests.
if (agentReplayOnly) Object.assign(fixtures[0], {key:'demo-k3',serial:'DEMO-002',label:'Pico-ITX',connection_id:'test-demo-k3'});
if (serialIdentify) Object.assign(fixtures[1], {key:'pending-com', label:'Bench A', serial:'', by_path:'COM17', management_mode:'board',
  state:'pending', alive:true, dev:'COM17', connection_id:'com-17', attachment_label:'Bench A'});
const log = '<script>globalThis.injected = true</script>\n'
  + '2026-09-19 command: uname -a\nLinux bianbu 6.6.63 riscv64\n'
  + '2026-09-19 10:00:00  root@bianbu:~# uname -a\nLinux riscv64\n'
  + '2026-09-19 10:01:00  root@bianbu:~# dmesg | tail -1\nready\n';
const server = http.createServer((req, res) => {
  const u = new URL(req.url, 'http://localhost');
  res.setHeader('Cache-Control', 'no-store');
  const json = data => { res.setHeader('Content-Type', 'application/json'); res.end(JSON.stringify(data)); };
  function sendProbeSettings(defaultReply) {
    const reply = ({status = 200, result} = {}) => {
      res.statusCode = status;
      json(result === undefined ? defaultReply() : result);
    };
    const deferred = probeSettingsReplies[req.method].shift();
    if (deferred) deferred(reply); else reply();
  }
  if (fileTransfer?.serve(req, res, u, json)) return;
  if (companionInputs?.serve(req, res, u, json)) return;
  if (cardFlash?.serve(req, res, u, json)) return;
  if (partitionInputs?.serve(req, res, u, json)) return;
  if (imageInputs?.serve(req, res, u, json)) return;
  if (flashTarget?.serve(req, res, u, json)) return;
  if (flashActions?.serve(req, res, u, json)) return;
  if (caseEditor?.serve(req, res, u, json)) return;
  if (commandHistory?.serve(req, u, json)) return;
  if (extensionChannels?.serve(req, res, u, json)) return;
  if (eeprom?.serve(req, res, u, json)) return;
  if (inspectedCatalogue?.serve(req, res, u, json)) return;
  if (boardControlFixture?.serve(req, res, u, json) || catalogue?.serve(req, res, u, json) || fastSource?.serve(req, res, u, json)) return;
  if (req.method === 'POST') {
    posts.push(u.pathname);
    if (serialIdentify && ['/api/switch-mode', '/api/session-send'].includes(u.pathname)) {
      let body = '';
      req.setEncoding('utf8');
      req.on('data', chunk => { body += chunk; });
      req.on('end', () => {
        const data = JSON.parse(body);
        if (u.pathname === '/api/session-send') {
          serialInputs.push(data);
          return json({ok:true, written:Buffer.byteLength(data.data)});
        }
        const port = fixtures[1];
        if (port.connection_id !== data.connection_id || port.key !== data.key ||
            port.by_path !== data.by_path || data.management_mode !== 'port') {
          res.statusCode = 409;
          return json({ok:false, error:'connection changed'});
        }
        Object.assign(port, {key:'interface-example', connection_id:'fixed-17', management_mode:'port',
          state:'online', port_alias:'DUT17', label:'DUT17'});
        json({ok:true, device_key:port.key, connection_id:port.connection_id, by_path:port.by_path, management_mode:'port'});
      });
      return;
    }
    if (clipboardWrites && u.pathname === '/api/session-send') {
      let body = '';
      req.on('data', chunk => { body += chunk; });
      req.on('end', () => { clipboardWrites.push(JSON.parse(body)); json({ok:true}); });
      return;
    }
    if (u.pathname === '/api/desktop/discover') return json({candidates:[]});
    if (u.pathname === '/api/flash-target') {
      let body = ''; req.on('data', chunk => {body += chunk;});
      req.on('end', () => {
        const payload = JSON.parse(body); flashTargetReads.push(payload);
        const target = flashUsbTargets.find(item => item.target_id === payload.target_id
          && item.target_generation === payload.target_generation);
        if (!target) {res.statusCode=409; return json({error:'simulated target changed'});}
        const preparable = target.mode === 'bootrom';
        // The real engine supports BootROM while still requiring preparation.
        json({target,capabilities:{supported:true,can_prepare_from_image:preparable,
          can_upload:true,target_id:target.target_id,
          target_generation:target.target_generation,binding_revision:1,
          profile:'自动识别 · 模拟 K3 下载环境',console:null,
          executor:{provider:'goflash',node:'local',endpoint:target.target_id},
          artifacts:(imageDeleteFixture ? [flashArtifact, alternateFlashArtifact] : [flashArtifact])
            .filter(item=>!flashDeletedArtifacts.has(item.id)),storages:preparable?[]:flashStorages,
          modes:preparable&&!target.nor?['partitions']:['full','partitions'],
          stream_flash_supported:true,calibrate_supported:true,flash_configuration:{scope:'port',port:'1-8-2',
            board_serial:'FIXTURE-SN',measured_at:1795125430,
            measured:{usb_bps:43357871,gzip_bps:167339624,write_bps:587894365,command_s:0.000244},
            tuning:{codec:'gzip',gzip_level:6,run_bytes:134217728,usb_bps:43357871},
            predicted:{data_s_per_gb:11.025,zero_s_per_gb:1.701}}}});
      }); return;
    }
    if (u.pathname === '/api/flash-calibrate') {
      let body=''; req.on('data', chunk => body += chunk); req.on('end', () => {
        flashCalibrations.push(JSON.parse(body)); res.statusCode=409; json({ok:false,error:'simulated: board busy'});
      }); return;
    }
    if (u.pathname === '/api/artifact-delete') {
      let body='';req.on('data',chunk=>{body+=chunk;});
      req.on('end',()=>{const payload=JSON.parse(body);flashDeletePosts.push(payload);
        if(payload.id!==flashArtifact.id){res.statusCode=404;return json({error:'fixture artifact missing'});}
        flashDeletedArtifacts.add(payload.id);json({ok:true,artifact:{...flashArtifact,state:'deleted'}});
      });return;
    }
    if (u.pathname === '/api/flash-selection') {
      let body = ''; req.on('data', chunk => {body += chunk;});
      req.on('end', () => {
        const payload = JSON.parse(body), current = flashRecords.find(item => item.id === payload.id);
        if (!current || payload.target_generation !== current.flash_targets[0].generation) {
          res.statusCode=409; return json({error:'simulated task generation changed'});
        }
        if (current.flash.confirmation_mode === 'full') {
          if (payload.preview) return json({plan:norFixturePlan});
          current.progress.phase='writing';current.flash.write_result='writing';return json({task:current});
        }
        json({plan:{id:'same-task-selection-plan' ,write_layout:false,writes:payload.selections.map(item=>({
          storage:item.storage,partition:item.partition,size:1048576,sha256:flashArtifact.sha256}))}});
      }); return;
    }
    if (u.pathname === '/api/flash-recovery') {
      let body = ''; req.on('data', chunk => { body += chunk; });
      req.on('end', () => {
        const payload = JSON.parse(body); flashRecoveryPosts.push(payload);
        const task = flashRecords.find(item => item.id === payload.id);
        if (!task || payload.attempt_id !== task.flash.attempt_id || !payload.reason || payload.confirm_stopped !== true) {
          res.statusCode = 409; return json({ok:false,error:'invalid simulated recovery receipt'});
        }
        task.flash.recovery_required = false;
        task.flash.recovery_confirmation = {actor:'web', attempt_id:payload.attempt_id, reason:payload.reason,
          process_stopped_confirmed:true};
        if (process.argv.includes('--flash-recovery-only') && flashRecoveryPosts.length === 1) {
          res.setHeader('Content-Type', 'application/json');
          res.end('{');
          return;
        }
        json({ok:true,task});
      }); return;
    }
    if (u.pathname === '/api/flash-plan') {
      let body = ''; req.on('data', chunk => { body += chunk; });
      req.on('end', () => {
        const payload = JSON.parse(body); flashPlans.push(payload);
        const target = flashUsbTargets.find(item => item.target_id === payload.target_id);
        if (target && target.nor && payload.mode === 'full') return json({requires_prepare:true,plan:{...norFixturePlan,ready:false,erase_ranges:[]}});
        if (target && target.mode === 'bootrom') return json({ok:true,requires_prepare:true,
          plan:{id:'brom-preparation-plan',binding_revision:1,ready:false,write_layout:false,writes:[],digest:'d'.repeat(64)}});
        const writes = payload.mode === 'partitions'
          ? payload.selections.map(item => ({storage:item.storage, partition:item.partition, size:1048576, sha256:'a'.repeat(64)}))
          : flashStorages.map(item => ({storage:item.id, partition:'rootfs', size:1048576, sha256:'a'.repeat(64)}));
        json({ok:true, plan:{id:'bbbbbbbbbbbbbbbbbbbbbbbb', digest:'b'.repeat(64), binding_revision:7,
          writes, write_layout:payload.mode !== 'partitions', warnings:['浏览器测试夹具：模拟计划，不接触硬件。']}});
      }); return;
    }
    if (u.pathname === '/api/probe-settings' || u.pathname === '/api/agent-share' || u.pathname === '/api/task-start') {
      let body = ''; req.on('data', chunk => { body += chunk; });
      req.on('end', () => {
        const payload = JSON.parse(body);
        if (u.pathname === '/api/probe-settings') {
          probeSettingsPosts.push({payload, clientId:req.headers['x-decklab-client-id']});
          return sendProbeSettings(() => {
            probeByKey.set(payload.key, {mode:payload.mode, command:payload.command});
            return {ok:true, ...probeSettings, ...payload};
          });
        }
        if (u.pathname === '/api/task-start') {
          if (payload.kind === 'identify') {
            identifyPosts.push(payload);
            const respond = identifyReplies.shift();
            if (respond) respond(task => json({ok:true, task}));
            else json({ok:false, error:'Unexpected identification in browser fixture'});
            return;
          }
          if (payload.kind === 'hardware-reset') {
            hardwarePosts.push(payload);
            return json({ok:true, task:{id:'hardware-fixture-' + hardwarePosts.length,
              request_id:payload.request_id, kind:payload.kind, state:'completed',
              targets:[{serial:payload.serial,connection_id:payload.connection_id}],
              result:{ok:true,control_result:'acknowledged'}}});
          }
          if (payload.kind === 'flash') {
            flashSubmissions.push(payload);
            let task = flashRecords.find(item => item.flash.request_id === payload.request_id);
            if (!task) {
              const target = flashUsbTargets.find(item => item.target_id === payload.target_id);
              const preparing = target && target.mode === 'bootrom';
              task = {id:'cccccccccccccccccccccccc', kind:'flash', state:'running', actor:'web', created:Date.now()/1000,
                targets:[], board_targets:payload.serial?[{serial:payload.serial}]:[],
                flash_targets:target?[{target_id:target.target_id,generation:target.target_generation}]:[],
                progress:preparing?{done:0,total:0,phase:'awaiting-selection'}:{done:524288,total:1048576,phase:'writing'},
                flash:{request_id:payload.request_id,write_result:'writing',verify_result:'pending',boot_result:'not-requested'}};
              if (preparing) Object.assign(task.flash,{target_id:target.target_id,
                target_generation:target.target_generation,write_result:'not-started',
                inspection:{layout_digest:'post-loader-layout',storages:flashStorages},payload_candidates:[flashArtifact]});
              if (target && target.nor) Object.assign(task.flash,{confirmation_mode:'full',prepared_plan:norFixturePlan});
              flashRecords.push(task);
            }
            return json({ok:true,task});
          }
          if (payload.kind !== 'ssh-connect') return json({ok:false, error:'unsupported fixture task'});
          sshConnectPosts.push(payload);
          const board = fixtures.find(device => device.key === payload.key
            && device.connection_id === payload.connection_id);
          const explicit = Object.hasOwn(payload, 'ssh_user') || Object.hasOwn(payload, 'ssh_password');
          const credentials = explicit ? {user: payload.ssh_user, password: payload.ssh_password}
            : board && savedSshCredentials.get(board.serial);
          sshAuthentications.push({key: payload.key, explicit, ...credentials});
          if (board && board.serial && credentials && credentials.user === 'ubuntu'
              && credentials.password === 'simulated-saved-password-only') {
            savedSshCredentials.set(board.serial, credentials);
            board.ssh_settings = {saved: true, user: credentials.user};
            const sid = 'ssh-fixture-session-' + sshConnectPosts.length;
            fixtureSshSessions.push({sid, kind: 'ssh', actor: 'web', ip: '192.0.2.42'});
            return json({ok:true, task:{id:'ssh-fixture-' + sshConnectPosts.length, state:'completed',
              result:{ok:true, sid, ip:'192.0.2.42', device_key:board.key, serial:board.serial,
                ssh_credentials_saved:true}}});
          }
          return json({ok:true, task:{id:'ssh-fixture-' + sshConnectPosts.length, state:'failed',
            error:'SSH 认证失败', result:{code:'ssh-authentication-failed',
              ssh_user:credentials && credentials.user || 'root'}}});
        }
        grantPosts.push(payload);
        return json({token: 'decklab-ag-simulated-fixture-only', grant: {id: 'fixture', actor: 'shared-agent/fixture',
          created: 1, expires: null, revoked: null, ...payload}});
      }); return;
    }
    json(u.pathname === '/api/session-send' && serialPayload ? {ok:true} : { ok: false, error: 'read-only fixture' }); return;
  }
  if (u.pathname === '/api/desktop/sessions') return json({supported:false,sessions:[],setup:{hosts:['192.0.2.42'],revision:'fixture'}});
  if (u.pathname === '/api/devices') return json({ devices: fixtures });
  if (stallFirstTerminalStream && u.pathname === '/api/session-events') {
    // Reproduce an established stream that never delivers its first screen.
    stallFirstTerminalStream = false;
    res.writeHead(200, {'Content-Type':'text/event-stream', 'Cache-Control':'no-store'});
    res.flushHeaders();
    return;
  }
  if (u.pathname === '/api/hardware') return json({supported:true,actions:['reset','enter-download'],providers:{reset:'bmc'}});
  if (u.pathname === '/api/session') {
    const key = u.searchParams.get('key'), sid = u.searchParams.get('sid');
    const board = fixtures.find(item => item.key === key);
    if (wiringHint && board === fixtures[0]) {
      const data = Buffer.from(wiringData);
      return json({key, sid, alive:true, dev:board.dev, off:data.length,
        data_b64:data.subarray(Number(u.searchParams.get('off')) || 0).toString('base64')});
    }
    const chunk = u.searchParams.get('off') === '0' ? serialPayload ||
      'root@bianbu:~# \x1b[6n\x1b[?6n\x1b[c\x1b]11;?\x07'.repeat(15)
      + Array.from({length:80},(_,i)=>'\r\nserial line '+i).join('')
      + '\x1b[2J\x1b[50;1Hlast firmware row' : serialLiveChunks.shift() || '';
    const bytes = Buffer.from(typeof chunk === 'string' ? chunk : chunk.data);
    return json({ key, sid, alive: true, ...(sid === 'serial' && board?.dev ? {dev:board.dev} : {}),
      off: u.searchParams.get('off') === '0' ? 4096 : Number(u.searchParams.get('off')) + bytes.length, data_b64: bytes.toString('base64'),
      ...(typeof chunk === 'object' ? {terminal_initial_geometry: chunk.geometry, terminal_geometry: chunk.geometry} : {}) });
  }
  if (u.pathname === '/api/sessions') return json({ sessions: [
    { sid: 'serial', kind: 'serial' }, { sid: 'ssh123abc', kind: 'ssh', actor: 'claude-code', ip: '192.0.2.42' },
    ...(terminalWorkspaceMode ? [{sid:'fixture-adb', kind:'adb', actor:'web'}] : []), ...fixtureSshSessions] });
  if (u.pathname === '/api/activity' && historyFixture) return json(historyFixture.page(u.searchParams));
  if (u.pathname === '/api/activity') return json({ next_offset: 2, sessions: [
    { sid: 'ssh123abc', actor: 'claude-code', title: 'dmesg | tail -50', status: 'active', started: Date.now()/1000, exit_code: null },
    { sid: 'ssh456def', actor: 'codex/diagnosis', title: 'uname -a', status: 'completed', started: Date.now()/1000-300, exit_code: 0 },
  ] });
  if (u.pathname === '/api/logs') return json({ serial: '0061020304050607', label: 'milkv2', files: [
    { name: 'ssh-ssh456def-20260919.log', size: log.length },
    ...(historyFixture ? [{name:'ssh-ssh456def-20260921.log', size:log.length}] : []),
    { name: 'serial-20260921.log', kind: 'serial', date: '2026-09-21', size: 8192 },
    { name: 'serial-20260920.log', kind: 'serial', date: '2026-09-20', size: 4096 }],
    boots: [
      { id: 'boot-three', number: 3, started: '2026-09-21 08:00:00', marker: 'U-Boot SPL',
        dates: ['2026-09-21'], size: 1024 },
      { id: 'boot-two', number: 2, started: '2026-09-20 23:59:00', marker: 'Boot ROM',
        dates: ['2026-09-20', '2026-09-21'], size: 6144, cross_day: true },
      { id: 'boot-one', number: 1, started: '2026-09-20 10:00:00', marker: 'U-Boot',
        dates: ['2026-09-20'], size: 1024 }] });
  if (u.pathname === '/api/boot-compare') return json({
    counts: { added: 1, removed: 0, changed: 0 }, clues: [{ line: 2, text: 'mmc timeout' }],
    rows: [{ type: 'replace', left_no: 1, left: 'clock=120MHz', right_no: 1, right: 'clock=160MHz',
      left_spans: [{text:'clock=1',changed:false},{text:'2',changed:true},{text:'0MHz',changed:false}],
      right_spans: [{text:'clock=1',changed:false},{text:'6',changed:true},{text:'0MHz',changed:false}] },
      { type: 'insert', left_no: null, left: '', right_no: 2, right: 'mmc timeout' }], truncated: false });
  if (u.pathname === '/api/log') {
    if (terminalWorkspaceMode && u.searchParams.get('view') === 'preview') {
      const file = u.searchParams.get('file');
      return json({file,current:false,complete:true,range:{start:0,end:24,size:24},
        lines:[{off:0,text:'workspace archive marker'}]});
    }
    return json({ data: log, off: log.length, start_off: 0, size: log.length, more: false });
  }
  if (u.pathname === '/api/access') return json({ share_enabled: false, agent_share_enabled: true, lan_hosts: ['127.0.0.1'],
    mcp_enabled: true, mcp_url: '/mcp', mcp_error: '',
    ...(mobileTerminal ? {agent_share_enabled:false,
      collaborator:{id:'demo', name:'日志分享 · DEMO123456789 · 000123', role:'operator', delegate:false}} : {}),
    ...(caseEditor || visualHistoryOnly || agentReplayOnly || teamCasesOnly ? {case_library_admin:true,case_library_owner:true} : {}),
    ...(archivePreviewOwner || eeprom || serialIdentify ? {board_recovery_authorized:true} : {}) });
  if (u.pathname === '/api/agent-grants') return json({grants: []});
  if (u.pathname === '/api/probe-settings') return sendProbeSettings(() => ({
    ...probeSettings, ...probeByKey.get(u.searchParams.get('key')), connection_id:u.searchParams.get('connection_id')
  }));
  if (u.pathname === '/api/flash-discover') return json({available:true,targets:flashUsbTargets});
  if (u.pathname === '/api/image-catalog') {
    if(u.searchParams.get('source') === 'internal') {res.statusCode=502;return json({error:'内部镜像源暂不可访问（模拟）'});}
    return json({sources:[{id:'public'},{id:'internal'}],
      entries:u.searchParams.get('path') ? [{name:'模拟固件.tar.gz',path:'fixtures/模拟固件.tar.gz',kind:'package',size:1024,url:'https://example.test/fixture.tar.gz'}] : [{name:'fixtures',path:'fixtures/',kind:'directory'}]});
  }
  if (u.pathname === '/api/image-library') return json({artifacts:[flashArtifact],tasks:[]});
  if (u.pathname === '/api/flash-capabilities') return json({supported:true,board_serial:fixtures[1].serial,
    binding_revision:7,profile:'模拟 K3 · 浏览器测试夹具',control:{provider:'manual'},
    console:null,executor:{provider:'goflash',node:'local',endpoint:'fixture-usb-4'},
    artifacts:[flashArtifact],storages:flashStorages,modes:['full','partitions'],verification:{required:true}});
  if (u.pathname === '/api/flash-events') return json({events:Number(u.searchParams.get('after') || 0) < 1
    ? [{seq:1,type:'progress',phase:'writing',done:524288,total:1048576,
      message:'模拟事件 <script>window.flashInjected=true</script>'}] : [],next_after:1,truncated_before:0});
  if (u.pathname === '/api/task') {
    const task = flashRecords.find(item => u.searchParams.has('request_id')
      ? item.flash.request_id === u.searchParams.get('request_id') : item.id === u.searchParams.get('id'));
    if (task) return json({task});
    res.statusCode=404; return json({error:'fixture task not found'});
  }
  if (u.pathname === '/api/tasks') return json({tasks:flashRecords});
  const route = u.pathname === '/' ? '/index.html' : u.pathname;
  const file = path.join(root, route);
  // Like the application, serve bundled assets as index.html adds modules.
  if ((route !== '/index.html' && !/^\/(?:static|vendor)\/(?:[\w-]+\/)*[\w.-]+\.(?:js|css|svg|png|jpg)$/.test(route))
      || !fs.statSync(file, {throwIfNoEntry:false})?.isFile()) {
    res.statusCode=404; res.end(); return;
  }
  res.setHeader('Content-Type', route.endsWith('.js') ? 'application/javascript' : route.endsWith('.css') ? 'text/css' : route.endsWith('.svg') ? 'image/svg+xml' : route.endsWith('.png') ? 'image/png' : route.endsWith('.jpg') ? 'image/jpeg' : 'text/html');
  res.end(fs.readFileSync(file));
});
const delay = ms => new Promise(resolve => setTimeout(resolve, ms));
let chrome, ws;
(async () => {
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const address = 'http://127.0.0.1:' + server.address().port;
  const launched = await launchBrowser(profile, clipboardWrites ? ['--ozone-platform=headless'] : []);
  chrome = launched.chrome;
  const port = launched.port;
  const tab = await (await fetch('http://127.0.0.1:' + port + '/json/new?' + encodeURIComponent(address), { method: 'PUT' })).json();
  ws = new WebSocket(tab.webSocketDebuggerUrl);
  await new Promise((resolve,reject) => { ws.onopen=resolve; ws.onerror=reject; });
  let id=0; const pending=new Map();
  ws.onmessage = event => { const msg=JSON.parse(event.data); if(msg.id) { const call=pending.get(msg.id); pending.delete(msg.id); msg.error?call.reject(new Error(JSON.stringify(msg.error))):call.resolve(msg.result); }
    else if(msg.method==='Runtime.exceptionThrown') errors.push(msg.params.exceptionDetails.text + ': ' + (msg.params.exceptionDetails.exception?.description || '')); };
  const rpc=(method,params={})=>new Promise((resolve,reject)=>{ const mid=++id;pending.set(mid,{resolve,reject});ws.send(JSON.stringify({id:mid,method,params})); });
  const evaluate=async (expression, userGesture = false)=>{const r=await rpc('Runtime.evaluate',{expression,returnByValue:true,awaitPromise:true,userGesture});if(r.exceptionDetails)throw new Error(JSON.stringify(r.exceptionDetails));return r.result.value;};
  await rpc('Runtime.enable'); await rpc('Page.enable');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1500,height:1200,deviceScaleFactor:1,mobile:false});
  if (cardFlash) {
    for(let n=0;n<90 && !await evaluate('!!document.getElementById("b-usb-direct-flash")');n++)await delay(100);
  } else {
    for(let n=0;n<50 && !await evaluate('document.querySelectorAll(".dev").length === 5');n++)await delay(100);
    assert.equal(await evaluate('document.querySelectorAll(".dev").length'),5);
  }
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  const out=process.env.DECKLAB_BROWSER_ARTIFACTS || path.join(root,'dist');fs.mkdirSync(out,{recursive:true});
  if (mobileTerminal) {
    await require('./browser_mobile_terminal')({evaluate, rpc, out, delay});
    assert.deepEqual(errors, []);
    assert.deepEqual(serialInputs, [], 'viewing and searching on a phone must not write to the board');
    console.log('Mobile terminal passed: readable shared grid, touch, search, keyboard and rotating back to desktop.');
    return;
  }
  if (extensionChannels) {
    await extensionChannels.run({evaluate, rpc, out, delay});
    assert.deepEqual(errors, []);
    console.log('Extension channel smoke passed (loopback browser fixture; no hardware).');
    return;
  }
  if (wiringHint) {
    const host = 'document.getElementById("d-serial-wiring")';
    const wait = async expression => {
      for (let n=0; n<100; n++) {
        if (await evaluate(expression)) return;
        await delay(60);
      }
      throw new Error('UART check timed out: '+expression);
    };
    await evaluate('document.querySelector(\'[data-key="musepi2"]\').click()');
    await wait(host+'.innerText.includes("尚未收到数据")');
    for (const [name, src, width, height] of [['MUSE','muse-pi-pro',1440,900],['CoM260','com260',1100,770],['Pico','pico',396,840]]) {
      await rpc('Emulation.setDeviceMetricsOverride',{width,height,deviceScaleFactor:1,mobile:false});
      await evaluate('Array.from('+host+'.querySelectorAll("button")).find(b=>b.textContent.includes('+JSON.stringify(name)+')).click()');
      await wait(host+'.querySelector("img[src*='+src+']")?.naturalWidth > 0');
      await delay(100);
      assert.ok(await evaluate(`(()=>{const a=${host}.querySelector("section"), b=a.getBoundingClientRect();
        return b.width>200 && b.height>60 && b.left>=0 && b.right<=innerWidth+1 && a.scrollWidth<=a.clientWidth+1;})()`));
      const {data} = await rpc('Page.captureScreenshot',{format:'png'});
      fs.writeFileSync(path.join(out,'uart-'+name+'.png'),Buffer.from(data,'base64'));
    }
    wiringData = 'U-Boot ready\r\n';
    await wait(host+'.childElementCount === 0');
    assert.deepEqual(posts, []);
    assert.deepEqual(errors, []);
    console.log('UART wiring: three board diagrams, no intervention, automatic dismissal on RX.');
    return;
  }
  if (serialIdentify) {
    await require('./browser_serial_identify')({evaluate, rpc, out, identifyPosts, identifyReplies, hardwarePosts, serialInputs});
    assert.deepEqual(errors, []);
    console.log('Serial identification browser checks passed.');
    return;
  }
  if (imageDeleteFixture) {
    await require('./browser_flash_image_delete')({evaluate, rpc, flashArtifact, alternateFlashArtifact, posts});
    assert.deepEqual(errors, []);
    console.log('Flash image deletion browser checks passed.');
    return;
  }
  if (process.argv.includes('--flash-recovery-only')) {
    const task = {id:'fixture-recovery', kind:'flash', state:'failed', actor:'web', created:Date.now()/1000,
      targets:[], board_targets:[{serial:fixtures[1].serial}], progress:{}, result:{},
      flash:{attempt_id:'original-attempt', recovery_required:true, write_result:'unknown-or-partial'}};
    flashRecords.push(task);
    await evaluate(`document.querySelector('[data-key="riscv-118"]').click();
      document.querySelector('#b-flash').click();`);
    for (let n=0; n<40 && !await evaluate("document.getElementById('fl-recovery-field')?.hidden === false"); n++) await delay(50);
    assert.deepEqual(await evaluate(`[
      document.getElementById('fl-recovery-field').hidden,
      document.getElementById('fl-release').disabled,
      document.querySelectorAll('#fl-recovery-reason').length]`), [false,true,1]);
    await evaluate(`const field = document.getElementById('fl-recovery-reason');
      field.focus(); field.value='  Confirmed original executor stopped  ';
      field.dispatchEvent(new InputEvent('input', {bubbles:true}));`);
    assert.ok(await evaluate(`document.activeElement === field && !document.getElementById('fl-release').disabled`));
    await evaluate(`document.getElementById('fl-release').click(); document.getElementById('fl-release').click();`);
    for (let n=0; n<40 && !await evaluate("document.getElementById('fl-recovery-field').hidden"); n++) await delay(50);
    assert.equal(await evaluate("document.getElementById('fl-recovery-field').hidden"), true);
    assert.equal(flashRecoveryPosts.length, 1);
    assert.deepEqual([flashRecoveryPosts[0].id, flashRecoveryPosts[0].attempt_id,
      flashRecoveryPosts[0].reason, flashRecoveryPosts[0].confirm_stopped],
    ['fixture-recovery','original-attempt','Confirmed original executor stopped',true]);
    assert.deepEqual([task.state, task.flash.write_result, flashSubmissions.length], ['failed','unknown-or-partial',0]);
    assert.deepEqual(errors, []);
    console.log('Flash recovery browser checks passed for original task binding, evidence entry and single release.');
    return;
  }
  if (agentReplayOnly) {
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const result = await require('./browser_agent_replay')({evaluate, rpc, until});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--image-store-navigation-only')) {
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const result = await require('./browser_image_store_navigation')({evaluate, until});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--task-drawer-only')) {
    const {key, serial} = fixtures[0];
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const other = fixtures[2];
    const result = await require('./browser_task_drawer')({evaluate, rpc, until, boardKey:key, serial, otherKey:other.key, otherSerial:other.serial});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--board-round-evidence-only')) {
    const {key, serial, connection_id:connection} = fixtures[0];
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const result = await require('./browser_board_round_evidence')({evaluate, rpc, until, boardKey:key, serial, connection});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (archivePreviewOwner) {
    const {key, serial} = fixtures[0];
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const result = await require('./browser_archive_preview')({evaluate, rpc, until, boardKey:key, serial});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--boot-search-only')) {
    const {key, serial} = fixtures[0];
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const result = await require('./browser_boot_search')({evaluate, rpc, until, boardKey:key, serial});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--command-receipt-only')) {
    const {key, serial} = fixtures[0];
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const result = await require('./browser_command_receipt')({evaluate, rpc, until, boardKey:key, serial});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (teamCasesOnly || process.argv.includes('--local-case-launch-only')) {
    const {key, serial, connection_id:connection} = fixtures[0];
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const test = teamCasesOnly ? require('./browser_team_cases') : require('./browser_local_case_launch');
    const result = await test({evaluate, rpc, until, boardKey:key, serial, connection});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (process.argv.includes('--terminal-composer-only')) {
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const result = await require('./browser_terminal_composer')(
      {evaluate, rpc, until, boardKey:fixtures[0].key, boardSerial:fixtures[0].serial, otherKey:fixtures[2].key});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  const visualEditorOnly = process.argv.includes('--visual-editor-only');
  if (visualEditorOnly || visualHistoryOnly || process.argv.includes('--visual-launch-only')) {
    const until = async (test, label) => {
      for (let step = 0; step < 100; step++) {
        if (await test()) return;
        await delay(100);
      }
      throw new Error('Timed out: ' + label);
    };
    const {key, serial, connection_id:connection} = fixtures[0];
    const test = visualEditorOnly ? require('./browser_visual_editor') : visualHistoryOnly
      ? require('./browser_visual_history') : require('./browser_visual_launch');
    const result = await test({evaluate, rpc, until, boardKey:key, serial, connection});
    assert.deepEqual(errors, []);
    console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product, ...result}));
    return;
  }
  if (companionInputs) {
    await require('./browser_flash_companions').run({evaluate, rpc, out, mock:companionInputs, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (cardFlash) {
    await require('./browser_usb_cards').run({evaluate, rpc, out, mock:cardFlash, posts, usbBoard});
    assert.deepEqual(errors, []);
    return;
  }
  if (partitionInputs) {
    await require('./browser_flash_partition_inputs').run({evaluate, rpc, out, mock:partitionInputs, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (imageInputs) {
    await require('./browser_flash_image_inputs').run({evaluate, rpc, out, mock:imageInputs, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (flashTarget) {
    await require('./browser_flash_target').run({evaluate, rpc, out, mock:flashTarget, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (flashActions) {
    await require('./browser_flash_actions').run({evaluate, rpc, out, mock:flashActions, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (fileTransfer) {
    await require('./browser_file_transfer').run({evaluate,rpc,out,fixtures,posts,mock:fileTransfer});
    assert.deepEqual(errors, []);
    return;
  }
  if (caseEditor) {
    await require('./browser_board_case_editor').run({evaluate, rpc, out, mock:caseEditor, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (clipboardWrites) {
    serialPayload = 'clipboard-fixture\r\n\x1b[?2004h';
    await require('./browser_terminal_clipboard')({evaluate,rpc,out,posts,writes:clipboardWrites});
    assert.deepEqual(errors, []);
    return;
  }
  if (commandHistory) {
    serialPayload = 'root@fixture:~# ';
    await require('./browser_command_history').run({evaluate, rpc, out, mock:commandHistory, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (eeprom) {
    await require('./browser_flash_eeprom').run({evaluate, rpc, ws, out, mock:eeprom, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (fastSource) {
    await require('./browser_fast_source').run({evaluate, rpc, out, mock:fastSource, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (catalogue) {
    await require('./browser_flash_catalogue').run({evaluate, rpc, out, catalogue, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (inspectedCatalogue) {
    await require('./browser_flash_catalogue').runInspected({evaluate, rpc, out, inspected:inspectedCatalogue, posts});
    assert.deepEqual(errors, []);
    return;
  }
  if (terminalWorkspaceMode) {
    serialPayload = 'workspace-marker before search\r\nworkspace-marker again\r\n';
    await require('./browser_terminal_workspace')({evaluate, rpc, out, posts});
    assert.deepEqual(errors, []);
    console.log('Terminal workspace browser checks passed.');
    return;
  }
  if (process.argv.includes('--board-actions-only')) {
    await require('./browser_board_actions')({evaluate, rpc, ws, fixtures, posts});
    assert.deepEqual(errors, []);
    console.log('Board label, switch and serial recovery browser checks passed.');
    return;
  }
  if (historyFixture) {
    await historyFixture.run({evaluate, rpc, out, posts});
    assert.deepEqual(errors, []);
    console.log('Activity history browser checks passed.');
    return;
  }
  if (process.argv.includes('--device-shortcuts-only')) {
    await require('./browser_device_shortcuts')({evaluate, rpc, out});
    assert.equal(posts.includes('/api/session-send'), false, 'navigation shortcuts must not be sent to a board');
    assert.deepEqual(errors, []);
    console.log('Device shortcut browser checks passed.');
    return;
  }
  if (boardControlFixture) {
    await require('./browser_board_control').run({evaluate, rpc, out, fixtures, mock:boardControlFixture});
    assert.deepEqual(errors, []);
    console.log('Board control browser checks passed: scoped power and boot actions, binding, task receipts, duplicate prevention, and stale replies.');
    return;
  }
  if (process.argv.includes('--terminal-records-only')) {
    const marker = 'terminal-before-records-sidebar';
    serialPayload = 'board output: ' + marker + '\r\n';
    await require('./browser_terminal_records')({evaluate, rpc, out, marker});
    assert.deepEqual(errors, []);
    console.log('Terminal records browser checks passed: seven panels, roving focus, one request per refresh, keyboard/pointer resizing and original terminal output.');
    return;
  }
  const runIdentityAssociation = () => require('./browser_identity_association')({
    evaluate, rpc, out, fixtures, identifyPosts, identifyReplies
  });
  if (process.argv.includes('--identity-association-only')) {
    await runIdentityAssociation();
    assert.deepEqual(errors, []);
    console.log('Identity association browser checks passed: explicit consent, scoped task submissions, rejected and stale offers, replacement hardware and ignored late completions.');
    return;
  }
  const runProbeSettings = () => require('./browser_probe_settings')({
    evaluate, rpc, out, posts, fixtures, probeSettingsPosts, probeSettingsReplies
  });
  if (process.argv.includes('--probe-settings-only')) {
    await runProbeSettings();
    assert.deepEqual(errors, []);
    console.log('Probe settings browser checks passed: mode drafts, one save without execution, stale reads and saves, replaced connection and denied access.');
    return;
  }
  const runSshChecks = () => require('./browser_ssh_credentials')({
    evaluate, rpc, address, out, posts, fixtures, sshConnectPosts, sshAuthentications
  });
  if (process.argv.includes('--ssh-only')) {
    await evaluate(`document.querySelector('[data-key="unprovisioned-demo"]').click()`);
    await runSshChecks();
    assert.deepEqual(errors, []);
    console.log('SSH browser checks passed for authentication, retry, credential clearing, saved accounts, late responses, serial staging and mobile layout.');
    return;
  }
  // Select one surviving log line and focus the performance button before a real
  // poll shifts the preview. Both must remain usable through the next snapshot.
  const gridFixture = fixtures[0];
  const sampleTime = Math.floor(Date.now()/1000);
  const lines = [1, 2, 3, 4].map(n => ({at:sampleTime + n, text:'Fixture line ' + n}));
  gridFixture.recent_output = lines.slice(0, 3);
  const gridCard = 'document.querySelector("#grid [data-key=' + gridFixture.key + ']")';
  for (let n=0; n<55 && !await evaluate(gridCard + '.textContent.includes("Fixture line 2")'); n++) await delay(100);
  await evaluate(`window.probeCard = ${gridCard};
    window.probeButton = probeCard.querySelector('button.device-usage-history-link');
    probeButton.focus();
    const label = probeCard.querySelectorAll('.device-output-line > span')[1];
    const range = new Range(); range.selectNodeContents(label); getSelection().removeAllRanges(); getSelection().addRange(range);`);
  gridFixture.recent_output = lines.slice(1);
  gridFixture.system_usage = {sampled_at:sampleTime, cpu:21, source:'ssh'};
  for (let n=0; n<55 && !await evaluate('probeCard.textContent.includes("Fixture line 4")'); n++) await delay(100);
  assert.deepEqual(await evaluate(`[probeCard === ${gridCard}, probeCard.textContent.includes('Fixture line 4'),
    getSelection().toString(), document.activeElement === probeButton, probeCard.contains(probeButton)]`),
    [true, true, 'Fixture line 2', true, true]);
  await evaluate('DeckLabI18n.setLocale("en")');
  assert.ok(await evaluate('!probeButton.textContent.includes("性能历史") && getSelection().toString() === "Fixture line 2"'));
  await evaluate('DeckLabI18n.setLocale("zh-CN"); getSelection().removeAllRanges(); probeButton.blur()');
  const logBounds = await evaluate(`(() => {
    const row = probeCard.querySelector('.device-output-line > span'), range = new Range();
    row.scrollIntoView({block:'center'}); range.selectNodeContents(row);
    const box = range.getBoundingClientRect();
    return {left:box.left + 1, right:box.right - 1, y:(box.top + box.bottom) / 2};
  })()`);
  await rpc('Input.dispatchMouseEvent',{type:'mouseMoved',x:logBounds.left,y:logBounds.y});
  await rpc('Input.dispatchMouseEvent',{type:'mousePressed',x:logBounds.left,y:logBounds.y,button:'left',buttons:1,clickCount:1});
  for (let step=1; step<=4; step++) {
    await rpc('Input.dispatchMouseEvent',{type:'mouseMoved',x:logBounds.left + (logBounds.right-logBounds.left)*step/4,
      y:logBounds.y,button:'left',buttons:1});
  }
  await rpc('Input.dispatchMouseEvent',{type:'mouseReleased',x:logBounds.right,y:logBounds.y,button:'left',clickCount:1});
  assert.equal(await evaluate('getSelection().toString()'), 'Fixture line 2', await evaluate(`(() => {
    const hit = document.elementFromPoint(${logBounds.left}, ${logBounds.y});
    return [hit?.outerHTML.slice(0,160), hit && getComputedStyle(hit).userSelect, getSelection().type,
      document.querySelector('.workspace')?.className].join(' / ');
  })()`));
  assert.equal(await evaluate('!!document.querySelector(".workspace.selected")'), false);
  // Moving a selected board back up in status order causes Chromium itself to
  // collapse its selection unless the directory restores the original endpoints.
  const originalIndex = await evaluate('[...probeCard.parentNode.children].indexOf(probeCard)');
  gridFixture.state = 'offline'; gridFixture.alive = false;
  for (let n=0; n<55 && !await evaluate('probeCard.classList.contains("offline")'); n++) await delay(100);
  assert.ok(await evaluate('[...probeCard.parentNode.children].indexOf(probeCard)') > originalIndex);
  gridFixture.state = 'online'; gridFixture.alive = true;
  for (let n=0; n<55 && await evaluate('probeCard.classList.contains("offline")'); n++) await delay(100);
  assert.equal(await evaluate('[...probeCard.parentNode.children].indexOf(probeCard)'), originalIndex);
  assert.equal(await evaluate('getSelection().toString()'), 'Fixture line 2');
  await evaluate('getSelection().removeAllRanges()');
  delete gridFixture.recent_output; delete gridFixture.system_usage;
  console.log('Device polling preserves the selected log line, focused action and language changes in Chromium.');
  if (process.argv.includes('--device-grid-only')) return;
  const overviewShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-overview.png'),Buffer.from(overviewShot.data,'base64'));
  await evaluate('document.querySelector("#b-image-store").click()');
  for(let n=0;n<30 && !await evaluate('document.querySelectorAll("#is-list .is-row").length === 1');n++)await delay(50);
  await evaluate('document.querySelector("#is-list button").click()');
  for(let n=0;n<30 && !await evaluate('document.querySelector("#is-list").textContent.includes("模拟固件.tar.gz")');n++)await delay(50);
  assert.ok(await evaluate('document.querySelector("#is-list").textContent.includes("下载到控制机")'));
  const storeShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-image-store-fixture.png'),Buffer.from(storeShot.data,'base64'));
  await evaluate('document.querySelector("#is-source").value="internal";document.querySelector("#is-source").dispatchEvent(new Event("change"))');
  for(let n=0;n<30 && !await evaluate('document.querySelector("#is-status").textContent.includes("内部镜像源暂不可访问")');n++)await delay(50);
  assert.equal(await evaluate('document.querySelectorAll("#is-list .is-row").length'),0);
  await evaluate('document.querySelector("#is-source").value="local";document.querySelector("#is-source").dispatchEvent(new Event("change"))');
  for(let n=0;n<30 && !await evaluate('document.querySelector("#is-list").textContent.includes("fixture.img")');n++)await delay(50);
  assert.ok(await evaluate('document.querySelector("#is-list").textContent.includes("删除")'));
  assert.equal(await evaluate('Array.from(document.querySelectorAll("#is-list button")).some(b=>b.textContent==="使用")'),false);
  await evaluate('document.querySelector("#is-close").click()');
  assert.deepEqual(posts,[], 'browsing image repositories must not submit a download or flash');
  await evaluate('window.OriginalTerminal=Terminal; window.Terminal=class extends OriginalTerminal {constructor(...args){super(...args);window.testTerm=this;}}');
  await evaluate('document.querySelector(\'[data-key="milkv"]\').click()');
  await delay(300);
  assert.ok(await evaluate('document.querySelector("#d-info").textContent.includes("/boot 软件标记")'));
  assert.ok(await evaluate('document.querySelector("#d-info").textContent.includes("候选身份编号")'));
  assert.ok(await evaluate('document.querySelector("#d-info").textContent.includes("待确认")'));
  assert.deepEqual(posts,[], 'viewing software identity must not initialize it');
  await evaluate('document.querySelector(\'[data-key="milkv2"]\').click()');
  await delay(1500);
  assert.deepEqual(posts,[], 'rendering cursor queries must not send a POST');
  assert.ok(await evaluate('document.querySelector("#d-info").textContent.includes("SoC / eFuse")'));
  assert.ok(await evaluate('document.querySelector("#d-info").textContent.includes("0123456789ABCDEF")'));
  assert.equal(await evaluate('getComputedStyle(document.querySelector("#d-info")).display'),'none',
    'identity details should start collapsed to leave room for the terminal');
  await evaluate('document.querySelector("#b-file-transfer").click()');
  assert.equal(await evaluate('document.querySelector("#file-transfer-dialog").open'), true);
  assert.equal(await evaluate('document.querySelector("#file-transfer-dialog").matches(":modal")'), false,
    'transfer must leave the rest of the workbench interactive');
  assert.ok(await evaluate('document.querySelectorAll("#ft-target-device option").length >= 2'));
  await evaluate('document.querySelector("#ft-mode").value="copy"; document.querySelector("#ft-mode").dispatchEvent(new Event("change"))');
  assert.equal(await evaluate('document.querySelector("#ft-source-field").hidden'), false);
  assert.equal(await evaluate('document.querySelector("#ft-local-field").hidden'), true);
  const transferShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-file-transfer.png'),Buffer.from(transferShot.data,'base64'));
  const beforeDrag=await evaluate(`(() => { const r=document.querySelector('#file-transfer-dialog').getBoundingClientRect();
    return {left:r.left,top:r.top,x:r.left+60,y:r.top+22}; })()`);
  await rpc('Input.dispatchMouseEvent',{type:'mouseMoved',x:beforeDrag.x,y:beforeDrag.y});
  await rpc('Input.dispatchMouseEvent',{type:'mousePressed',x:beforeDrag.x,y:beforeDrag.y,button:'left',clickCount:1});
  await rpc('Input.dispatchMouseEvent',{type:'mouseMoved',x:beforeDrag.x-50,y:beforeDrag.y+30,button:'left',buttons:1});
  await rpc('Input.dispatchMouseEvent',{type:'mouseMoved',x:beforeDrag.x-110,y:beforeDrag.y+65,button:'left',buttons:1});
  await rpc('Input.dispatchMouseEvent',{type:'mouseReleased',x:beforeDrag.x-110,y:beforeDrag.y+65,button:'left',clickCount:1});
  const afterDrag=await evaluate(`(() => { const r=document.querySelector('#file-transfer-dialog').getBoundingClientRect();
    return {left:r.left,top:r.top}; })()`);
  assert.ok(afterDrag.left < beforeDrag.left-50 && afterDrag.top > beforeDrag.top+25,
    'transfer dialog header should drag the floating panel');
  await evaluate('document.querySelector("#ft-close").click()');
  assert.deepEqual(posts,[], 'opening transfer controls must not write to a board');
  await evaluate('document.querySelector("#b-boot-compare").click()');
  for(let n=0;n<30 && !await evaluate('document.querySelectorAll("#bc-left-boot option").length > 1');n++)await delay(100);
  assert.equal(await evaluate('document.querySelector("#bc-left-boot").value'),'boot-two');
  assert.equal(await evaluate('document.querySelector("#bc-right-boot").value'),'boot-three');
  await evaluate('document.querySelector("#bc-run").click()');
  for(let n=0;n<30 && !await evaluate('document.querySelectorAll("#bc-diff .bc-row").length === 2');n++)await delay(100);
  assert.ok(await evaluate('document.querySelector("#bc-clues").textContent.includes("mmc timeout")'));
  assert.equal(await evaluate('document.querySelector(".bc-inline-remove").textContent'), '2');
  assert.equal(await evaluate('document.querySelector(".bc-inline-add").textContent'), '6');
  assert.ok(await evaluate('document.querySelector("#boot-compare-dialog").getBoundingClientRect().width > innerWidth * .95'));
  const compareShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-boot-compare.png'),Buffer.from(compareShot.data,'base64'));
  // A horizontal scroller inside each log line must pass vertical wheel input
  // to the comparison pane, including over the actual changed characters.
  await evaluate(`(() => {
    const diff=document.querySelector('#bc-diff'), row=diff.querySelector('.bc-row');
    row.querySelectorAll('.bc-content').forEach(cell=>cell.appendChild(document.createTextNode('x'.repeat(2000))));
    for(let n=0;n<100;n++)diff.appendChild(row.cloneNode(true));
  })()`);
  async function compareWheelPoint(selector) {
    const point = await evaluate(`new Promise(resolve => {
      const results = document.querySelector('#bc-results');
      results.scrollTop = 0;
      // Let the browser paint the new scroll bounds before dispatching input.
      requestAnimationFrame(() => requestAnimationFrame(() => {
        const target = document.querySelector(${JSON.stringify(selector)});
        const bounds = target.getBoundingClientRect();
        const x = bounds.left + Math.min(10, bounds.width / 2);
        const y = bounds.top + bounds.height / 2;
        const hit = document.elementFromPoint(x, y);
        resolve({x, y, targetHit: target.contains(hit), scrollRange: results.scrollHeight - results.clientHeight});
      }));
    })`);
    assert.ok(point.scrollRange > 0, 'comparison results must overflow before sending wheel input');
    assert.ok(point.targetHit, 'wheel coordinates must hit ' + selector);
    const {x, y} = point;
    await rpc('Input.dispatchMouseEvent', {type:'mouseMoved', x, y});
    return {x, y};
  }
  for (const selector of ['.bc-content', '.bc-inline-add', '.bc-line-no', '.bc-clue-text']) {
    const point = await compareWheelPoint(selector);
    await rpc('Input.dispatchMouseEvent',{type:'mouseWheel',...point,deltaX:0,deltaY:180});
    for(let n=0;n<20 && !await evaluate('document.querySelector("#bc-results").scrollTop>0');n++)await delay(50);
    assert.ok(await evaluate('document.querySelector("#bc-results").scrollTop>0'),'vertical wheel over '+selector);
  }
  const horizontalPoint = await compareWheelPoint('.bc-content');
  await rpc('Input.dispatchMouseEvent',{type:'mouseWheel',...horizontalPoint,deltaX:200,deltaY:0});
  for(let n=0;n<20 && !await evaluate('document.querySelector(".bc-content").scrollLeft>0');n++)await delay(50);
  assert.ok(await evaluate('document.querySelector(".bc-content").scrollLeft>0'),'horizontal scrolling remains available');
  await evaluate('document.querySelector("#bc-close").click()');
  await evaluate('document.querySelector("#b-info").click()');
  assert.notEqual(await evaluate('getComputedStyle(document.querySelector("#d-info")).display'),'none');
  await evaluate('document.querySelector("#b-info").click()');
  await evaluate('document.querySelector("#d-activity button").click()');
  await delay(700);
  assert.deepEqual(posts,[], 'viewing an agent session must not send reports or resize it');
  assert.equal(await evaluate('testTerm.options.fontSize'), 14.5, 'SSH uses the readable default font size');
  assert.ok(await evaluate('testTerm.cols > 80'), 'terminal fits the detail panel');
  const columnsFit = `(() => {
    const host=document.querySelector('#d-term');
    const screen=host.querySelector('.xterm-screen').getBoundingClientRect();
    const viewport=host.querySelector('.xterm-viewport');
    const cell=testTerm._core._renderService.dimensions.css.cell.width;
    const drawn=testTerm.cols*cell;
    return drawn <= screen.width+1 && screen.width <= viewport.clientWidth+1 &&
      viewport.clientWidth-drawn < cell+1;
  })()`;
  assert.ok(await evaluate(columnsFit), 'SSH columns must fit inside the visible screen');
  await evaluate('document.querySelector("#b-records").click()');
  await delay(200);
  assert.ok(await evaluate(columnsFit), 'SSH columns must still fit with records open');
  const recordsShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-records.png'),Buffer.from(recordsShot.data,'base64'));
  await evaluate('new Promise(resolve => testTerm.write("\\r\\nroot@bianbu:~# uname -a\\r\\nLinux riscv64\\r\\n", resolve))');
  await evaluate('document.querySelector("#b-command-nav").click()');
  assert.ok(await evaluate('document.querySelectorAll("#d-command-nav .command-nav-item").length >= 1'));
  await evaluate('Array.from(document.querySelectorAll("#d-command-nav .command-nav-item")).at(-1).click()');
  assert.ok(await evaluate('testTerm.getSelection().includes("uname -a")'));
  const inputNavShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-input-nav.png'),Buffer.from(inputNavShot.data,'base64'));
  await evaluate('document.querySelector("#b-records").click()');
  assert.ok(await evaluate('document.querySelectorAll("#d-logs details[open] .boot-row").length >= 2'));
  await evaluate('document.querySelector("#d-logs details:nth-child(2) summary").click()');
  for(let n=0;n<30 && !await evaluate('!!document.querySelector("#d-logs details:nth-child(2) .boot-row")');n++)await delay(50);
  assert.ok(await evaluate('document.querySelector("#d-logs details:nth-child(2)").textContent.includes("启动 #")'));
  await evaluate('document.querySelector("#b-records").click()');
  await delay(100);
  assert.ok(await evaluate(`new Promise(resolve => {
    testTerm.reset();
    testTerm.write('x'.repeat(testTerm.cols - 1) + 'YZ', () => {
      const first=testTerm.buffer.active.getLine(0)?.translateToString(true) || '';
      const second=testTerm.buffer.active.getLine(1)?.translateToString(true) || '';
      resolve(first.endsWith('Y') && second.startsWith('Z'));
    });
  })`), 'SSH wraps immediately after its last visible column');
  assert.equal(await evaluate('document.querySelector("#b-send").disabled'), true);
  await evaluate('document.querySelector("#d-logs button").click()');
  await delay(500);
  assert.ok(await evaluate('testTerm.markers.length >= 2'),
    'archived shell commands get default xterm line decorations');
  assert.ok(await evaluate('Array.from({length:testTerm.buffer.active.length},(_,i)=>testTerm.buffer.active.getLine(i)?.translateToString(true)||"").join("\\n").includes("Linux bianbu 6.6.63 riscv64")'));
  assert.ok(await evaluate('Array.from({length:testTerm.buffer.active.length},(_,i)=>testTerm.buffer.active.getLine(i)?.translateToString(true)||"").some(line=>line.startsWith("Linux bianbu 6.6.63 riscv64"))'), 'archived LF must return to column zero');
  assert.ok(await evaluate('document.querySelector("#d-tabs").textContent.includes("串口日志")'));
  assert.equal(await evaluate('document.querySelector("#b-send").disabled'),true);
  assert.equal(await evaluate('testTerm.options.convertEol'),true);
  assert.equal(await evaluate('testTerm.options.fontSize'), 14.5, 'archive uses the readable default font size');
  assert.equal(await evaluate('globalThis.injected === undefined'),true);
  assert.deepEqual(posts,[], 'viewing an archived terminal must remain read-only');
  const viewportFits = `(() => {
    const host = document.querySelector('#d-term').getBoundingClientRect();
    const viewport = document.querySelector('#d-term .xterm-viewport').getBoundingClientRect();
    const controls = document.querySelector('.sendrow').getBoundingClientRect();
    return document.scrollingElement.scrollHeight <= window.innerHeight + 1 &&
      viewport.bottom <= host.bottom - 8 && host.bottom <= controls.top + 1 &&
      host.height >= 200;
  })()`;
  assert.ok(await evaluate(viewportFits), 'desktop page and terminal must fit the viewport with bottom clearance');


  const screenshot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-desktop.png'),Buffer.from(screenshot.data,'base64'));
  const transferMetrics=await evaluate(`(async () => {
    const original=window.fetch.bind(window), values=[];
    let phase='upload', taskPolls=0, starts=0;
    const output=document.querySelector('#ft-status');
    const observer=new MutationObserver(()=>values.push(output.textContent));
    observer.observe(output,{childList:true,characterData:true,subtree:true});
    const polls={upload:0,copy:0};
    window.fetch=async (url,options) => {
      if (String(url)==='/api/task-start') {
        starts++;
        return {ok:true,json:async()=>({task:{id:'browser-'+phase,state:'running',progress:{done:0,total:4096}}})};
      }
      if (String(url).startsWith('/api/task?')) {
        taskPolls++; polls[phase]++;
        const task=polls[phase]===1 ? {id:'browser-'+phase,state:'running',progress:{done:2048,total:4096}}
          : {id:'browser-'+phase,state:'completed',progress:{done:4096,total:4096},result:{ok:true,size:4096,
              path:'/tmp/target.bin',sha256:'mock-sha',rate_diagnostics:{effective_kib_s:8,source_kib_s:13,destination_kib_s:8}}};
        return {ok:true,json:async()=>({task})};
      }
      if (String(url).startsWith('/api/artifact-')) {
        const action=String(url).split('-').pop();
        return {ok:true,json:async()=>({artifact: action==='create' ? {id:'stage'}
          : action==='append' ? {received:4096} : {size:4096,sha256:'a'.repeat(64)}})};
      }
      if (String(url).startsWith('/api/file-transfer/')) throw new Error('foreground UART API called');
      return original(url,options);
    };
    try {
      document.querySelector('#b-file-transfer').click();
      const selected=new DataTransfer(); selected.items.add(new File([new Uint8Array(4096)],'demo.bin'));
      document.querySelector('#ft-file').files=selected.files;
      document.querySelector('#ft-file').dispatchEvent(new Event('change'));
      document.querySelector('#ft-start').click();
      for(let n=0;n<40 && !output.textContent.includes('上传完成');n++)
        await new Promise(resolve=>setTimeout(resolve,50));
      const answer={values,final:output.textContent};
      phase='copy';
      document.querySelector('#ft-mode').value='copy';
      document.querySelector('#ft-mode').dispatchEvent(new Event('change'));
      document.querySelector('#ft-source').value='/tmp/source.bin';
      document.querySelector('#ft-source').dispatchEvent(new Event('input'));
      document.querySelector('#ft-target').value='/tmp/target.bin';
      document.querySelector('#ft-target').dispatchEvent(new Event('input'));
      document.querySelector('#ft-start').click();
      for(let n=0;n<40 && !output.textContent.includes('板间复制完成');n++)
        await new Promise(resolve=>setTimeout(resolve,50));
      answer.copyFinal=output.textContent; answer.starts=starts; answer.taskPolls=taskPolls;
      document.querySelector('#ft-close').click();
      return answer;
    } finally {window.fetch=original;observer.disconnect();}
  })()`);
  assert.ok(transferMetrics.values.some(value=>value.includes('/s') && value.includes('预计剩余')),
    'active transfer should show estimated rate and remaining time');
  assert.ok(transferMetrics.final.includes('平均') && transferMetrics.final.includes('/s'));
  assert.equal(transferMetrics.starts, 2, 'upload and copy must each start exactly one collector task');
  assert.ok(transferMetrics.taskPolls >= 2, 'browser must follow collector progress');
  assert.ok(transferMetrics.copyFinal.includes('板间复制完成'));
  await rpc('Emulation.setDeviceMetricsOverride',{width:1366,height:768,deviceScaleFactor:1,mobile:false});
  await delay(150);
  assert.ok(await evaluate(viewportFits), 'laptop-height terminal must keep the last row visible');
  assert.ok(await evaluate(columnsFit), 'laptop-width terminal must wrap before clipping');
  assert.ok(await evaluate('document.querySelector("#d-term").getBoundingClientRect().height >= 480'),
    'laptop-height view must give most of the screen to the terminal');
  const laptopShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-laptop.png'),Buffer.from(laptopShot.data,'base64'));
  await rpc('Emulation.setDeviceMetricsOverride',{width:850,height:800,deviceScaleFactor:1,mobile:false});
  await delay(100);
  assert.ok(await evaluate(viewportFits), 'tablet-height terminal must fit without page scrolling');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1366,height:768,deviceScaleFactor:1,mobile:false});
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'dark'}]});
  await delay(100);
  const darkShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-dark.png'),Buffer.from(darkShot.data,'base64'));
  await rpc('Emulation.setEmulatedMedia',{features:[{name:'prefers-color-scheme',value:'light'}]});
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await delay(300);
  assert.ok(await evaluate('document.documentElement.scrollWidth <= window.innerWidth + 1'),'mobile layout must not overflow');
  assert.ok(await evaluate(viewportFits), 'mobile page and terminal must fit the viewport with bottom clearance');
  assert.ok(await evaluate(columnsFit), 'mobile terminal must wrap before clipping');
  await evaluate('document.querySelector("#d-tabs button").click()');
  await delay(200);
  assert.ok(await evaluate('testTerm.rows >= 50'), 'firmware must retain its full logical screen');
  const firmwareFit = await evaluate(`(() => {const host=document.querySelector('#d-term');const screen=host.querySelector('.xterm-screen');return {screen:screen.getBoundingClientRect().height,viewport:host.querySelector('.xterm-viewport').clientHeight,fontSize:testTerm.options.fontSize,rows:testTerm.rows}})()`);
  assert.ok(firmwareFit.screen <= firmwareFit.viewport + 1,
    'firmware rows should fit the viewport: ' + JSON.stringify(firmwareFit));
  assert.ok(firmwareFit.fontSize >= 13, 'a fixed grid must not scale down to an unreadable font');
  assert.ok(await evaluate(`(() => {const v=document.querySelector('#d-term .xterm-viewport');return v.scrollHeight>v.clientHeight})()`),
    'prior serial output should remain scrollable');
  assert.ok(await evaluate(`(() => {
    const host=document.querySelector('#d-term');
    host.scrollLeft=host.scrollWidth;
    const r=host.querySelector('.xterm-viewport').getBoundingClientRect();
    const edge=document.elementFromPoint(r.right-5,host.getBoundingClientRect().top+50);
    host.scrollLeft=0;
    return edge?.classList.contains('xterm-viewport');
  })()`), 'the serial scrollbar must be reachable by panning right');
  const mobileScroll = await evaluate(`(() => {
    const host=document.querySelector('#d-term');
    host.scrollTop=0;
    host.querySelector('.xterm-viewport').scrollTop=0;
    const r=host.getBoundingClientRect();
    return {x:r.left+20,y:r.top+20};
  })()`);
  await rpc('Input.dispatchMouseEvent',{type:'mouseWheel',x:mobileScroll.x,y:mobileScroll.y,deltaX:0,deltaY:180});
  await delay(100);
  assert.ok(await evaluate('document.querySelector("#d-term .xterm-viewport").scrollTop > 0'),
    'mobile serial history should remain scrollable');
  if (process.argv.includes('--terminal-touch-only')) {
    await rpc('Emulation.setTouchEmulationEnabled',{enabled:true,maxTouchPoints:2});
    async function checkTouchScroll() {
      const touchPoint = await evaluate(`(async () => {
        await new Promise(resolve=>testTerm.write('\\r\\nphone scroll fixture'.repeat(180),resolve));
        testTerm.scrollToLine(60);
        await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve)));
        const host=document.querySelector('#d-term');
        host.scrollTop=0;
        const screen=host.querySelector('.xterm-screen').getBoundingClientRect();
        window.terminalTouchClicks=0;
        document.querySelector('#d-term').addEventListener('click',()=>window.terminalTouchClicks++,{once:true});
        return {x:Math.round(screen.left+40),y:Math.round(screen.top+host.clientHeight/2),rowHeight:screen.height/testTerm.rows};
      })()`);
      const topRow = () => evaluate('testTerm.buffer.active.viewportY');
      const touch = (type, offset=0) => rpc('Input.dispatchTouchEvent',
        {type,touchPoints:type==='touchEnd'?[]:[{x:touchPoint.x,y:touchPoint.y+offset}]});
      const shortDrag = Math.max(4,Math.floor(touchPoint.rowHeight/2)+1);
      const startingRow = await topRow();
      await touch('touchStart');
      await touch('touchMove',shortDrag);
      await delay(40);
      assert.equal(await topRow(),startingRow-1,'a short finger drag should immediately move one row');
      await evaluate("new Promise(resolve=>testTerm.write('\\r\\noutput during touch',resolve))");
      await touch('touchMove',0);
      await delay(40);
      assert.equal(await topRow(),startingRow,'reversing the drag during new output should return to the original row');
      await touch('touchEnd');
      await delay(40);
      assert.equal(await evaluate('window.terminalTouchClicks'),0,'a short drag must not focus the terminal as a tap');
      await touch('touchStart');
      await touch('touchEnd');
      for (let frame = 0; frame < 12 && !await evaluate('window.terminalTouchClicks'); frame++) await delay(25);
      assert.equal(await evaluate('window.terminalTouchClicks'),1,'a genuine tap should still reach the terminal');
      await touch('touchStart');
      for (let rows = 2; rows <= 8; rows += 2) {
        await touch('touchMove', Math.round(touchPoint.rowHeight * rows));
        for (let frame = 0; frame < 8 && await topRow() !== startingRow-rows; frame++) await delay(25);
        assert.equal(await topRow(),startingRow-rows,'scroll should keep following the finger before release');
      }
      await touch('touchEnd');
    }
    await checkTouchScroll();
    await evaluate(`document.activeElement.blur();Array.from(document.querySelectorAll('#d-tabs button'))
      .find(button=>button.textContent.includes('串口日志')).click();`);
    for(let n=0;n<20&&!await evaluate('testTerm.options.convertEol');n++)await delay(50);
    assert.equal(await evaluate('testTerm.options.convertEol'),true,'touch fixture must switch to the archive');
    await checkTouchScroll();
    await rpc('Emulation.setTouchEmulationEnabled',{enabled:false});
    console.log('Mobile terminal touch passed on live serial and archive: continuous drag, incoming output, reversal and tap.');
    return;
  }
  const regularHeight = await evaluate('document.querySelector("#d-term").getBoundingClientRect().height');
  await evaluate('document.querySelector("#b-expand").click()');
  await delay(200);
  assert.ok(await evaluate('document.querySelector("#d-term").getBoundingClientRect().height') > regularHeight + 70,
    'maximized firmware terminal must reclaim space from board chrome');
  assert.ok(await evaluate('document.scrollingElement.scrollHeight <= window.innerHeight + 1'));
  const expandedShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-max.png'),Buffer.from(expandedShot.data,'base64'));
  await evaluate('document.querySelector("#b-expand").click()');
  await delay(100);
  await evaluate('document.querySelector("#b-records").click()');
  await delay(200);
  assert.ok(await evaluate('document.scrollingElement.scrollHeight <= window.innerHeight + 1'),
    'opening records must not make the page scroll');
  assert.ok(await evaluate('document.querySelector("#d-term").getBoundingClientRect().height >= 120'),
    'terminal must remain usable with records open');
  const mobile=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-mobile.png'),Buffer.from(mobile.data,'base64'));
  await evaluate('document.querySelector("#b-records").click()');
  await delay(150);
  assert.ok(!await evaluate('document.querySelector("#console-layout").classList.contains("records-open")'));
  // Native mouse scrollbar tracks belong to desktop mode. Mobile Chromium
  // uses an overlay scroll indicator rather than a clickable desktop track.
  await rpc('Emulation.setDeviceMetricsOverride',{width:1366,height:768,deviceScaleFactor:1,mobile:false});
  await delay(300);
  // Reset through xterm so its logical position and the DOM viewport agree.
  // A direct scrollTop assignment races xterm's queued viewport synchronization
  // after the mobile/desktop resize and can be undone during the native click.
  await evaluate('new Promise(resolve => { testTerm.scrollToTop(); requestAnimationFrame(() => requestAnimationFrame(resolve)); })');
  const track = await evaluate(`(() => {const v=document.querySelector('#d-term .xterm-viewport');const r=v.getBoundingClientRect();return {x:r.right-5,y:r.bottom-12,top:v.scrollTop,height:v.clientHeight,scrollHeight:v.scrollHeight,width:v.offsetWidth,clientWidth:v.clientWidth,hit:document.elementFromPoint(r.right-5,r.bottom-12)?.className}})()`);
  assert.equal(track.top, 0, 'desktop scrollbar fixture must start at the top');
  assert.ok(track.scrollHeight > track.height, 'desktop scrollbar fixture must have scrollable history');
  assert.ok(track.width > track.clientWidth, 'desktop fixture must expose a native scrollbar track');
  assert.equal(track.hit, 'xterm-viewport', 'desktop scrollbar track must receive mouse input');
  await rpc('Input.dispatchMouseEvent',{type:'mousePressed',x:track.x,y:track.y,button:'left',clickCount:1});
  await rpc('Input.dispatchMouseEvent',{type:'mouseReleased',x:track.x,y:track.y,button:'left',clickCount:1});
  // Native scroll application is asynchronous; require observable movement,
  // with a bounded wait rather than assuming a particular frame duration.
  for (let n = 0; n < 20 && !await evaluate('document.querySelector("#d-term .xterm-viewport").scrollTop > 0'); n++) await delay(50);
  assert.ok(await evaluate('document.querySelector("#d-term .xterm-viewport").scrollTop > 0'),
    'clicking the visible serial scrollbar must move through history: ' + JSON.stringify(track));
  assert.deepEqual(errors,[]);
  // Live handoff without Linux version: clear all old firmware cells/attributes
  // on the earliest kernel clock, including an incomplete header across reads.
  await evaluate("new Promise(resolve => testTerm.write(String.fromCharCode(27)+'[47m'+String.fromCharCode(27)+'[2J'+String.fromCharCode(27)+'[50;1Hlast firmware row', resolve))");
  assert.notEqual(await evaluate('testTerm.buffer.active.getLine(testTerm.buffer.active.baseY).getCell(0).getBgColorMode()'),0,'fixture must actually contain a firmware background');
  serialLiveChunks.push('\r\n[    0.000');
  serialLiveChunks.push('000] SBI DBCN extension detected\r\n[    0.000000] earlycon: sbi0 enabled\r\n');
  // Small desktops may wrap either kernel message. Reassemble only the
  // physical rows xterm marks as continuations, retaining genuine blank rows.
  const linesFrom = start => `(() => {
    const buffer = testTerm.buffer.active;
    const lines = [];
    for (let i = ${start}; i < buffer.length; i++) {
      const line = buffer.getLine(i);
      const value = line.translateToString(!buffer.getLine(i + 1)?.isWrapped);
      if (line.isWrapped && lines.length) lines[lines.length - 1] += value;
      else lines.push(value);
    }
    return lines;
  })()`;
  const logicalRows = linesFrom('0');
  const visibleRows = linesFrom('testTerm.buffer.active.baseY');
  // Line zero is the oldest scrollback row. Check the first row of the
  // current screen separately from the history that must survive the menu.
  const bootTop = 'testTerm.buffer.active.getLine(testTerm.buffer.active.baseY)';
  for(let n=0;n<40 && !await evaluate(bootTop + "?.translateToString().includes('SBI DBCN')");n++)await delay(50);
  assert.equal(await evaluate(visibleRows + '[0]'), '[    0.000000] SBI DBCN extension detected');
  assert.equal(await evaluate(bootTop + '.getCell(0).getBgColorMode()'),0,'firmware background must reset');
  assert.ok(await evaluate(`Array.from({length:testTerm.buffer.active.length},(_,i)=>testTerm.buffer.active.getLine(i)?.translateToString()||'').every(s=>!s.includes('last firmware row'))`));
  assert.ok(await evaluate(`Array.from({length:testTerm.buffer.active.baseY},(_,i)=>testTerm.buffer.active.getLine(i)?.translateToString(true)).includes('serial line 0')`),
    'the first line of plain serial output must survive a menu without a ROM banner');
  // Captured systemd size probe: without a CPR reply it never restores the
  // original cursor. Merely suppressing replies leaves a screen-sized gap.
  serialLiveChunks.push('[    1.326449] pcieport: failed with rc=-22\r\n\x1bP+q6E616D65\x1b\\\x1b[6n\x1b[32766;');
  serialLiveChunks.push('32766H\x1b[6n\x1b[!p\x1b]104\x1b\\\x1b[0m\x1b[?7h\x1b[1G\x1b[0J\x1b]3008;start=test-boot;type=boot\x1b\\[    3.516763] dracut-cmdline: copymods warning\r\n');
  for (let n = 0; n < 40 && !await evaluate(logicalRows + ".some(line => line.includes('copymods warning'))"); n++) await delay(50);
  const probeLines = await evaluate(logicalRows);
  const beforeProbe = probeLines.findIndex(line => line.includes('pcieport: failed with rc=-22'));
  assert.ok(beforeProbe >= 0, 'kernel message before the probe must be rendered in full');
  assert.equal(probeLines.findIndex(line => line.includes('dracut-cmdline: copymods warning')), beforeProbe + 1,
    'systemd size probe must not insert blank rows between kernel messages');
  assert.deepEqual(posts,[], 'passive size probes must not send terminal replies to the board');
  // Leave the cursor on the last menu row. A newline before the kernel
  // banner must not scroll the first menu row into the loader history.
  const loaderText = '\x00sys: 0x10000200\r\nU-Boot SPL 2022.10\r\nU-Boot 2022.10\r\n'
    + Array.from({length:80},(_,i)=>'loader line '+i+'\r\n').join('');
  const menuText = '\x1b[2J\x1b[r\x1b[47m\x1b[HGRUB-FIRST\x1b[50;1HGRUB-LAST';
  const firstKernel = '<6>[    0.000000] Linux version 6.18';
  serialLiveChunks.push(loaderText + menuText);
  for(let n=0;n<50 && !await evaluate(logicalRows + ".some(line=>line.includes('GRUB-LAST'))");n++)await delay(50);
  const bootLines = await evaluate(logicalRows);
  assert.ok(bootLines.includes('GRUB-FIRST') && bootLines.includes('GRUB-LAST'));
  assert.equal(await evaluate('testTerm.rows'),50);
  assert.equal(await evaluate('testTerm.buffer.active.getLine(testTerm.buffer.active.baseY + 49).translateToString(true)'),'GRUB-LAST');
  assert.equal(await evaluate('testTerm.buffer.active.type'), 'normal');
  assert.ok(await evaluate('testTerm.buffer.active.baseY') >= 80, 'the loader remains scrollable while the menu is open');
  assert.notEqual(await evaluate(bootTop + '.getCell(0).getBgColorMode()'),0);
  serialLiveChunks.push('\r\n' + firstKernel.slice(0,14), firstKernel.slice(14) + '\r\n[    1.123456] ready\r\n');
  for(let n=0;n<50 && !await evaluate(logicalRows + ".includes('[    1.123456] ready')");n++)await delay(50);
  const combined = await evaluate(logicalRows);
  const expected = loaderText.slice(1).trimEnd().split('\r\n');
  assert.deepEqual(combined.slice(0,expected.length+2), [...expected,firstKernel,'[    1.123456] ready']);
  assert.ok(combined.every(row=>!/(GRUB-|SBI DBCN|copymods warning|serial line )/.test(row)));
  assert.equal(await evaluate(visibleRows + '[0]'),firstKernel);
  assert.equal(await evaluate(bootTop + '.getCell(0).getBgColorMode()'),0);
  await evaluate('testTerm.scrollToTop()');
  assert.equal(await evaluate('testTerm.buffer.active.viewportY'),0);
  assert.equal(await evaluate('testTerm.buffer.active.getLine(testTerm.buffer.active.viewportY).translateToString(true)'),expected[0]);
  await evaluate('testTerm.scrollToBottom()');
  assert.equal(await evaluate('testTerm.buffer.active.viewportY'),await evaluate('testTerm.buffer.active.baseY'));
  assert.deepEqual(posts,[], 'replaying boot output and scrolling must be passive');
  // Legacy raw UART. GRUB paints the selection and timer in place, then
  // clears twice before Linux. Keep just the final frame above the viewport.
  const grub = '\x00sys: 0x1234\r\nOpenSBI\r\n\x1b[2J\x1b[50;1HUEFI prompt'
    + '\x1b[2J\x1b[02;20HGNU GRUB  version 2.12\x1b[05;02H|\x1b[1;37;44m*Debian GNU/Linux'
    + '\x1b[0;36;44m\x1b[06;02H| Advanced options\x1b[07;02H| UEFI Firmware Settings'
    + '\x1b[0m\x1b[48;01HBoot in 1s\x1b[48;01HBoot in 0s';
  serialLiveChunks.push(grub + '\x1b[2', 'J\x1b[01;01H\x1b[2JLoading Linux ...\r\nLoading initial ramdisk ...\r\n[    0.',
    '000000] Booting Linux on hartid 0\r\n');
  const kernelLine = '[    0.000000] Booting Linux on hartid 0';
  for (let n=0;n<60 && !await evaluate(logicalRows + '.includes(' + JSON.stringify(kernelLine) + ')');n++) await delay(50);
  const grubRows = await evaluate(logicalRows);
  assert.deepEqual(grubRows.map(row => row.trim()).filter(Boolean), [
    'sys: 0x1234', 'OpenSBI', 'GNU GRUB  version 2.12', '|*Debian GNU/Linux', '| Advanced options',
    '| UEFI Firmware Settings', 'Boot in 0s', 'Loading Linux ...', 'Loading initial ramdisk ...', kernelLine
  ]);
  assert.equal(await evaluate(visibleRows + '[0]'),kernelLine);
  assert.equal(await evaluate(bootTop + '.getCell(0).getBgColorMode()'),0);
  await evaluate('testTerm.scrollToTop()');
  assert.equal(await evaluate('testTerm.buffer.active.viewportY'),0);
  const selected = grubRows.findIndex(row => row.includes('*Debian'));
  assert.equal(selected - grubRows.findIndex(row => row.includes('GNU GRUB')),3);
  // The heading can wrap on a narrow viewport. Inspect the physical cell
  // containing the selection rather than indexing it by logical line.
  const highlight = await evaluate(`(() => {
    const buf = testTerm.buffer.active;
    for (let i=0; i<buf.baseY; i++) {
      const line = buf.getLine(i);
      if (line.translateToString(true).includes('*Debian')) {
        const cell = line.getCell(2);
        return [cell.getChars(), cell.getBgColor(), !!cell.isBold()];
      }
    }
  })()`);
  assert.deepEqual(highlight, ['*',4,true]);
  await evaluate('testTerm.scrollToBottom()');
  assert.deepEqual(posts,[], 'GRUB history must not send input');
  // Booting overwrites the countdown on the bottom row. The following
  // line feed scrolls away the GRUB title even before the screen is erased.
  const lastRow = '\x00sys: 0x5678\r\nOpenSBI\r\n\x1b[2J\x1b[2;10HGNU GRUB  version 2.12'
    + '\x1b[5;2H|*Desktop\x1b[48;2HBoot in 0s\x1b[48;2HBooting Desktop\r';
  for (const clear of [true, false]) {
    const nextKernel = '[    0.000000] Booting kernel ' + (clear ? 'A' : 'B');
    const loading = 'Loading Linux ...\r\n' + nextKernel + '\r\n';
    if (clear) serialLiveChunks.push(lastRow + '\n\x1b[2J\x1b[H\x1b[2J' + loading);
    else serialLiveChunks.push(lastRow.replace('Booting Desktop', '\x1b[44m\x1b[KBooting Desktop\x1b[0m'), '\n' + loading);
    for (let n=0;n<60 && !await evaluate(logicalRows + '.includes(' + JSON.stringify(nextKernel) + ')');n++) await delay(50);
    const afterScroll = await evaluate(logicalRows);
    assert.deepEqual(afterScroll.map(row => row.trim()).filter(Boolean), [
      'sys: 0x5678', 'OpenSBI', 'GNU GRUB  version 2.12', '|*Desktop', 'Booting Desktop', 'Loading Linux ...', nextKernel
    ]);
    assert.equal(await evaluate(visibleRows + '[0]'), nextKernel);
  }
  assert.deepEqual(posts, [], 'retaining a scrolling menu must not send input');
  // The records pane holds the terminal's pre-open dimensions, including
  // across our synthetic mobile-to-desktop switch. Start the large viewport
  // replay at the size a full-width desktop user actually has.
  await evaluate('if (!document.querySelector("#d-records").hidden) document.querySelector("#b-records-close").click()');
  await evaluate(`document.querySelector('#d-status').textContent=' 正在从采集缓冲完整重绘…'`);
  await evaluate('new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)))');
  await delay(100);
  const sourceRows=await evaluate(`(() => {const v=testTerm.element.querySelector('.xterm-viewport');return Math.floor((v.clientHeight-2)/testTerm._core._renderService.dimensions.css.cell.height);})()`), sourceCols=await evaluate(`(() => {const v=testTerm.element.querySelector('.xterm-viewport');return Math.floor((v.clientWidth-17)/testTerm._core._renderService.dimensions.css.cell.width);})()`);
  const preMetrics=await evaluate(`({font:testTerm.options.fontSize,cols:testTerm.cols,rows:testTerm.rows,cell:testTerm._core._renderService.dimensions.css.cell,width:testTerm.element.querySelector('.xterm-viewport').clientWidth,height:testTerm.element.querySelector('.xterm-viewport').clientHeight})`);
  assert.ok(sourceRows>24,'kernel text retains the large viewport');
  // A board already synchronized to the primary window now starts APT.
  serialPayload = 'Linux version 6.18.0\r\n' + '\x1b[8;'+sourceRows+';'+sourceCols+'t'
    + Array.from({length:80},(_,i)=>'apt preamble '+i+'\r\n').join('')
    + '\n\x1b7\x1b[0;'+(sourceRows-1)+'r\x1b8\x1b[1A'
    + '\x1b7\x1b['+sourceRows+';0fProgress: [ 88%]\x1b8'
    + Array.from({length:40},(_,i)=>'Unpacking package '+i+'\r\n').join('');
  await evaluate('document.querySelector("#b-redraw").click()');
  for(let n=0;n<30 && !await evaluate(`Array.from({length:testTerm.rows},(_,i)=>testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+i)?.translateToString()||'').some(s=>s.includes('Progress:'))`);n++)await delay(100);
  const cursorBefore = await evaluate('testTerm.buffer.active.cursorY');
  const postsBefore = posts.length;
  await evaluate('testTerm.focus()');
  for (const [key, code] of [['ArrowUp',38],['ArrowDown',40]]) {
    await rpc('Input.dispatchKeyEvent',{type:'keyDown',key,code:key,windowsVirtualKeyCode:code});
    await rpc('Input.dispatchKeyEvent',{type:'keyUp',key,code:key,windowsVirtualKeyCode:code});
  }
  await delay(150);
  assert.ok(posts.length > postsBefore,'APT arrows retain normal board passthrough');
  await evaluate("new Promise(resolve => testTerm.write('^[[A^[[B', resolve))");
  assert.equal(await evaluate('testTerm.buffer.active.cursorY'),cursorBefore,'visible arrow echo must not move stdout cursor');
  serialPayload += '\n\x1b7\x1b[0;'+sourceRows+'r\x1b8\x1b[1A\x1b[J'
    + Array.from({length:30},(_,i)=>'post-install line '+i+'\r\n').join('')
    + 'root@ubuntu:~# ';
  await evaluate('document.querySelector("#b-redraw").click()');
  for(let n=0;n<30 && !await evaluate(`testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+testTerm.buffer.active.cursorY)?.translateToString().includes('root@ubuntu')`);n++)await delay(100);
  const aptScreen=await evaluate(`(() => {const b=testTerm.buffer.active;return {cols:testTerm.cols,rows:testTerm.rows,fontSize:testTerm.options.fontSize,cursor:b.cursorY,lines:Array.from({length:testTerm.rows},(_,i)=>b.getLine(b.baseY+i)?.translateToString())};})()`);
  assert.equal(aptScreen.fontSize,14.5,'APT must not shrink the terminal font: '+JSON.stringify({sourceRows,sourceCols,preMetrics,current:await evaluate(`({font:testTerm.options.fontSize,cols:testTerm.cols,rows:testTerm.rows,cell:testTerm._core._renderService.dimensions.css.cell,width:testTerm.element.querySelector('.xterm-viewport').clientWidth,height:testTerm.element.querySelector('.xterm-viewport').clientHeight})`)}));
  assert.ok(aptScreen.rows > 24,'serial must retain the large browser viewport');
  assert.equal(aptScreen.cursor,aptScreen.rows-1,'ordinary output must return to the bottom row after apt');
  assert.ok(aptScreen.lines[aptScreen.rows-1].includes('root@ubuntu:~#'));
  assert.ok(aptScreen.lines[aptScreen.rows-2].includes('post-install line 29'));
  assert.ok(!aptScreen.lines.some(line=>line.includes('Progress:')),'finished progress must not remain in the middle');
  // Re-open the same capture in a shorter/narrower desktop window. The logical
  // screen and cursor must be identical; only font pixels adapt to its viewport.
  await rpc('Emulation.setDeviceMetricsOverride',{width:1100,height:620,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector(\'[data-key="milkv2"]\').click()');
  for(let n=0;n<40 && !await evaluate(`testTerm.buffer.active.getLine(testTerm.buffer.active.baseY+testTerm.buffer.active.cursorY)?.translateToString().includes('root@ubuntu')`);n++)await delay(50);
  const observerScreen=await evaluate(`(() => {const b=testTerm.buffer.active;return {cols:testTerm.cols,rows:testTerm.rows,cursor:b.cursorY,lines:Array.from({length:testTerm.rows},(_,i)=>b.getLine(b.baseY+i)?.translateToString())};})()`);
  assert.deepEqual(observerScreen,{cols:aptScreen.cols,rows:aptScreen.rows,cursor:aptScreen.cursor,lines:aptScreen.lines},'shared replay must not depend on browser resolution');
  const bottomFits=await evaluate(`(() => {const v=testTerm.element.querySelector('.xterm-viewport');const c=testTerm._core._renderService.dimensions.css.cell;return {painted:testTerm.rows*c.height,visible:v.clientHeight,columns:testTerm.cols*c.width,width:v.clientWidth-16};})()`);
  assert.ok(bottomFits.painted <= bottomFits.visible && bottomFits.columns <= bottomFits.width,'last row and rightmost column must remain visible: '+JSON.stringify(bottomFits));
  // Shared geometry metadata accompanies arbitrary UART fragments, including
  // fragments inside OSC 3008 and a split string terminator. It is not an ANSI
  // prefix: injecting CSI here cancels OSC and exposes shell context text.
  const shellGeometry={cols:aptScreen.cols,rows:aptScreen.rows};
  const multibyte=Buffer.from('中文');
  const contextFragments=['\r\n\x1b]3008;start=test-command;machine',
    'id=marker-device;bootid=marker-boot;cwd=/root\x1b',
    '\\OSC-replay-output',multibyte.subarray(0,1),multibyte.subarray(1),
    '\r\n\x1b]3008;end=test-command;exit=su',
    'ccess\x1b\\root@ubuntu:~# '];
  for(const data of contextFragments)serialLiveChunks.push({data,geometry:shellGeometry});
  for(let n=0;n<40 && serialLiveChunks.length;n++)await delay(50);
  await delay(100);
  const contextScreen=await evaluate(`Array.from({length:testTerm.buffer.active.length},(_,i)=>testTerm.buffer.active.getLine(i)?.translateToString(true)||'').join(String.fromCharCode(10))`);
  assert.ok(contextScreen.includes('OSC-replay-output中文'), 'metadata must also preserve fragmented UTF-8');
  assert.ok(!/machineid|marker-device|marker-boot|exit=success|exit=su|cwd=/.test(contextScreen),
    'split shell context must stay invisible while geometry metadata updates');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1366,height:768,deviceScaleFactor:1,mobile:false});
  await delay(100);
  // Shared stty marker: use real viewport measurements, then check wrapping.
  await evaluate('if(!document.querySelector("#d-records").hidden)document.querySelector("#b-records-close").click()');
  await delay(100);
  const wideCols = await evaluate(`(() => {const v=testTerm.element.querySelector('.xterm-viewport');const c=testTerm._core._renderService.dimensions.css.cell.width;return Math.floor((v.clientWidth-24)/c);})()`);
  assert.ok(wideCols>80,'desktop serial viewport should support wider columns');
  await evaluate(`new Promise(resolve => testTerm.write(String.fromCharCode(27)+'[8;32;${wideCols}t', resolve))`);
  assert.equal(await evaluate('testTerm.cols'),wideCols);
  assert.equal(await evaluate('testTerm.rows'),32);
  const wideBounds = await evaluate(`(() => {const v=testTerm.element.querySelector('.xterm-viewport');const c=testTerm._core._renderService.dimensions.css.cell.width;return {drawn:testTerm.cols*c,visible:v.clientWidth-16};})()`);
  assert.ok(wideBounds.drawn <= wideBounds.visible,'wide serial columns must remain visible');
  await evaluate(`new Promise(resolve => {testTerm.reset();testTerm.write('X'.repeat(${wideCols-1})+'YZ',resolve);})`);
  assert.ok(await evaluate(`testTerm.buffer.active.getLine(0)?.translateToString(true).endsWith('Y')`));
  assert.ok(await evaluate(`testTerm.buffer.active.getLine(1)?.translateToString(true).startsWith('Z')`));
  // These are isolated HTTP fixtures, with no collector or real board. Label
  // screenshots explicitly so they cannot be mistaken for field evidence.
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  await evaluate(`(() => {const banner=document.createElement('div'); banner.textContent='浏览器测试夹具 · 模拟设备与令牌';
    banner.style.cssText='position:fixed;top:8px;left:8px;z-index:10000;background:#713f12;color:white;padding:8px 12px;border-radius:6px;font:13px sans-serif';
    document.body.appendChild(banner);})()`);
  await runProbeSettings();
  await evaluate('document.querySelector("#b-agent-share").click()');
  assert.equal(await evaluate('document.querySelector("#agent-share-create").disabled'),false);
  await evaluate('(() => { const field = document.querySelector("#agent-share-scope"); field.value = "device"; field.dispatchEvent(new Event("change")); })()');
  assert.ok(await evaluate('document.querySelector("#agent-share-hint").textContent.includes("无需识别")'));
  await evaluate('document.querySelector("#agent-share-create").click()');
  for(let n=0;n<30 && !await evaluate('document.querySelector("#agent-share-text").value.includes("mcpServers")');n++)await delay(50);
  assert.equal(grantPosts[0].scope,'connection');
  const generatedConfig=await evaluate('JSON.parse(document.querySelector("#agent-share-text").value)');
  const [[serviceName, config]]=Object.entries(generatedConfig.mcpServers);
  assert.equal(serviceName, await evaluate('document.querySelector("#agent-share-service-name").textContent'));
  assert.equal(config.url, address + '/mcp');
  assert.equal(config.headers.Authorization,'Bearer decklab-ag-simulated-fixture-only');
  assert.equal(config.type,'http');
  assert.equal(await evaluate('document.querySelector("#agent-share-endpoint").value'), address + '/mcp');
  const mcpShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-share-mcp.png'),Buffer.from(mcpShot.data,'base64'));
  await evaluate('document.querySelector("#agent-share-close").click()');
  await runSshChecks();
  // A registered offline board can plan flashing without opening a UART. The
  // fixtures below only return data and record requests; no tool is executed.
  await evaluate('document.querySelector(\'[data-key="riscv-118"]\').click();document.querySelector("#b-flash").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-artifact")?.options.length>1');n++)await delay(50);
  assert.equal(await evaluate('document.querySelector("#flash-dialog").open'),true);
  assert.ok(await evaluate('document.querySelector("#fl-board").textContent.includes("riscv-118")'));
  assert.ok(await evaluate('document.querySelector("#fl-reset-after").disabled'));
  assert.equal(flashSubmissions.length,0,'opening capabilities must not start flashing');
  async function chooseFlashPartition(action) {
    await evaluate(`(() => {
      const checkbox = document.querySelector('#fl-partitions input');
      if (!checkbox.checked) checkbox.click();
      const image = document.querySelector('#fl-partitions select');
      image.value = 'aaaaaaaaaaaaaaaaaaaaaaaa';
      image.dispatchEvent(new Event('change', {bubbles: true}));
      document.querySelector(${JSON.stringify(action)}).click();
    })()`);
  }
  await evaluate(`(() => {
    const image = document.querySelector('#fl-artifact');
    image.value = 'aaaaaaaaaaaaaaaaaaaaaaaa';
    image.dispatchEvent(new Event('change'));
    const mode = document.querySelector('#fl-mode');
    mode.value = 'partitions';
    mode.dispatchEvent(new Event('change'));
  })()`);
  await chooseFlashPartition('#fl-plan');
  for(let n=0;n<40 && await evaluate('document.querySelector("#fl-start").disabled');n++)await delay(50);
  assert.equal(flashPlans.length,1);
  assert.deepEqual(flashPlans[0].selections,[{storage:'emmc',partition:'rootfs',artifact_id:flashArtifact.id}]);
  assert.equal(flashPlans[0].mode,'partitions');
  assert.equal(Object.hasOwn(flashPlans[0],'connection_id'),false);
  assert.ok(await evaluate('document.querySelector("#fl-preview table").textContent.includes("rootfs")'));
  assert.ok(await evaluate('!document.querySelector("#fl-review").hidden'));
  assert.equal(await evaluate('document.querySelectorAll("#fl-preview .fl-scope-table tr").length'),2,'partition preview must contain exactly the selected write');
  assert.equal(flashSubmissions.length,0,'preview must not submit a write');
  const flashPreviewShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-preview.png'),Buffer.from(flashPreviewShot.data,'base64'));
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await delay(100);
  assert.ok(await evaluate('(()=>{const d=document.querySelector("#flash-dialog"),r=d.getBoundingClientRect();return r.left>=0&&r.right<=innerWidth&&d.scrollWidth<=d.clientWidth+1;})()'), 'mobile flash form must stay inside the viewport');
  const flashMobileShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-preview-mobile.png'),Buffer.from(flashMobileShot.data,'base64'));
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector("#fl-start").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-task-id").textContent.includes("cccccccc")');n++)await delay(50);
  assert.equal(flashSubmissions.length,1);
  assert.equal(flashSubmissions[0].binding_revision,7);
  assert.equal(Object.hasOwn(flashSubmissions[0],'connection_id'),false,'flash submission must use board identity rather than a UART generation');
  assert.ok(flashSubmissions[0].request_id);
  await evaluate('document.querySelector("#fl-close").click()');
  assert.equal(flashRecords[0].state,'running','closing the dialog must leave server work running');
  await rpc('Page.navigate',{url:address + '/#device=' + fixtures[1].serial});
  for(let n=0;n<50 && !await evaluate('document.querySelector("#d-name").textContent.includes("riscv-118")');n++)await delay(100);
  await evaluate('DeckLabI18n.setLocale("zh-CN");document.querySelector("#b-flash").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-task-id").textContent.includes("cccccccc")');n++)await delay(50);
  assert.equal(flashSubmissions.length,1,'reload must recover the original task without submitting again');
  await evaluate('document.querySelector("#fl-task-details").open=true');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-events").textContent.includes("模拟事件")');n++)await delay(50);
  assert.equal(await evaluate('window.flashInjected === true'),false,'events must be rendered as text');
  const flashTaskShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-task.png'),Buffer.from(flashTaskShot.data,'base64'));
  flashRecords[0].state = 'failed';
  Object.assign(flashRecords[0].flash,{recovery_required:true,attempt_id:'simulated-recovery-attempt',
    write_result:'unknown-or-partial',verify_result:'not-completed'});
  for(let n=0;n<50 && await evaluate('document.querySelector("#fl-recovery-field").hidden');n++)await delay(50);
  assert.equal(await evaluate('document.querySelector("#fl-recovery-field").hidden'),false);
  assert.equal(await evaluate('document.querySelector("#fl-release").disabled'),true,'recovery must require an operator reason');
  await evaluate('document.querySelector("#fl-recovery-reason").value="浏览器模拟夹具：已在执行主机确认原进程停止";document.querySelector("#fl-recovery-reason").dispatchEvent(new Event("input"));document.querySelector("#fl-recovery-field").scrollIntoView({block:"center"})');
  assert.equal(await evaluate('document.querySelector("#fl-release").disabled'),false);
  const flashRecoveryShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-recovery.png'),Buffer.from(flashRecoveryShot.data,'base64'));
  await evaluate('document.querySelector("#fl-release").click()');
  for(let n=0;n<40 && flashRecoveryPosts.length<1;n++)await delay(50);
  assert.equal(flashRecoveryPosts.length,1);
  assert.equal(flashRecoveryPosts[0].attempt_id,'simulated-recovery-attempt');
  assert.equal(flashRecoveryPosts[0].confirm_stopped,true);
  assert.equal(flashRecords[0].state,'failed','releasing recovery must preserve the original failed state');
  assert.equal(flashRecords[0].flash.write_result,'unknown-or-partial');
  assert.equal(flashSubmissions.length,1,'recovery must not repeat the flash operation');
  // Personal device positions survive connection state changes and page reload.
  // These are browser fixtures, never a board or registry mutation.
  await evaluate('document.querySelector("#fl-close").click()');
  const directoryOrder = () => evaluate('Array.from(document.querySelectorAll("#grid>.dev")).map(card=>card.dataset.key)');
  const originalOrder = await directoryOrder(), selectedBeforeOrder = await evaluate('document.querySelector("#d-name").textContent');
  await evaluate('document.querySelectorAll("#grid>.dev")[1].focus()');
  await rpc('Input.dispatchKeyEvent',{type:'keyDown',key:'ArrowUp',code:'ArrowUp',modifiers:1,windowsVirtualKeyCode:38});
  await rpc('Input.dispatchKeyEvent',{type:'keyUp',key:'ArrowUp',code:'ArrowUp',modifiers:1,windowsVirtualKeyCode:38});
  const movedOrder = [originalOrder[1],originalOrder[0],...originalOrder.slice(2)];
  assert.deepEqual(await directoryOrder(),movedOrder);
  assert.equal(await evaluate('document.querySelector("#d-name").textContent'),selectedBeforeOrder,'moving a card must not select it');
  async function reorderByHold(from, to, touch) {
    const [source, target] = await evaluate(`(() => {
      const cards = Array.from(document.querySelectorAll('#grid>.dev'));
      cards[${from}].scrollIntoView({block:'nearest'});
      const point = (card, offset) => {
        const rect = card.getBoundingClientRect();
        return {x: rect.left + rect.width * offset, y: rect.top + rect.height * offset};
      };
      return [point(cards[${from}], .5), point(cards[${to}], ${from > to ? .25 : .75})];
    })()`);
    if (touch) await rpc('Input.dispatchTouchEvent',{type:'touchStart',touchPoints:[source]});
    else await rpc('Input.dispatchMouseEvent',{type:'mousePressed',...source,button:'left',buttons:1,clickCount:1});
    for(let i=0;i<30 && !await evaluate('!!document.querySelector("#grid.reordering")');i++)await delay(50);
    assert.ok(await evaluate('!!document.querySelector("#grid.reordering")'), 'holding a card activates reordering');
    if (touch) {
      await rpc('Input.dispatchTouchEvent',{type:'touchMove',touchPoints:[target]});
      await rpc('Input.dispatchTouchEvent',{type:'touchEnd',touchPoints:[]});
    } else {
      await rpc('Input.dispatchMouseEvent',{type:'mouseMoved',...target,button:'left',buttons:1});
      await rpc('Input.dispatchMouseEvent',{type:'mouseReleased',...target,button:'left',clickCount:1});
    }
    return directoryOrder();
  }
  const dragOrder = await reorderByHold(2,0,false);
  assert.deepEqual(dragOrder,[movedOrder[2],movedOrder[0],movedOrder[1],...movedOrder.slice(3)]);
  const reorderedFixture=fixtures.find(item=>item.key===dragOrder[0]), previousAlive=reorderedFixture.alive;
  reorderedFixture.alive=!previousAlive;
  for(let n=0;n<40 && await evaluate('document.querySelector("#grid>.dev").classList.contains("offline")') !== previousAlive;n++)await delay(100);
  assert.equal(await evaluate('document.querySelector("#grid>.dev").classList.contains("offline")'),previousAlive);
  assert.deepEqual(await directoryOrder(),dragOrder,'online state changes must preserve chosen positions');
  reorderedFixture.alive=previousAlive;
  await rpc('Page.reload',{ignoreCache:true});
  for(let n=0;n<50 && !await evaluate('document.querySelectorAll("#grid>.dev").length === 5');n++)await delay(100);
  assert.deepEqual(await directoryOrder(),dragOrder,'a new page must restore personal device positions');
  await evaluate('DeckLabI18n.setLocale("zh-CN")');
  const deviceOrderShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-device-order.png'),Buffer.from(deviceOrderShot.data,'base64'));
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await delay(100);
  await evaluate('document.querySelector("#b-home").click()');
  await rpc('Emulation.setTouchEmulationEnabled',{enabled:true,maxTouchPoints:2});
  assert.ok(await evaluate('document.documentElement.scrollWidth <= innerWidth + 1'), 'compact cards must fit the mobile viewport');
  assert.deepEqual(await reorderByHold(0,1,true),[dragOrder[1],dragOrder[0],...dragOrder.slice(2)]);
  await rpc('Emulation.setTouchEmulationEnabled',{enabled:false});
  const deviceMobileShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-device-order-mobile.png'),Buffer.from(deviceMobileShot.data,'base64'));
  // USB recovery targets do not require a UART or a previously registered serial.
  // Detection/probing is data-only in this fixture; no hardware tool is executed.
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  flashRecords.splice(0);
  await evaluate('document.querySelector("#b-flash-discover").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-device")?.options.length === 3');n++)await delay(50);
  assert.equal(flashTargetReads.length,0,'multiple USB targets must not choose the first device');
  assert.ok(await evaluate('document.querySelector("#fl-status").textContent.includes("多个下载设备")'));
  await evaluate('document.querySelector("#fl-device").value="fixture-usb-3";document.querySelector("#fl-device").dispatchEvent(new Event("change"))');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-artifact")?.options.length === 2');n++)await delay(50);
  assert.equal(flashTargetReads.length,1);
  assert.equal(flashTargetReads[0].target_id,'fixture-usb-3');
  assert.equal(flashTargetReads[0].target_generation,'fixture-generation-3');
  assert.equal(Object.hasOwn(flashTargetReads[0],'serial'),false,'USB-only target must not invent a serial');
  assert.equal(flashSubmissions.length,1,'automatic detection and probing must not flash storage');
  assert.equal(await evaluate('document.querySelectorAll("#fl-tuning,#fl-connection-details").length'),0);
  assert.equal(flashCalibrations.length,0);
  await evaluate('document.querySelector("#fl-artifact").value="aaaaaaaaaaaaaaaaaaaaaaaa";document.querySelector("#fl-artifact").dispatchEvent(new Event("change"))');
  for(let n=0;n<40 && await evaluate('document.querySelector("#fl-plan").disabled');n++)await delay(50);
  await evaluate('document.querySelector("#fl-plan").click()');
  for(let n=0;n<40 && await evaluate('document.querySelector("#fl-start").disabled');n++)await delay(50);
  assert.equal(flashPlans[flashPlans.length-1].target_id,'fixture-usb-3');
  assert.equal(flashPlans[flashPlans.length-1].target_generation,'fixture-generation-3');
  assert.equal(Object.hasOwn(flashPlans[flashPlans.length-1],'key'),false);
  await evaluate(`(() => {const banner=document.createElement('p');banner.textContent='浏览器模拟夹具：自动发现 USB，无真实硬件';banner.style.cssText='color:#713f12;font-weight:bold';document.querySelector('#flash-dialog').prepend(banner);})()`);
  const flashDiscoveryShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-discovery.png'),Buffer.from(flashDiscoveryShot.data,'base64'));
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await delay(100);
  assert.ok(await evaluate('(()=>{const d=document.querySelector("#flash-dialog"),r=d.getBoundingClientRect();return r.left>=0&&r.right<=innerWidth&&d.scrollWidth<=d.clientWidth+1;})()'), 'USB target chooser must fit mobile viewport');
  const flashDiscoveryMobileShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-discovery-mobile.png'),Buffer.from(flashDiscoveryMobileShot.data,'base64'));
  // A detected BootROM can prepare from a selected package. The preview has no
  // storage writes, and actual partition selection stays in the same task.
  await evaluate('document.querySelector("#fl-close").click()');
  flashUsbTargets[1].mode='bootrom'; flashUsbTargets[1].target_generation='fixture-brom-generation';
  await evaluate('document.querySelector("#b-flash-discover").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-device")?.options.length === 3');n++)await delay(50);
  await evaluate('document.querySelector("#fl-device").value="fixture-usb-3";document.querySelector("#fl-device").dispatchEvent(new Event("change"))');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-status").textContent.includes("BootROM")');n++)await delay(50);
  assert.equal(await evaluate('document.querySelector("#fl-mode").disabled'),true);
  assert.match(await evaluate('document.querySelector("#fl-status").textContent'), /BootROM/);
  await evaluate('document.querySelector("#fl-artifact").value="aaaaaaaaaaaaaaaaaaaaaaaa";document.querySelector("#fl-artifact").dispatchEvent(new Event("change"))');
  for(let n=0;n<40 && await evaluate('document.querySelector("#fl-plan").disabled');n++)await delay(50);
  await evaluate('document.querySelector("#fl-plan").click()');
  for(let n=0;n<40 && await evaluate('document.querySelector("#fl-start").disabled');n++)await delay(50);
  assert.equal(flashPlans[flashPlans.length-1].mode,'partitions');
  assert.deepEqual(flashPlans[flashPlans.length-1].selections,[]);
  assert.ok(await evaluate('document.querySelector("#fl-preview").textContent.includes("不写入存储")'));
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  await delay(100);
  await evaluate('document.querySelector("#fl-preview").scrollIntoView({block:"center"})');
  const flashBootromShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-bootrom-preparation.png'),Buffer.from(flashBootromShot.data,'base64'));
  await evaluate('document.querySelector("#fl-start").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-task-id").textContent.includes("awaiting-selection")');n++)await delay(50);
  assert.equal(flashSubmissions.length,2,'one original flash task and one explicit preparation task');
  assert.equal(flashSubmissions[1].target_generation,'fixture-brom-generation');
  assert.equal(await evaluate('document.querySelector("#fl-partitions").children.length'),2);
  assert.equal(await evaluate('document.querySelector("#fl-select").hidden'),false);
  assert.equal(flashRecords[0].flash.write_result,'not-started');
  const readsBeforeTaskRefresh=flashTargetReads.length;
  flashUsbTargets[1].mode='loader'; flashUsbTargets[1].target_generation='fixture-new-loader-generation';
  await evaluate('document.querySelector("#fl-close").click();document.querySelector("#b-flash-discover").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-device")?.options.length === 3');n++)await delay(50);
  await evaluate('document.querySelector("#fl-device").value="fixture-usb-3";document.querySelector("#fl-device").dispatchEvent(new Event("change"))');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-task-id").textContent.includes("awaiting-selection")');n++)await delay(50);
  assert.equal(flashTargetReads.length,readsBeforeTaskRefresh,'a refreshed active task must not probe its owned endpoint');
  await chooseFlashPartition('#fl-select');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-select").textContent.includes("确认分区并继续")');n++)await delay(50);
  assert.equal(flashSubmissions.length,2,'refresh must recover the original preparation rather than start again');
  assert.ok(await evaluate('document.querySelector("#fl-preview table").textContent.includes("rootfs")'));
  assert.ok(await evaluate('!document.querySelector("#fl-review").hidden'));
  // NOR scope confirmation is a separate human step after loader preparation.
  await evaluate('document.querySelector("#fl-close").click()');
  flashRecords.splice(0); flashUsbTargets[1].mode='bootrom';flashUsbTargets[1].nor=true;
  flashUsbTargets[1].target_generation='fixture-nor-brom';
  // A separate fixture scenario replaces the backend tasks. Drop the old in-page observer too.
  await rpc('Page.reload',{ignoreCache:true});
  for(let n=0;n<50 && !await evaluate('document.querySelectorAll("#grid>.dev").length===5');n++)await delay(100);

  await evaluate('document.querySelector("#b-flash-discover").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-device")?.options.length===3');n++)await delay(50);
  await evaluate('document.querySelector("#fl-device").value="fixture-usb-3";document.querySelector("#fl-device").dispatchEvent(new Event("change"))');
  for(let n=0;n<40 && await evaluate('document.querySelector("#fl-mode").disabled');n++)await delay(50);
  await evaluate('document.querySelector("#fl-mode").value="full";document.querySelector("#fl-mode").dispatchEvent(new Event("change"));document.querySelector("#fl-artifact").value="aaaaaaaaaaaaaaaaaaaaaaaa";document.querySelector("#fl-artifact").dispatchEvent(new Event("change"));document.querySelector("#fl-plan").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-select").textContent.includes("确认固件范围")');n++)await delay(50);
  assert.equal(flashSubmissions.at(-1).prepare_for_review,true);
  assert.equal(await evaluate('document.querySelector("#flash-dialog").dataset.stage'), 'review');
  assert.ok(await evaluate('document.querySelector("#fl-preview").textContent.includes("擦除风险范围")'));
  assert.ok(await evaluate('!document.querySelector("#fl-select").disabled && document.querySelector("#fl-select").textContent.includes("确认固件范围")'));
  assert.equal(flashRecords[0].flash.write_result,'not-started','a scope preview cannot begin storage writes');
  await evaluate('document.querySelector("#fl-preview").scrollIntoView({block:"center"})');
  const norShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-nor-confirmation-fixture.png'),Buffer.from(norShot.data,'base64'));
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await delay(100);
  assert.ok(await evaluate('(()=>{const d=document.querySelector("#flash-dialog"),r=d.getBoundingClientRect();return r.left>=0&&r.right<=innerWidth&&d.scrollWidth<=d.clientWidth+1;})()'),'NOR review must fit mobile viewport');
  const norMobileShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-nor-confirmation-mobile-fixture.png'),Buffer.from(norMobileShot.data,'base64'));
  const norSubmissions=flashSubmissions.length;
  await evaluate('document.querySelector("#fl-select").click()');
  for(let n=0;n<40 && flashRecords[0].flash.write_result!=='writing';n++)await delay(50);
  assert.equal(flashRecords[0].flash.write_result,'writing');
  assert.equal(flashSubmissions.length,norSubmissions,'final confirmation continues the same task');
  // Deletion touches this fixture's in-memory artifact list only.
  await evaluate('document.querySelector("#fl-close").click()');flashRecords.splice(0);
  // The fast-source fixture supplies the legacy executor and its own USB attachment.
  // A separate fixture scenario replaces the backend tasks. Drop the old in-page observer too.
  await rpc('Page.reload',{ignoreCache:true});
  for(let n=0;n<50 && !await evaluate('document.querySelectorAll("#grid>.dev").length===5');n++)await delay(100);

  await evaluate('document.querySelector("#b-flash-discover").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-device")?.options.length===3');n++)await delay(50);
  await evaluate('document.querySelector("#fl-device").value="fixture-usb-3";document.querySelector("#fl-device").dispatchEvent(new Event("change"))');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-artifact")?.options.length===2');n++)await delay(50);
  await evaluate('document.querySelector("#fl-artifact").value="aaaaaaaaaaaaaaaaaaaaaaaa";document.querySelector("#fl-artifact").dispatchEvent(new Event("change"));document.querySelector("#fl-image-tools").open=true;document.querySelector("#fl-delete").click()');
  assert.equal(await evaluate('document.querySelector("#fl-delete-field").hidden'),false);
  assert.ok(await evaluate('document.querySelector("#fl-delete-name").textContent.includes("模拟镜像")'));
  assert.ok(await evaluate('document.querySelector("#fl-delete-name").textContent.includes("SHA-256")'));
  assert.equal(flashDeletePosts.length,0);
  await evaluate('document.querySelector("#fl-delete-field").scrollIntoView({block:"center"})');
  const deleteMobileShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-image-delete-mobile-fixture.png'),Buffer.from(deleteMobileShot.data,'base64'));
  assert.ok(await evaluate('(()=>{const d=document.querySelector("#flash-dialog"),r=d.getBoundingClientRect();return r.left>=0&&r.right<=innerWidth&&d.scrollWidth<=d.clientWidth+1;})()'),'image delete confirmation must fit mobile');
  await evaluate('document.querySelector("#fl-delete-cancel").click()');
  assert.equal(flashDeletePosts.length,0,'cancel never removes an image');
  await rpc('Emulation.setDeviceMetricsOverride',{width:1440,height:1000,deviceScaleFactor:1,mobile:false});
  await evaluate('document.querySelector("#fl-image-tools").open=true;document.querySelector("#fl-delete").click();document.querySelector("#fl-delete-field").scrollIntoView({block:"center"})');
  const deleteShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-flash-image-delete-fixture.png'),Buffer.from(deleteShot.data,'base64'));
  await evaluate('document.querySelector("#fl-delete-confirm").click()');
  for(let n=0;n<40 && !await evaluate('document.querySelector("#fl-status").textContent.includes("镜像已删除")');n++)await delay(50);
  assert.equal(flashDeletePosts.length,1);assert.equal(flashDeletePosts[0].id,flashArtifact.id);
  assert.equal(await evaluate('document.querySelector("#fl-artifact").options.length'),1);
  assert.equal(await evaluate('document.querySelector("#fl-delete").disabled'),true);
  assert.equal(await evaluate('document.querySelector("#fl-plan").disabled'),true);
  assert.deepEqual(errors,[]);
  await evaluate('document.querySelector("#fl-close").click();document.querySelector(\'[data-key="milkv2"]\').click()');
  for(let n=0;n<40 && !await evaluate('!document.querySelector("#b-board-control").hidden');n++)await delay(50);
  await evaluate('document.querySelector("#b-board-control").click()');
  assert.equal(await evaluate('document.querySelector("#board-control-dialog").open'),true);
  assert.equal(hardwarePosts.length,0,'opening board controls never submits an action');
  assert.equal(await evaluate('document.querySelector("#board-control-reset use").getAttribute("href")'),'/static/icons.svg#i-refresh');
  assert.equal(await evaluate('document.querySelector("#board-control-reset span").textContent'),'复位板子');
  assert.equal(await evaluate('document.querySelector("#board-control-enter-download use").getAttribute("href")'),'/static/icons.svg#i-device-usb');
  assert.equal(await evaluate('document.querySelector("#board-control-enter-download").hidden'),false);
  assert.equal(await evaluate('document.querySelector("#board-control-enter-download span").textContent'),'进入下载模式');
  assert.ok(await evaluate(`['reset','enter-download'].every(action=>{
    const button=document.querySelector('#board-control-'+action);
    const icon=button.querySelector('.icon').getBoundingClientRect();
    return icon.width>=28 && icon.height>=28 && button.querySelector('span').getBoundingClientRect().top>icon.bottom;
  })`));
  assert.equal(await evaluate('document.querySelector("#board-control-target").textContent'),'0061020304050607');
  await evaluate('document.querySelector("#board-control-title").textContent="板卡控制 · 模拟界面验收"');
  const controlShot=await rpc('Page.captureScreenshot',{format:'png'});
  fs.writeFileSync(path.join(out,'ui-board-control-fixture.png'),Buffer.from(controlShot.data,'base64'));
  await evaluate('document.querySelector("#board-control-reset").click();document.querySelector("#board-control-reset").click()');
  for(let n=0;n<40 && !await evaluate('!document.querySelector("#board-control-dialog").open');n++)await delay(50);
  assert.equal(hardwarePosts.length,1);assert.equal(hardwarePosts[0].serial,'0061020304050607');
  await rpc('Emulation.setDeviceMetricsOverride',{width:390,height:844,deviceScaleFactor:1,mobile:true});
  await evaluate('document.querySelector("#b-board-control").click()');
  assert.ok(await evaluate('(()=>{const d=document.querySelector("#board-control-dialog"),r=d.getBoundingClientRect();return d.open&&r.left>=0&&r.right<=innerWidth&&d.scrollWidth<=d.clientWidth+1;})()'));
  await evaluate('document.getElementById("board-control-close").click()');
  await runIdentityAssociation();
  assert.deepEqual(errors,[]);
  console.log('Browser smoke passed: real xterm, desktop/mobile layout, identity association, unidentified probe settings, MCP sharing, server-remembered SSH credentials and offline-board flash preview/task recovery (isolated simulated fixtures).');
})().catch(error=>{console.error(error);process.exitCode=1;}).finally(async()=>{
  if(ws)ws.close(); await stopBrowser(chrome);server.close();
  await fs.promises.rm(profile,{recursive:true,force:true,maxRetries:10,retryDelay:100});
});
