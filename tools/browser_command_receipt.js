'use strict';
const assert = require('node:assert/strict');

module.exports = async function commandReceipt({evaluate, rpc, until, boardKey, serial}) {
  await rpc('Page.addScriptToEvaluateOnNewDocument', {source: `(() => {
    const fetch = window.fetch.bind(window);
    const fixture = window.commandReceiptFixture = {serialReads:[], recoveries:[], watchRequests:[], silent:true};
    const adb = {id:'adb-receipt-fixture',kind:'adb-command',state:'running',result:{adb_receipt:{
      command:'id',state:'running',serial_window:{connection_id:'old-capture',start_off:100},
    }}};
    const completed = {...adb,state:'completed',result:{adb_receipt:{
      command:'id',state:'exited',exit_code:0,stdout:'uid=0',serial_window:{connection_id:'new-capture',start_off:200},
    }}};
    const ssh = {id:'ssh-receipt-fixture',kind:'ssh-command',state:'interrupted',updated:1234,result:{
      cleanup_confirmed:false,ssh_receipt:{command:'uptime',state:'running',stdout:'output',
        stdout_truncated_bytes:5,stderr:'fixture error',ssh_exit_code:255}}};
    const uart = {id:'serial-receipt-fixture',kind:'serial-command',state:'completed',result:{serial_receipt:{
      command:'uname',state:'exited',exit_code:0,stdout:'Linux',stderr:'should stay hidden',
    }}};
    const timedOut = {...uart,id:'silent-command',state:'failed',outcome:'unknown',
      progress:{phase:'waiting-probe-response'},result:{serial_receipt:{state:'unconfirmed',wait_rx_bytes:0}}};
    const protectedCommand = {...uart,id:'masked-receipt-fixture',result:{serial_receipt:{
      state:'exited',exit_code:7,command_redacted:true,output_redacted:true,
      command:'withheld command',stdout:'withheld echo',stderr:'withheld details',stdout_artifact_id:'withheld-log',
      serial_window:{connection_id:'masked',start_off:300},
    }}};
    window.prompt = () => '  confirmed original process stopped  ';
    window.fetch = (input, options) => {
      const url = new URL(input instanceof Request ? input.url : input, location.href);
      if (url.pathname === '/api/devices')
        return fetch(input,options).then(async response => {
          const data = await response.json();
          const row = data.devices.find(d => d.key === ${JSON.stringify(boardKey)});
          if (row && sessionStorage.getItem('test-port-receipt')) {
            Object.assign(row,{management_mode:'port',serial:'',needs_provisioning:false,port_alias:'DUT-A'});
          } else if (row && fixture.silent) {
            row.serial_health = {status:'ok',last_success:100,no_rx_since:120};
          }
          return Response.json(data);
        });
      if (sessionStorage.getItem('test-port-receipt') && url.pathname === '/api/tasks' && url.searchParams.get('limit') === '11') {
        const connection = url.searchParams.get('connection_id');
        const tasks = [connection,'stale'].map((id,i)=>({
          id:'port-case-' + i, kind:'serial-command',state:'completed',targets:[{serial:'',connection_id:id}],
          result:{serial_receipt:{state:'exited',command:'Shell case',exit_code:0,local_case:{
            id:'fixture',name:'接口检查',revision:2,steps:[{command:'echo ready',expected:'ready',
              expected_matched:true,stdout:i ? 'wrong port' : 'ready',exit_code:0}]}}}}));
        return Promise.resolve(Response.json({tasks}));
      }
      if (url.pathname === '/api/access') return fetch(input, options).then(async response =>
        Response.json({...await response.json(),board_recovery_authorized:true}));
      if (url.pathname === '/api/tasks' && url.searchParams.get('limit') === '11')
        return Promise.resolve(Response.json({tasks:[adb,ssh,uart,protectedCommand,timedOut]}));
      if (url.pathname === '/api/task' && url.searchParams.get('id') === adb.id) {
        fixture.watchRequests.push(Object.fromEntries(url.searchParams));
        return new Promise(resolve => {
          fixture.completeAdb = () => resolve(Response.json({task:completed}));
        });
      }
      if (url.pathname === '/api/session' && url.searchParams.get('sid') === 'serial' &&
          url.searchParams.get('window') === 'page' && url.searchParams.get('wait') === '0' &&
          ['old-capture','new-capture'].includes(url.searchParams.get('connection_id'))) {
        const params = Object.fromEntries(url.searchParams);
        fixture.serialReads.push(params);
        if (params.connection_id === 'old-capture') return new Promise(resolve => {
          fixture.finishOldSerial = () => resolve(Response.json({data_b64:btoa('old log'),off:107,alive:true,more:false}));
        });
        const first = params.off === '200';
        return Promise.resolve(Response.json({data_b64:btoa(first ? '\\xe4\\xb8' : '\\xb2B'),
          off:first ? 202 : 204,alive:first,more:first}));
      }
      if (url.pathname === '/api/task-recovery') {
        fixture.recoveries.push(JSON.parse(options.body));
        return new Promise(resolve => {
          fixture.finishRecovery = () => resolve(Response.json({task:{...ssh,
            result:{...ssh.result,recovery_confirmation:{confirmed_stopped:true, previous_updated:ssh.updated,
              reason:'confirmed original process stopped'}}}}));
        });
      }
      return fetch(input, options);
    };
  })()`});
  await rpc('Page.reload');
  const board = '[data-key="' + boardKey + '"]';
  await until(() => evaluate('Boolean(document.querySelector(' + JSON.stringify(board) + '))'), 'station devices');
  await evaluate(`window.commandNode = id => document.getElementById('adb-command-' + id);
    window.commandButton = title => Array.from(document.querySelectorAll('#d-tasks button')).find(button=>button.textContent===title);
    document.querySelector(${JSON.stringify(board)}).click(); document.getElementById('b-tasks').click();`);
  await until(() => evaluate(`Boolean(commandButton('ADB 回执') && commandButton('SSH 回执') && commandButton('串口回执'))`),
    'command tasks accessible in history');
  assert.ok(await evaluate(`document.querySelector('#d-serial-warning')?.textContent.includes('串口无回传') &&
    document.querySelector(${JSON.stringify(board)}).textContent.includes('采集器在线')`));
  await evaluate('commandReceiptFixture.silent=false');
  await until(() => evaluate("!document.querySelector('#d-serial-warning')"), 'new bytes clear only the live warning');
  await evaluate(`commandButton('ADB 回执').click(); window.savedOriginal = commandNode('original');
    commandNode('original').querySelector('summary').click(); commandNode('read-serial').click();`);
  await until(() => evaluate(`commandNode('status').textContent.includes('等待 ADB 回执') &&
    commandNode('read-serial').disabled && commandReceiptFixture.serialReads.length === 1 &&
    commandReceiptFixture.watchRequests.length === 1`), 'live receipt and original serial window');
  await evaluate(`commandReceiptFixture.completeAdb()`);
  await until(() => evaluate(`commandNode('status').textContent.includes('板端退出码 0') &&
     commandNode('stdout').textContent === 'uid=0'`), 'updated receipt changes serial scope');
  assert.equal(await evaluate(`commandNode('serial').hidden`), true, 'old serial pane should be hidden after changing capture');
  await evaluate(`commandReceiptFixture.finishOldSerial()`);
  assert.deepEqual(await evaluate(`[savedOriginal === commandNode('original'), savedOriginal.open,
    commandNode('serial').hidden,commandNode('serial-output').textContent]`), [true,false,true,'']);
  await evaluate(`commandNode('read-serial').click()`);
  await until(() => evaluate(`commandNode('read-serial').textContent === '继续读取串口'`), 'first bytes of new serial page');
  assert.equal(await evaluate(`commandNode('serial-output').textContent`),'');
  await evaluate(`commandNode('read-serial').click()`);
  await until(() => evaluate(`commandNode('serial-output').textContent === '串B' &&
    commandNode('serial-status').textContent.includes('串口已断开')`), 'continuous decoder and disconnect receipt');
  assert.deepEqual(await evaluate(`commandReceiptFixture.serialReads.map(({key,serial,connection_id,off}) =>
    [key,serial,connection_id,off])`), [['old-capture','100'],['new-capture','200'],['new-capture','202']]
    .map(([capture,off]) => [boardKey,serial,capture,off]));

  await evaluate(`commandNode('dialog').querySelector('form[method="dialog"] button').click(); commandButton('SSH 回执').click();`);
  await until(() => evaluate(`commandNode('title').textContent.includes('SSH') && !commandNode('recover').hidden`), 'recoverable SSH receipt');
  assert.ok(await evaluate(`commandNode('recover').textContent === '确认命令已停止' &&
    commandNode('status').textContent.includes('客户端退出码 255') &&
    commandNode('stdout').textContent.includes('省略 5 字节') && commandNode('stderr').textContent === 'fixture error'`));
  await evaluate(`commandNode('recover').click(); commandNode('recover').click();`);
  assert.ok(await evaluate(`commandNode('recover').disabled`));
  assert.deepEqual(await evaluate(`commandReceiptFixture.recoveries.map(({id,expected_updated,process_stopped_confirmed,reason}) =>
    ({id,expected_updated,process_stopped_confirmed,reason}))`), [{id:'ssh-receipt-fixture',expected_updated:1234,
    process_stopped_confirmed:true,reason:'confirmed original process stopped'}]);
  await evaluate(`commandReceiptFixture.finishRecovery()`);
  await until(() => evaluate(`commandNode('recover').hidden`), 'original task recovered without rewriting receipt');

  await evaluate(`commandNode('dialog').querySelector('form[method="dialog"] button').click(); commandButton('串口回执').click();`);
  assert.ok(await evaluate(`commandNode('title').textContent.includes('串口') &&
    commandNode('output-title').textContent === '串口输出' && commandNode('error-output').hidden &&
    commandNode('stdout').textContent === 'Linux' && commandNode('read-serial').disabled`));
  await evaluate(`commandNode('dialog').querySelector('form[method="dialog"] button').click();
    Array.from(document.querySelectorAll('#d-tasks button')).filter(b=>b.textContent==='串口回执')[1].click();`);
  assert.ok(await evaluate(`commandNode('status').textContent.includes('板端退出码 7') &&
    commandNode('text').textContent.includes('已隐藏') && commandNode('stdout').textContent.includes('已隐藏') &&
    !commandNode('dialog').textContent.includes('withheld') && !commandNode('dialog').querySelector('a[download]') &&
    commandNode('read-serial').disabled`));
  await evaluate(`commandNode('dialog').querySelector('form[method="dialog"] button').click();
    Array.from(document.querySelectorAll('#d-tasks button')).filter(b=>b.textContent==='串口回执')[2].click();`);
  assert.ok(await evaluate(`commandNode('status').textContent.includes('超时前收到 0 字节') &&
    commandNode('status').textContent.includes('板端执行结果未知') && !commandNode('status').textContent.includes('板端退出码')`));
  await evaluate(`commandNode('open-logs').click()`);
  assert.ok(await evaluate(`!commandNode('dialog').open`));
  await evaluate("sessionStorage.setItem('test-port-receipt','1')");
  await rpc('Page.reload');
  await until(() => evaluate(`!!document.querySelector(${JSON.stringify(board)}) && !!window.commandReceiptFixture`),'port fixture');
  await evaluate(`window.portButtons=()=>Array.from(document.querySelectorAll('#d-tasks button')).filter(b=>b.textContent==='串口回执');
    document.querySelector(${JSON.stringify(board)}).click(); document.getElementById('b-tasks').click();`);
  await until(() => evaluate("portButtons().length===2"),'port task history');
  await evaluate("portButtons()[1].click()");
  assert.equal(await evaluate("document.getElementById('adb-command-dialog').open"),false,'stale port receipt cannot open');
  await evaluate("portButtons()[0].click()");
  await until(() => evaluate("document.getElementById('adb-command-dialog').open && document.querySelector('#adb-command-dialog .serial-case-steps')?.textContent.includes('ready')"),'current port receipt');
  assert.equal(await evaluate("document.getElementById('adb-command-board').textContent.includes('SN ')"),false);
  await evaluate("sessionStorage.removeItem('test-port-receipt')");
  return {all_three_transports:true, live_receipt_preserves_expansion:true, stale_serial_window_ignored:true,
    correctly_scoped_serial_pages:true, split_utf8_decoded:true, recovery_deduplicated:true, original_log_entry:true,
    pinned_serial_case_receipt:true, masked_output_and_command:true, serial_silence_and_late_rx:true};
};
