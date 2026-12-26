import {checkedTask,sameBoard,type Plan,type Preview,type Run} from './case-plan-model';
import {requestID,type Target} from './station-runs';
import {taskError} from '../tasks/client';

type Request=<T extends object>(path:string,body?:object,options?:RequestInit)=>Promise<T>;
export interface InitialState {
  state:string; boot_id:string; submission_started:boolean;
  account_confirmed:boolean; administrator_confirmed:boolean; account_revision_confirmed:boolean;
  wizard_closed:boolean; session_state:string; login_ready:boolean;
}
export interface InitialRun {
  run_id:string; board:Target; state:string; stage:string; boot_id:string; initial_user?:InitialState;
  desktop_transport?:string; desktop_connection?:{boot_id?:string;transport?:string;provider?:string};
  desktop_cleanup_confirmed?:boolean; lease_released?:boolean; lease?:{id:string;generation:number};
  released_lease?:{id:string;generation:number;serial:string}; error?:string;
}
interface Account {
  source?: string;
  can_start_initial_user?:boolean; can_start_login?:boolean; password_saved?:boolean; revision?:string;
  initial_setup_boot_id?:string; initial_setup_run_id?:string;
  username?:string; initial_user_run_id?:string; initial_user_boot_id?:string;
}

const validID=(id?:string|null):id is string=>!!id && /^[0-9a-f]{32}$/.test(id);
const bootID=/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;
const setup=['GUI-01','GUI-02','GUI-03','GUI-17'];
export function setupBoot(row:Run) {
  const {task}=row;
  if (!task || !row.request_id || !row.board.serial || !row.board.connection_id || row.error || !checkedTask(row,task) || task.state!=='completed' || task.outcome!=='verified') return;
  const steps=task.result?.report?.filter(item=>item.kind==='visual') || [];
  const boot=steps[0]?.desktop_connection?.boot_id;
  if (steps.length===setup.length && boot && bootID.test(boot) && steps.every((s,i)=>
      s.state==='completed' && s.stage==='team-setup' && (s.setup_profile||s.release_check)===setup[i] &&
      s.desktop_transport==='usb' && s.desktop_connection?.transport==='usb' && s.desktop_connection.provider==='rdp' &&
      s.desktop_connection.boot_id===boot && s.desktop_cleanup_confirmed===true && s.lease_released===true)) return boot;
}
type InitialEvidence=Partial<Omit<InitialRun,'board'>> & {board?:Partial<Target>};
export function confirmedInitial(run:InitialEvidence,board:Target,id:string,boot:string) {
  const state=run.initial_user,conn=run.desktop_connection,lease=run.lease,release=run.released_lease;
  return validID(id) && run.run_id===id && run.stage==='initial-user' && run.state==='completed' && !run.error &&
    run.board?.serial===board.serial && !!board.serial && run.board.key===board.key &&
    !!board.connection_id && run.board.connection_id===board.connection_id && bootID.test(boot) && run.boot_id===boot && state?.boot_id===boot &&
    state.state==='created' && state.account_confirmed===true && state.account_revision_confirmed===true &&
    state.administrator_confirmed===true && state.submission_started===true && state.wizard_closed===true &&
    state.session_state==='empty' && state.login_ready===true && run.desktop_transport==='usb' && conn?.transport==='usb' &&
    conn.boot_id===boot && conn.provider==='rdp' && run.desktop_cleanup_confirmed===true && run.lease_released===true &&
    !!lease?.id && lease.id===release?.id && Number.isSafeInteger(lease.generation) && lease.generation>0 &&
    lease.generation===release.generation && release.serial===board.serial;
}
export function initialText(state?:InitialState, running=false) {
  if (running) return state?.submission_started ? '正在核对账号和向导退出状态。请勿重复提交。' : '正在核对设备和首次设置向导…';
  if (state?.account_confirmed) {
    if (!state.administrator_confirmed) return '用户已创建，管理员身份未确认。请核对原账号。';
    if (!state.wizard_closed) return '用户已创建，向导尚未确认退出。请核对原桌面。';
    if (state.session_state!=='empty') return '用户已创建，可能仍在登录。请先核对并正常注销。';
    return '用户已创建，请核对原运行的账号、连接和归还结果。';
  }
  return state?.submission_started ? '可能已经保存用户，请按原运行核对，勿再次提交。' : '尚未确认建号。请核对本次运行和向导状态。';
}

function accountPath(board:Target,id?:string) {
  const {key,serial,connection_id}=board;
  return '/api/visual-login-account?'+new URLSearchParams({key,serial,connection_id,...(id && {initial_user_run_id:id})});
}
const storedKey=(b:Target,boot='')=>'decklab-first-user:'+JSON.stringify([b.serial,b.connection_id,boot]);
function readID(b:Target,boot='') {
  try {
    const id=window.sessionStorage.getItem(storedKey(b,boot));
    if (validID(id)) return id;
  } catch { /* No saved reference in this tab. */ }
}
function remember(b:Target,id:string,boot='') {
  try {
    window.sessionStorage.setItem(storedKey(b,boot),id);
    return readID(b,boot)===id;
  } catch {return false;}
}
async function verifyOrigin(request:Request,board:Target,id:string,boot?:string) {
  const info=await request<Account>(accountPath(board,id));
  if (info.can_start_login!==true || info.initial_user_run_id!==id || !bootID.test(info.initial_user_boot_id||'') ||
      boot && boot!==info.initial_user_boot_id) throw new Error('请重新核对本板首用户的原运行和专用账号。');
  return id;
}
export async function recentUser(request:Request,board:Target) {
  const id=readID(board);
  if (id) return verifyOrigin(request,board,id);
}
// A restored history selection is only a reference. The collector verifies
// the running system and sole user again before opening the next desktop.
export async function selectInitial(request:Request,board:Target,id:string,boot:string,current:()=>boolean) {
  if (!current() || !validID(id) || !bootID.test(boot)) return false;
  const original=await request<InitialRun>('/api/visual-case-run?run_id='+id);
  if (!current() || !confirmedInitial(original,board,id,boot)) return false;
  await verifyOrigin(request,board,id,boot);
  return current() && remember(board,id);
}
export function confirmedOrigin(plan:Plan,preview:Preview,supported?:boolean) {
  const bound=plan.steps.some(s=>s.initial_user_run_id);
  if (!bound) return !preview.steps.some(s=>s.initial_user_run_id!==undefined);
  const boundID=plan.steps.find(s=>s.initial_user_run_id)?.initial_user_run_id;
  return supported===true && plan.steps.length===preview.steps.length && plan.steps.every((s,i)=>{
    const echo=preview.steps[i]?.initial_user_run_id;
    return s.initial_user_run_id===echo && (s.kind==='visual' ?
      validID(echo) && echo===boundID : echo===undefined);
  });
}

// Keep only the request reference across refreshes. An ambiguous POST must
// never turn back into a submit button while the original request is open.
export function createInitialUser(request:Request,paint:()=>void,visible:()=>boolean) {
  const {h}=window.preact;
  const path='/api/visual-case-run';
  let generation=0, timer=0, reading=false, ready=false;
  let account:Account|undefined, run:InitialRun|undefined, selected:Run|undefined;
  let revision='', id='', boot='', problem='';
  const active=(gen:number)=>gen===generation && visible();
  function stop() {
    ++generation;
    window.clearTimeout(timer);
    reading=ready=false;
    account=run=selected=undefined;
    revision=id=boot=problem='';
  }
  async function follow() {
    if (!selected || !id || reading) return;
    const gen=generation,row=selected;
    window.clearTimeout(timer);
    reading=true;problem='';paint();
    try {
      let result:InitialRun;
      try {
        result=await request<InitialRun>(path+'?run_id='+id);
      } catch (e) {
        const failure=taskError(e);
        const value=failure.result as (InitialRun & {ok?:boolean})|undefined;
        if (failure.status!==200 || value?.ok===false || !value?.error ||
          !['failed','interrupted'].includes(value.state)) throw e;
        result=value;
      }
      if (!active(gen)) return;
      if (result.run_id!==id || result.stage!=='initial-user' || !result.board ||
          !sameBoard(result.board,row.board) || result.boot_id!==boot) throw new Error('原运行与本板、本次启动不符');
      run=result;
      ready=confirmedInitial(result,row.board,id,boot);
      if (ready && !remember(row.board,id)) problem='首用户已创建。请在图形执行记录中重新选择本次建号。';
      if (result.state==='running'||result.state==='queued') timer=window.setTimeout(follow,document.hidden ? 8000 : 1500);
    } catch {
      if (active(gen)) problem='暂未查到匹配的结果。请查询原运行，不要再次创建。';
    } finally {
      if (active(gen)) {reading=false;paint();}
    }
  }
  // Never offer another attempt for a missing reply, unknown cleanup or
  // a run that reached Summary. The server checks the full lease receipt
  // and any intervening admission again when loading the original report.
  function retryable(r?:InitialRun) {
    const u=r?.initial_user;
    return r?.state==='failed' && u?.state==='not_started' && u.submission_started===false &&
      u.account_confirmed===false && r.desktop_cleanup_confirmed!==false && r.lease_released!==false;
  }
  async function recheck(row:Run) {
    if (!visible() || reading || selected!==row || !retryable(run)) return;
    const key=storedKey(row.board,boot);
    try {
      if (readID(row.board,boot)===id) window.sessionStorage.removeItem(key);
    } catch {
      problem='请在原运行中核对建号结果。';paint();return;
    }
    stop();
    await load(row);
  }
  async function previous(row:Run) {
    const result=await request<Account>(accountPath(row.board)+'&initial_setup_boot_id='+encodeURIComponent(boot));
    if (result.initial_setup_boot_id!==boot ||
        (result.initial_setup_run_id!=='' && !validID(result.initial_setup_run_id))) throw new Error('无法核对建号记录');
    return result;
  }
  async function load(row:Run) {
    const key=setupBoot(row);
    if (!key) {stop();return;}
    if (selected===row && boot===key) {
      if (id) await follow();
      return;
    }
    stop();
    selected=row;boot=key;
    const gen=generation;
    id=readID(row.board,boot)||'';
    if (id) {await follow();return;}
    try {
      const cat=await request<{initial_user_supported?:boolean;revision?:string}>('/api/visual-case-catalog');
      if (!active(gen)||cat.initial_user_supported!==true||!cat.revision) return;
      const result=await previous(row);
      if (!active(gen)) return;
      revision=cat.revision;
      if (result.initial_setup_run_id) {
        id=result.initial_setup_run_id;
        await follow();
        return;
      }
      account=result;
      paint();
    } catch {
      if (active(gen)) {selected=undefined;problem='未能核对首用户条件，请刷新执行记录。';paint();}
    }
  }
  async function submit(row:Run) {
    if (selected!==row || id || reading || !visible() || !boot || setupBoot(row)!==boot ||
        account?.can_start_initial_user!==true || account.password_saved!==true || !account.username || !account.revision || !revision) return;
    const gen=generation;
    const prior=readID(row.board,boot);
    if (prior) {id=prior;await follow();return;}
    const {key,serial,connection_id}=row.board;
    reading=true;problem='';paint();
    try {
      const check=await previous(row);
      if (!active(gen)) return;
      if (check.initial_setup_run_id) {
        reading=false;id=check.initial_setup_run_id;
        await follow();
        return;
      }
      if (check.can_start_initial_user!==true || check.password_saved!==true || check.revision!==account.revision ||
          check.username!==account.username) throw new Error('账号或授权已变化');
    } catch {
      if (active(gen)) {stop();problem='账号、授权或建号记录有变。请刷新执行记录后重新核对。';paint();}
      return;
    }
    id=requestID().replace(/-/g,'');
    if (!validID(id) || !remember(row.board,id,boot)) {
      stop();problem='无法在当前标签页保存请求编号，未提交建号。请允许网页使用会话存储。';paint();return;
    }
    try {window.sessionStorage.setItem('decklab-visual-run:'+serial,id);} catch { /* See execution history. */ }
    paint();
    try {
      await request(path,{key,serial,connection_id,stage:'initial-user',desktop_transport:'usb',boot_id:boot,
        run_id:id,revision,login_account_revision:account.revision});
    } catch {
      // The matching run is the source of truth even if the response was lost.
    } finally {
      if (active(gen)) {reading=false;await follow();}
    }
  }
  function card(row:Run) {
    if (selected!==row || !boot || setupBoot(row)!==boot) return problem && h('p',{role:'status'},problem);
    if (!id && !account) return null;
    const button=(label:string,action:()=>void,primary=false)=>h('button',{type:'button',
      key:label,class:primary?'pri':'',disabled:reading,onClick:action},label);
    const running=run?.state==='running'||run?.state==='queued';
    const allowed=account?.can_start_initial_user===true && account.password_saved===true && account.username && account.revision;
    const board=row.board.label || row.board.key;
    return h('section',{class:'plan-step-config initial-user','aria-label':'首用户'},
      h('div',{class:'case-title'},h('strong',null,ready?'首用户已就绪':id?'创建首个用户':'首次设置检查已通过'),
        h('small',null,board,' · 尾号 ',row.board.serial.slice(-4))),
      id ? h('div',null,
        h('p',{role:'status'},problem || (ready?'已核实管理员身份、桌面退出和板卡归还。生成登录、桌面或拼音计划时可沿用此用户。':
          !run?'正在按原编号查询…':initialText(run.initial_user,running))),
        run?.error && h('p',{class:'plan-warn'},run.error),
        problem ? button('查询原运行',()=>void follow()) :
          retryable(run) && button('重新核对建号条件',()=>void recheck(row)),
        h('details',null,h('summary',null,'核对本次运行'),h('code',null,id),h('p',null,'本次启动 ',boot))) :
      !allowed ? h('p',null,account?.source==='titanx'?'请核对本板的首用户记录和当前连接，再刷新执行记录。':
        account?.password_saved?'请核对本板维护权限、专用账号的登录授权和工位版本。':'请在图形检查中保存本板的专用登录账号，然后刷新执行记录。') :
      h('div',null,
        h('p',null,account?.source==='titanx'?'固定测试用户 ':'专用账号 ',h('strong',null,account?.username)),
        h('p',{class:'plan-warn'},'系统会将首个用户设为管理员。已有用户时会停止。'),
        h('p',null,account?.source==='titanx'?'直接运行登录用例也会自动完成这一步。':'账号可能在向导结束前就已保存。若自动进入桌面，工位将正常注销此次新会话。'),
        h('div',{class:'board-tests-actions'},button('在本板创建首个用户',()=>void submit(row),true))));
  }
  return {load,card,stop};
}
