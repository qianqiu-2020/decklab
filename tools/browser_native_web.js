'use strict';
// The isolated loopback demo has no admin session and disables /setup.
// Keep generated grants in this browser and report only non-sensitive facts.
const assert = require('node:assert/strict');
module.exports = async function nativeWeb({evaluate, until, rpc, errors}) {
  await until(async () => {
    try { return await evaluate('document.querySelectorAll("#grid .dev").length === 3'); }
    catch { return false; }
  }, 'native directory');
  const report = await evaluate(`(async () => {
    const post = (path, body) => fetch('/api/' + path, {
      method: 'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(body)
    });
    const access = await (await fetch('/api/access')).json();
    const setup = await fetch('/setup', {redirect:'manual'});
    const isolatedDemo = access.open_access === true && access.admin_browser_session === false
      && access.board_recovery_authorized === false && setup.status === 409;
    const directory = await (await fetch('/api/devices')).json();
    const first = directory.devices.find(row => row.key === 'demo-k3');
    const grantResponse = await post('agent-share', {scope:'device',serial:first.serial,role:'maintainer'});
    if (!grantResponse.ok) return {stage:'grant',status:grantResponse.status};
    const {token, grant} = await grantResponse.json();
    const rpc = async (method, params, credential = token) => {
      const resp = await fetch('/mcp', {
        method:'POST', credentials:'omit',
        headers:{'Content-Type':'application/json',Accept:'application/json, text/event-stream',
          'MCP-Protocol-Version':'2025-11-25',Authorization:'Bearer '+credential},
        body:JSON.stringify({jsonrpc:'2.0',id:2,method,params})
      });
      const payload = await resp.json();
      return {...payload,status:resp.status};
    };
    try {
      const init = await rpc('initialize',{protocolVersion:'2025-11-25',capabilities:{},clientInfo:{name:'demo',version:'1'}});
      const listen = await rpc('subscriptions/listen',{});
      const list = await rpc('tools/list',{});
      const devices = await rpc('tools/call',{name:'list_devices',arguments:{compact:true}});
      const visible = devices.result?.structuredContent?.devices || [];
      const denied = await rpc('tools/call',{name:'list_control_slots',arguments:{}});
      const tasks = await rpc('tools/call',{name:'list_tasks',arguments:{device:first.key}});
      const call = async (name, args={}) => rpc('tools/call',{name,arguments:{device:first.key,...args}});
      const owner = async () => {
        const reply = await call('get_input_owner');
        return reply.result?.structuredContent?.input_owner;
      };
      const claimed = await call('claim_board',{ttl:60});
      const held = await owner();
      const renewed = await call('renew_board',{ttl:120});
      const request_id = crypto.randomUUID();
      const target = {connection_id:first.connection_id};
      const start = await call('start_task', {...target,kind:'ssh-connect',request_id});
      const taskID = start.result?.structuredContent?.task?.id;
      const original = await call('get_task',{request_id,until:'terminal',wait_seconds:5});
      const receipt = original.result?.structuredContent?.task;
      const sid = receipt?.result?.sid;
      const webTask = taskID ? await (await fetch('/api/task?id='+encodeURIComponent(taskID))).json() : {};
      const terminal = [!!taskID,!!taskID && receipt?.id === taskID && webTask.task?.id === taskID,
        !!sid && receipt?.state === 'completed' && webTask.task?.result?.sid === sid];
      if (sid) {
        const input = await call('execute_terminal_command',{...target,sid,command:'echo demo',timeout:3});
        const result = input.result?.structuredContent;
        const close = await call('close_ssh',{...target,sid});
        terminal.push(result?.outcome === 'observed',result?.exit_code === 0 && result?.stdout?.includes('demo'),
          close.result?.structuredContent?.ok === true);
      }
      const released = await call('release_board');
      const lease = [
        held?.scope === 'board' && held?.serial === first.serial,
        claimed.result?.structuredContent?.input_owner?.id === held?.id && !!held?.id,
        renewed.result?.structuredContent?.input_owner?.id === held?.id && !!held?.id,
        released.result?.structuredContent?.input_owner === null && (await owner()) === null,
        !/execution_lease|"token"/.test(JSON.stringify([claimed,renewed,released]))
      ];
      // Exercise the README's read-only workflow with a separate device grant.
      const observer = await post('agent-share', {scope:'device',serial:first.serial,role:'observer'});
      if (!observer.ok) return {stage:'observer',status:observer.status};
      const reader = await observer.json();
      let history;
      try {
        const read = async (name, args) => (await rpc('tools/call',
          {name,arguments:args}, reader.token)).result?.structuredContent;
        const tools = (await rpc('tools/list',{},reader.token)).result?.tools.map(t=>t.name) || [];
        const device = first.key;
        const [newest, prior] = (await read('list_logs',{device}))?.boots || [];
        const boot = await read('read_boot',{device,boot_id:newest?.id});
        const diff = await read('compare_boots',{baseline_device:device, baseline_boot:prior?.id,
          target_device:device, target_boot:newest?.id});
        history = {
          readOnly:tools.includes('read_boot') && !tools.includes('execute_terminal_command'),
          splitFiles:!!boot?.data?.includes('U-Boot') && boot.data.includes('Linux version 6.18'),
          changed:!!diff?.rows?.some(row=>row.left?.includes('6.17') && row.right?.includes('6.18')),
          clue:!!diff?.clues?.some(clue=>clue.text.includes('mmc0: timeout'))
        };
      } finally {
        if (!(await post('agent-revoke',{id:reader.grant.id})).ok) throw new Error('observer revocation failed');
      }
      const revoked = await post('agent-revoke',{id:grant.id});
      const after = await rpc('tools/list',{});
      return {
        isolatedDemo, initialized:!!init.result?.capabilities?.tools,
        gateway:access.mcp_enabled, listen:listen.error?.code, tools:list.result?.tools?.length||0,
        history, lease, terminal, onlyBoard:visible.length===1 && visible[0].serial===first.serial,
        ownerHidden:!!denied.error, tasks:Array.isArray(tasks.result?.structuredContent?.tasks),
        confirmed:(await revoked.json()).sessions_closed, after:after.status
      };
    } finally {
      const list = await (await fetch('/api/agent-grants')).json();
      if (list.grants.some(item=>item.id===grant.id && !item.revoked)) await post('agent-revoke',{id:grant.id});
    }
  })()`);
  console.log(JSON.stringify({browser:(await rpc('Browser.getVersion')).product,...report}));
  assert.ok(report.tools > 0);
  assert.deepEqual({...report,tools:0},{isolatedDemo:true,initialized:true,gateway:true,listen:-32601,tools:0,
    history:{readOnly:true,splitFiles:true,changed:true,clue:true},
    lease:[true,true,true,true,true],terminal:[true,true,true,true,true,true],onlyBoard:true,ownerHidden:true,tasks:true,confirmed:true,after:401});
  assert.deepEqual(errors, []);
};
