'use strict';

const assert = require('node:assert/strict');

// The packaged demo provides a real local catalogue and no TitanX connection.
// Verify that preflight alone cannot dispatch, then confirm a single simulated run.
module.exports = async function localScripts({evaluate, rpc, until, saveScreenshot, address}) {
  const read = async id => (await (await fetch(address + 'api/board-test-cases')).json()).cases.find(c => c.id === id);
  const snap = name => saveScreenshot?.('local-' + name + '.png');
  const view = async mobile => rpc('Emulation.setDeviceMetricsOverride',
    mobile ? {width:390,height:844,deviceScaleFactor:1,mobile:true} : {width:1440,height:960,deviceScaleFactor:1,mobile:false});
  const fits = async selector => {
    assert.ok(await evaluate(`(() => {
      const el=document.querySelector('${selector}');
      return el.checkVisibility() && el.scrollWidth<=el.clientWidth+1 &&
        el.getBoundingClientRect().right<=window.innerWidth+1;
    })()`),selector);
  };
  await evaluate(`window.caseById=id=>document.getElementById(id);
    window.localCaseField=id=>caseById('board-tests-'+id);
    window.writeCase=(s,v)=>{const el=document.querySelector(s);el.value=v;el.dispatchEvent(new Event('input',{bubbles:true}));};
    window.caseCalls=[];
    const localFetch=window.fetch;
    window.fetch=(url,init)=>{
      // Switching viewport can send a delayed terminal resize during form validation.
      if (init?.method==='POST' && new URL(url,location.href).pathname!=='/api/session-resize') {
        caseCalls.push([String(url),JSON.parse(init.body)]);
      }
      return localFetch(url,init);
    };`);
  await view(false);
  for (const target of ['board','pc']) {
    await evaluate("localCaseField('new-case').click()");
    await fits('#case-start');
    assert.equal(await evaluate("!!caseById('case-start-team')"),false);
    if (target==='board') {
      await snap('chooser');
      await view(true);
      await fits('#case-start');
      await snap('chooser-mobile');
      await view(false);
    }
    await evaluate(`caseById('case-start-${target}').click();writeCase('#board-tests-case-name','读取系统信息 · ${target==='pc'?'上位机':'板端'}');
      document.querySelector('.case-script-fields button').click();
      writeCase('[name=prerequisite]','已进入 Shell');
      writeCase('.case-local-pair [name=step]','读取系统信息');
      writeCase('.case-local-pair [name=result]','输出内核版本号')`);
    const script = await evaluate("caseById('case-local-script').value");
    assert.match(script, /##CASE_RESULT## \{"run_id":/);
    assert.equal(script.includes('# @case.target pc'),target==='pc');
    await fits('#board-tests-case-form');
    await snap(target);
    if (target==='pc') {
      await view(true);
      await fits('#board-tests-case-form');
      await snap('pc-mobile');
      await view(false);
      const before = await evaluate("caseCalls.length");
      await evaluate(`writeCase('#case-local-script','uname -r');localCaseField('save-case').click()`);
      assert.ok(await evaluate(`localCaseField('edit-status').textContent.includes('执行位置')`));
      assert.equal(await evaluate("caseCalls.length"), before);
      await evaluate(`writeCase('#case-local-script',${JSON.stringify(script)})`);
    }
    await evaluate("localCaseField('save-case').click()");
    await until(() => evaluate("localCaseField('definition-view')?.checkVisibility() && localCaseField('case-script')?.textContent.includes('##CASE_RESULT##')"),'saved local '+target);
    const id=await evaluate("localCaseField('case').value");
    const saved=await read(id);
    assert.equal(saved.target,target);
    assert.equal(saved.prerequisite,'已进入 Shell');
    assert.deepEqual(saved.step_pairs,[{command:'读取系统信息',expected:'输出内核版本号'}]);
    assert.equal(saved.script,script);
    assert.equal(saved.revision,1);
    await evaluate("localCaseField('edit-case').click()");
    assert.equal(await evaluate("caseById('case-local-script').value"),script);
    await evaluate("localCaseField('hide-case').click()");
    if (target==='pc') {
      assert.equal(await evaluate("localCaseField('run').textContent"),'本机预检');
      await evaluate("localCaseField('run').click()");
      await until(()=>evaluate("!!document.querySelector('.plan-review article [data-state]:not([data-state=running])')"),'local host preview');
      const review=await evaluate("document.querySelector('.plan-review').innerText");
      assert.match(review,/可提交/);
      assert.match(review,/上位机.*串口/);
      assert.match(review,/SHA-256 [0-9a-f]{64}/);
      assert.equal(await evaluate("document.querySelector('.plan-footer .pri').disabled"),true);
      await snap('preview');
    }
  }
  const writes=await evaluate("caseCalls.filter(c=>/board-test-cases|team-test-cases|case-plans|tasks/.test(c[0]))");
  assert.deepEqual(writes.map(([,fields])=>fields.action || fields.target),['board','pc','preview']);
  await evaluate("document.querySelector('.plan-footer input[type=checkbox]').click();document.querySelector('.plan-footer .pri').click()");
  const req=await evaluate("caseCalls.filter(([,b])=>b.action==='start').map(([,b])=>b.request_id)");
  assert.equal(req.length,1);
  let task;
  await until(async () => {
    task=(await (await fetch(address+'api/task?request_id='+encodeURIComponent(req[0]))).json()).task;
    return task && !['pending','queued','running'].includes(task.state);
  },'local host plan and its command receipt');
  assert.equal(task.state,'completed',JSON.stringify(task.result?.report || task.error));
  assert.equal(task.result.report[0].exit_code,0);
  assert.deepEqual(task.result.report[0].attempts.map(a=>a.channel),['serial']);
  await until(()=>evaluate("document.querySelector('#case-plan-report').innerText.includes('上位机退出码 0')"),'visible local host exit code');
  await snap('receipt');
};
