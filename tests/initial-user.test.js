'use strict';

const assert = require('node:assert/strict');
const path = require('node:path');
const vm = require('node:vm');
const {buildSync} = require('../frontend/node_modules/esbuild');
const {outputFiles} = buildSync({
  stdin:{contents:"export * from './initial-user'; export {readPlan} from './case-plan-model';",
    resolveDir:path.join(__dirname, '../frontend/src/browser-modules/board-tests')},
  bundle:true, format:'iife', globalName:'entry', write:false,
});
const id='a'.repeat(32), other='b'.repeat(32), boot='01234567-89ab-cdef-0123-456789abcdef';
const board={serial:'EXAMPLE-1234',key:'board',connection_id:'here'};
const desktop_connection={boot_id:boot,provider:'rdp',transport:'usb'};
const run={
  run_id:id,board,boot_id:boot,stage:'initial-user',state:'completed',desktop_transport:'usb',desktop_connection,
  desktop_cleanup_confirmed:true,lease_released:true,lease:{id:'reserved',generation:1},
  released_lease:{id:'reserved',generation:1,serial:board.serial},
  initial_user:{state:'created',boot_id:boot,submission_started:true,account_confirmed:true,
    account_revision_confirmed:true,administrator_confirmed:true,wizard_closed:true,session_state:'empty',login_ready:true},
};
const report=['GUI-01','GUI-02','GUI-03','GUI-17'].map(setup_profile=>({
  kind:'visual',state:'completed',stage:'team-setup',setup_profile,desktop_transport:'usb',
  desktop_connection,desktop_cleanup_confirmed:true,lease_released:true,
}));
const row={board,request_id:'request',task:{kind:'case-plan',id:'task',request_id:'request',targets:[board],
  board_targets:[board.serial],state:'completed',outcome:'verified',result:{report}}};
const account={can_start_login:true,can_start_initial_user:true,password_saved:true,initial_setup_boot_id:boot,
  initial_setup_run_id:'',revision:'3'.repeat(64),username:'demo'};

function tab(storage=new Map()) {
  const window={crypto:{randomUUID:()=>id}, preact:{h:(tag,props,...children)=>({tag,props,children:children.flat()})},
    clearTimeout(){},setTimeout(){return 1;},sessionStorage:{
      setItem:(k,v)=>storage.set(k,v),getItem:k=>storage.get(k),removeItem:k=>storage.delete(k),
    }};
  return vm.runInNewContext(outputFiles[0].text+';entry',{window,document:{hidden:false},URLSearchParams});
}
function button(n,label) {
  if (!n?.children) return;
  return n.tag==='button' && n.children.includes(label) ? n.props : n.children.map(child=>button(child,label)).find(Boolean);
}
const {setupBoot,confirmedInitial,confirmedOrigin,readPlan}=tab();
assert.equal(setupBoot(row),boot);
for (const mutate of [
  r=>r.task.result.report.pop(),r=>r.task.result.report.reverse(),r=>r.task.request_id='different',
  r=>r.task.result.report[3].desktop_connection={...desktop_connection,boot_id:'different'},
  r=>r.task.outcome='unknown',r=>r.task.result.report[1].lease_released=false,r=>r.board={...board,connection_id:'new'},
]) {
  const bad=structuredClone(row);mutate(bad);
  assert.equal(setupBoot(bad),undefined);
}
assert.equal(confirmedInitial(run,board,id,boot),true);
for (const key of ['account_confirmed','account_revision_confirmed','administrator_confirmed','submission_started','wizard_closed','login_ready']) {
  assert.ok(!confirmedInitial({...run,initial_user:{...run.initial_user,[key]:false}},board,id,boot),key);
}
for (const diff of [{state:'interrupted'},{run_id:other},{boot_id:'old'},{lease_released:false},{desktop_cleanup_confirmed:false},
  {board:{...board,connection_id:'before'}},{released_lease:{...run.released_lease,generation:2}},
  {initial_user:{...run.initial_user,session_state:'active'}},{desktop_connection:{...desktop_connection,provider:'vnc'}}]) {
  assert.ok(!confirmedInitial({...run,...diff},board,id,boot));
}
const visual={kind:'visual',stage:'team-login',desktop_transport:'usb',initial_user_run_id:id};
const shell={kind:'shell'}, plan={name:'复用首用户',steps:[shell,visual,visual,shell]};
assert.ok(confirmedOrigin(readPlan(plan),plan,true));
assert.ok(!confirmedOrigin(plan,plan,false));
assert.ok(!confirmedOrigin(plan,{steps:[shell,visual,{},shell]},true));
for (const steps of [[visual,{...visual,initial_user_run_id:other}],[{...visual,stage:'team-setup'}],
  [visual,{kind:'flash'}],[visual,shell,visual],[{...visual,initial_user_run_id:id.toUpperCase()}],
  [{...visual,username:'demo'}],[{...visual,desktop_transport:'default'}]]) {
  assert.throws(()=>readPlan({...plan,steps}));
}

async function initialUserHistory() {
  const storage=new Map();
  let posts=0,reads=0,prior='',result,principal=account;
  const request=async (url,body)=>{
    if (url==='/api/visual-case-catalog') return {revision:'2'.repeat(64),initial_user_supported:true};
    if (url==='/api/visual-case-run') {
      posts++;
      assert.equal(body.run_id,id);
      assert.equal(body.boot_id,boot);
      assert.equal(body.login_account_revision,account.revision);
      assert.ok(!('username' in body) && !('password' in body));
      prior=id;
      throw new Error('lost reply');
    }
    if (url==='/api/visual-case-run?run_id='+id) {
      reads++;
      if (!result) throw new Error('not yet found');
      return result;
    }
    if (!url.startsWith('/api/visual-login-account?')) throw new Error('unexpected call');
    const params=new URLSearchParams(url.split('?')[1]);
    if (params.get('initial_setup_boot_id')===boot) return {...principal,initial_setup_run_id:prior};
    if (params.get('initial_user_run_id')===id) return {...principal,initial_user_run_id:id,initial_user_boot_id:boot};
    throw new Error('missing binding');
  };
  const open=()=>tab(storage).createInitialUser(request,()=>{},()=>true);
  const first=open();
  await first.load(row);
  const label='在本板创建首个用户';
  const stale=button(first.card(row),label);
  assert.ok(stale && !button(first.card(row),'确认在本板创建'));
  for (const text of ['demo','管理员','1234']) assert.ok(JSON.stringify(first.card(row)).includes(text));
  first.stop();
  stale.onClick();
  await first.load(row);
  const revoked=button(first.card(row),label);
  principal={...account,can_start_initial_user:false};
  revoked.onClick();
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(posts,0);
  assert.ok(!button(first.card(row),label));
  principal=account;
  await first.load(row);
  const confirm=button(first.card(row),label);
  confirm.onClick();confirm.onClick();
  await new Promise(resolve=>setImmediate(resolve));
  assert.equal(posts,1);
  assert.ok(button(first.card(row),'查询原运行'));
  first.stop();
  const refreshed=open();
  await refreshed.load(row);
  assert.equal(reads,2);
  assert.ok(!button(refreshed.card(row),label));
  refreshed.stop();
  storage.clear();
  result=run;
  const reopened=open();
  await reopened.load(row);
  assert.equal(reads,3);
  assert.ok(!button(reopened.card(row),label));
  assert.equal(await tab(storage).recentUser(request,board),id);
  reopened.stop();
  storage.clear();
  const fromHistory=tab(storage);
  assert.equal(await fromHistory.recentUser(request,board),undefined);
  let live=true;
  assert.ok(!await fromHistory.selectInitial(async (...args)=>{
    const value=await request(...args);
    if (args[0].includes('login-account')) live=false;
    return value;
  },board,id,boot,()=>live));
  assert.equal(storage.size,0);
  assert.ok(!await fromHistory.selectInitial(request,{...board,connection_id:'changed'},id,boot,()=>true));
  principal={...account,can_start_login:false};
  await assert.rejects(fromHistory.selectInitial(request,board,id,boot,()=>true));
  principal=account;
  assert.equal(storage.size,0);
  assert.ok(await fromHistory.selectInitial(request,board,id,boot,()=>true));
  assert.equal(await fromHistory.recentUser(request,board),id);
  assert.equal(await fromHistory.recentUser(request,{...board,connection_id:'next'}),undefined);
  assert.deepEqual([...storage.values()],[id]);
  assert.equal(posts,1);
}
initialUserHistory().catch(e=>{console.error(e);process.exitCode=1;});
