import {AuthorView} from './team-author-view';
import {templates, type Template} from './team-case-template';
import type {Case} from './local-definition';
import type {VisualCase} from './visual-runs';
import {aiRequest, canReview, canSelfReview, canVerify, caseInput, definitionChanges, editable, freshAuthor, hostWarning, merged, readScriptFile, readTeamScript, scriptTarget, selfReviewReady, unresolved, verifying, waitingForScript,
  type Author, type AuthorControls, type Submission, type Guide, type Options, type Reviewer,
  type DevicePage, type Script, type Snapshot, type Verification} from './team-author-model';

const {h, render} = window.preact;
const endpoint = '/api/team-test-cases';
const lastRequest = 'decklab-team-case-request';
const requestID = /^[0-9a-f]{32}$/;
const revisionID = /^[0-9a-f]{64}$/;
function positiveID(id:unknown) {
  return typeof id === 'number' ? Number.isSafeInteger(id) && id > 0 : typeof id === 'string' && /^[1-9]\d*$/.test(id);
}

interface Context {
  dialog:HTMLDialogElement; host:HTMLElement; allowed():boolean; boardScope?():string|undefined;
  changed(name:string,code:string,projects:string[]):void;
  request<T>(url:string, payload?:object):Promise<T>;
  copyText?(value:string, silent?:boolean, parent?:HTMLElement):unknown;
}

function matches(result:Submission, id:string, expected?:Submission) {
  if (result.request_id !== id || !['create','update','submit_review','self_review','submit_script'].includes(result.action) ||
      expected && result.action !== expected.action) return false;
  if (result.state !== 'accepted') return ['rejected','unknown','pending'].includes(result.state);
  if (!result.case_code || expected?.case_code && expected.case_code !== result.case_code) return false;
  if (result.action === 'update') return positiveID(result.case_id) && (!expected || result.case_id === expected.case_id);
  if (result.action === 'self_review') {
    return positiveID(result.case_id) && typeof result.review_id === 'string' && positiveID(result.review_id) &&
      revisionID.test(result.revision || '') && typeof result.reviewed_draft === 'boolean' &&
      (result.decision === 'pass' && result.review_status === 2 || result.decision === 'reject' && result.review_status === 3) &&
      (!expected || expected.case_id === result.case_id && expected.revision === result.revision &&
       expected.decision === result.decision && expected.reviewed_draft === result.reviewed_draft);
  }
  return result.action === 'create' || (result.action === 'submit_review' ? result.review_id : result.verify_id);
}

export function createTeamAuthor({dialog,host,allowed,boardScope,request,changed,copyText}:Context) {
  let openView:Author | null = null;
  let previous:HTMLElement | null = null;
  let verifyTimer:number | undefined;
  function reset() {
    if (!openView) return;
    window.clearTimeout(verifyTimer);
    openView = null;
    render(null, host);
    host.hidden = true;
    dialog.classList.remove('is-authoring');
    dialog.setAttribute('aria-labelledby','board-tests-title');
  }
  function close() {
    if (!openView) return;
    const a = openView;
    if ((unresolved(a) || a.dirty || a.scriptDirty) && !window.confirm(unresolved(a)
      ? '关闭后提交仍可能生效。请保留请求编号 ' + a.submission?.request_id + ' 并查询原回执。关闭页面？'
      : '尚未提交的内容只保存在当前页面，确定离开？')) return;
    reset();
    if (allowed() && a.snapshot?.case.case_code === a.code && (a.submission?.state === 'accepted' || a.verification?.merge_status === 'merged'))
      changed(a.snapshot.case.name,a.code,a.snapshot.case.projects);
    previous?.focus();
  }
  dialog.addEventListener('cancel', event => {
    if (event.target === dialog && openView) { event.preventDefault(); close(); }
  });
  function open(code = '', lookup = false, template?:Template) {
    if (!allowed() || openView) return;
    previous = document.activeElement as HTMLElement;
    const a = openView = freshAuthor(code);
    a.boardScope = boardScope?.();
    if (template && !code && !lookup) {
      applyTemplate(template);
    }
    if (lookup) {
      a.tab = 'lookup';
      try { a.lookup = sessionStorage.getItem(lastRequest) || ''; } catch (_) {}
    }
    host.hidden = false;
    dialog.classList.add('is-authoring');
    dialog.setAttribute('aria-labelledby','team-author-title');

    // Follow only the acknowledged verification. Manual checks, tab changes
    // and closing the editor cancel the timer, never resubmit the script.
    function applyTemplate(item:Template) {
      const {script,steps,...fields}=item;
      Object.assign(a.draft,fields,{steps:steps.map(step=>({...step}))});
      a.target=item.mode==='pc'?'pc':'board';
      a.script=script || '';
      a.scriptDirty=!!script;
      a.imported=a.dirty=true;
    }
    function scheduleCheck() {
      window.clearTimeout(verifyTimer);
      const id = a.verifyID;
      if (a.tab !== 'script' || !id || a.verification?.verify_id !== id || !verifying(a) ||
          a.busy || a.loginRequired || a.warning || a.scriptDirty || unresolved(a)) return;
      verifyTimer = window.setTimeout(() => {
        if (openView !== a || a.verifyID !== id) return;
        if (document.hidden || host.querySelector('textarea:focus,select:focus')) scheduleCheck();
        else void actions.check();
      }, waitingForScript(a) ? 30000 : 5000);
    }
    function draw(top = false) {
      if (openView !== a) return;
      render(h(AuthorView,{a,actions}),host);
      scheduleCheck();
      if (top) {
        host.querySelector('.ta-content')?.scrollTo({top:0});
        host.querySelector<HTMLElement>('h2')?.focus({preventScroll:true});
      }
    }
    function failure(error:unknown) {
      const http = error as {status?:number; result?:{code?:string}};
      if (http?.status === 401 && http.result?.code === 'unauthorized') {
        // Keep drafts in memory. After signing in, refresh only the metadata
        // or the original receipt. Never replay a write or reuse a target.
        a.loginRequired = true;
        clearDevices();
        return '';
      }
      return error instanceof Error ? error.message : String(error);
    }
    async function work(label:string, doWork:()=>Promise<void>, top = false) {
      if (a.busy || openView !== a) return;
      if (!allowed()) { a.warning = '工位连接已变化，请返回用例库重新打开。'; draw(); return; }
      a.warning = a.notice = '';
      a.loginRequired = false;
      a.busy = label;
      draw(top);
      try { await doWork(); }
      catch (error) { a.warning = failure(error); }
      finally { a.busy = ''; draw(); }
    }
    function read<T>(action:string, fields:Record<string,string> = {}) {
      return request<T>(endpoint + '?' + new URLSearchParams({view:'authoring',action,...fields}));
    }
    // Device search stays independent from the editor. A slow response must
    // never restore the previous board after switching target or source.
    let searchID = 0;
    function clearDevices() {
      searchID++;
      a.device = '';
      a.devices = undefined;
      a.deviceError = '';
      a.loadingDevices = false;
    }
    async function devices(page:number) {
      clearDevices();
      if (openView !== a || !allowed() || a.tab !== 'script' || verifying(a) || merged(a) || a.current?.engine === 'titan') return;
      const id = searchID;
      a.loadingDevices = true;
      draw();
      try {
        const data = await read<DevicePage>('devices',{query:a.query.trim(),page:String(page),
          ...(a.source === 'personal' && {source:a.source})});
        if (id !== searchID || openView !== a || !allowed()) return;
        if ((data.source ?? 'room') !== a.source || !Array.isArray(data.devices) || data.page !== page ||
            a.boardScope && data.devices.some(d => d.board_sn !== a.boardScope) ||
            new Set(data.devices.map(d => d.code)).size !== data.devices.length) {
          a.deviceError = '设备列表与查询不符，请检查 TitanX 版本并重新查询。';
        } else a.devices = data;
      } catch (error) {
        if (id === searchID && openView === a) {
          a.deviceError = failure(error);
          if (a.loginRequired) draw();
        }
      } finally {
        if (id === searchID) { a.loadingDevices = false; draw(); }
      }
    }
    function target(value:Author['target']) {
      if (a.target === value) return;
      a.target = value;
      void devices(1);
      draw();
    }
    async function definition() {
      const data = await read<Snapshot>('case',{case_code:a.code});
      if (data.case.case_code !== a.code || !positiveID(data.case.case_id) || !revisionID.test(data.revision) ||
          ![0,1,2,3].includes(data.case.review_status) ||
          data.draft && (data.draft.case_code !== a.code || data.draft.case_id !== data.case.case_id))
        throw new Error('用例编号或版本不匹配，请重新查询。');
      // A login refresh must never bind unsaved edits to someone else's newer revision.
      if (a.tab === 'edit') {
        if (data.revision !== a.snapshot?.revision) throw new Error('用例或草稿已变化。请保留所需内容，取消编辑后刷新状态。');
        return;
      }
      const same = data.revision === a.snapshot?.revision &&
        data.self_review?.available === a.snapshot?.self_review?.available;
      a.snapshot = data;
      if (!same) {
        a.chosen = [];
        a.remark = a.reviewComment = '';
        a.decision = undefined;
        a.dirty = false;
        a.reviewName = (data.draft || data.case).name.slice(0,100);
        if (data.case.review_status >= 2) a.submittedReview = undefined;
        a.reviewMode = canSelfReview(a) ? 'self' : 'request';
      }
      if (data.case.execution_mode !== 'script') a.tab = 'review';
    }
    async function refresh() {
      // Reviewing and verifying an existing submission must keep working
      // even when the independent project directory is unavailable.
      if (a.code) await definition();
      if (a.tab === 'script') {
        void devices(1);
        a.guide = await read<Guide>('guide');
      }
      if (!a.options || !a.code) a.options = await read<Options>('options');
    }
    function resetReview() {
      a.snapshot = undefined;
      a.decision = undefined;
      a.reviewComment = '';
      a.dirty = false;
    }
    async function restore(result:Submission) {
      // Pending receipts contain no definition fields. Keep the initial
      // expectations for matching a later reply to this exact decision.
      a.submission = a.submission && unresolved(a) && (result.state === 'unknown' || result.state === 'pending')
        ? {...a.submission,state:result.state,message:result.message} : result;
      if (result.state !== 'accepted' || !result.case_code) {
        a.warning = result.message || '未确认提交结果，请先查询原请求。';
        if (result.action === 'self_review' && result.state === 'rejected') resetReview();
        if (result.action === 'submit_script' && result.state === 'rejected' && a.source === 'personal') void devices(1);
        return;
      }
      a.code = result.case_code;
      if (result.action === 'submit_script') {
        a.scriptDirty = false;
        a.fromLatest = false;
        a.tab = 'script';
        clearDevices();
        a.verifyID = result.verify_id!;
        a.verification = {case_code:a.code,verify_id:a.verifyID,status:result.status || 'queued'};
        a.notice = '脚本已提交，请保留验证编号。';
      } else {
        a.dirty = false;
        a.tab = 'review';
        if (result.action === 'submit_review') {
          a.submittedReview = result;
          a.notice = '已发送评审通知。';
        } else if (result.action === 'self_review') {
          resetReview();
          a.notice = result.decision === 'pass'
            ? (result.reviewed_draft ? '自评通过，草稿已生效。' : '自评通过，已记录评审结果。')
            : (result.reviewed_draft ? '自评不通过，草稿已保留。' : '自评不通过，已记录评审结果。');
        } else if (result.action === 'update') {
          a.snapshot = a.current = a.verification = undefined;
          a.notice = result.message || '修改已提交，请核对当前版本。';
        } else {
          a.target = a.draft.mode === 'pc' ? 'pc' : 'board';
          a.notice = '已创建 ' + a.code + '。';
          if (a.scriptDirty && a.script && a.draft.mode!=='ai_visual') {
            a.tab='script';
            a.notice+='脚本草稿已带入，尚未提交。';
          }
        }
      }
      draw(true);
      if (openView !== a) return;
      await refresh();
      if (result.action === 'create' && a.snapshot) {
        // A receipt is a point-in-time result. A fresh definition may
        // already have been reviewed or edited by another client.
        if (a.snapshot.case.review_status === 2 && !a.snapshot.draft) {
          a.notice = a.snapshot.case.execution_mode === 'script'
            ? '用例已生效。下一步准备脚本并送验。' : '图形用例已生效，可返回团队用例库运行。';
        } else if (result.effective === true) {
          a.warning = '创建回执与当前用例状态不同，请刷新核对。';
        }
      }
    }
    async function receipt() {
      const expected = unresolved(a) ? a.submission : undefined;
      const id = expected?.request_id || a.lookup.trim();
      if (!requestID.test(id)) throw new Error('请填写 32 位请求编号。');
      const data = await read<Submission>('receipt',{request_id:id});
      if (!matches(data,id,expected)) throw new Error('原请求回执不匹配，请在 TitanX 核对。');
      await restore(data);
    }
    async function send(action:Submission['action'], fields:object) {
      const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), n => n.toString(16).padStart(2,'0')).join('');
      const pending:Submission = {action,request_id:id,case_code:a.code,state:'pending',
        ...(action === 'update' && {case_id:a.snapshot?.case.case_id}),
        ...(action === 'self_review' && {case_id:a.snapshot?.case.case_id,revision:a.snapshot?.revision,
          decision:a.decision,reviewed_draft:!!a.snapshot?.draft})};
      a.lookup = id;
      a.submission = pending;
      try { sessionStorage.setItem(lastRequest,id); } catch (_) {}
      draw();
      let reply:Submission | undefined;
      try {
        reply = await request<Submission>(endpoint,{action,request_id:id,...fields});
      } catch (error) {
        const status = (error as {status?:number})?.status;
        if (status && status >= 400 && status < 500 && status !== 408) {
          a.submission = {...pending,state:'rejected'};
          if (action === 'self_review') resetReview();
          if (action === 'submit_script' && status === 409 && a.source === 'personal') void devices(1);
          throw error;
        }
      }
      if (reply && matches(reply,id,pending)) return restore(reply);
      a.submission = {...pending,state:'unknown'};
      // A network failure after a POST cannot be retried as a new submission.
      await receipt();
    }
    function submit() {
      if (openView !== a || a.busy || a.loginRequired || unresolved(a) || !allowed()) return;
      if (a.tab === 'edit' && a.snapshot && editable(a)) {
        const data = definitionChanges(a.snapshot,a.draft);
        if (Object.keys(data).length === 2) {
          a.warning = '用例内容未变化，未提交修改。';
          draw();
          return;
        }
        if (window.confirm('保存对 ' + a.code + ' 的修改？按团队设置，修改可能立即生效或进入评审。'))
          void work('正在保存用例…',() => send('update',data));
      } else if (a.tab === 'new') {
        const data = caseInput(a.draft);
        if (a.options?.single_project && (a.draft.projects.length !== 1 || !a.draft.case_type)) {
          a.warning='请选择一个所属项目并填写用例类型。';
          draw();return;
        }
        if (a.options?.projects.length && !a.draft.projects.length) {
          a.warning='请选择适用项目，避免用例进入其他系统的发版计划。';
          draw();return;
        }
        if (a.script && a.draft.mode!==scriptTarget(a.script)) {
          a.warning='执行位置与脚本不一致。上位机脚本须在前 20 行声明 # @case.target pc';
          draw();return;
        }
        const imported = a.imported ? '请确认已检查带入的本地内容，移除了敏感信息。\n' : '';
        if (window.confirm(imported + '在 TitanX 团队库创建「' + data.name + '」' + (a.draft.projects.length ? '（项目 ' + a.draft.projects.join('、') + '）' : '') + '？按团队设置，用例可能立即生效。'+(a.draft.mode==='ai_visual'?'':'本次只提交定义，脚本需另行提交验证。')))
          void work('正在创建用例…',() => send('create',data));
      } else if (a.tab === 'review' && a.snapshot && a.reviewMode === 'self') {
        if (!selfReviewReady(a)) return;
        const {draft,case:item,revision} = a.snapshot;
        const en = window.DeckLabI18n?.locale === 'en';
        const pass = a.decision === 'pass';
        const comment = a.reviewComment.trim();
        const target = draft ? (en ? 'Pending draft' : '待评审草稿') : (en ? 'Current version' : '当前版本');
        const effect = draft && (pass ? (en ? 'This will replace the current version.' : '草稿将立即替换当前版本。')
          : (en ? 'The draft will be kept.' : '草稿会保留，当前用例内容不变。'));
        const decision = pass ? (en ? 'Approve' : '通过') : (en ? 'Reject' : '不通过');
        if (window.confirm([a.code + ' · ' + (draft || item).name, target + ' · ' + decision, comment, effect,
          en ? 'Record this decision under your TitanX account?' : '确认用当前 TitanX 账号提交这次自评？'].filter(Boolean).join('\n')))
          void work('正在提交自评…',() => send('self_review',{case_code:a.code,revision,decision:a.decision,...(comment && {comment})}));
      } else if (a.tab === 'review' && a.snapshot && canReview(a) && a.chosen.length) {
        const fields = {case_code:a.code,revision:a.snapshot.revision,review_name:a.reviewName.trim(),
          reviewers:a.chosen.slice(),remark:a.remark.trim()};
        if (window.confirm('将 ' + a.code + (a.snapshot.draft ? ' 的草稿' : '') + ' 提交评审并通知 ' + fields.reviewers.join('、') + '？'))
          void work('正在提交评审…',() => send('submit_review',fields));
      } else if (a.tab === 'script' && a.guide && a.snapshot?.case.execution_mode === 'script' && canVerify(a) && a.script.trim()) {
        const en = window.DeckLabI18n?.locale === 'en';
        const sn = a.source === 'personal' && a.devices?.devices.find(d => d.code === a.device)?.board_sn;
        const location = a.target === 'pc' ? (en ? 'Host Shell' : '上位机 Shell') : (en ? 'Board Shell' : '板端 Shell');
        const device = sn ? (en ? 'Personal board ' : '个人板卡 ') + sn + '\n' + a.device :
          a.device === 'auto' ? (en ? 'Automatic lab assignment' : '由 TitanX 自动选择机房设备') :
            (en ? 'Lab device ' : '机房设备 ') + a.device;
        const fields = {case_code:a.code,guide_commit:a.guide.commit,target:a.target,device_code:a.device,script:a.script,
          ...(sn && {board_sn:sn})};
        if (window.confirm([a.code + ' · ' + a.snapshot.case.name + ' · ' + location,device,sn && a.target === 'pc' && hostWarning(en),en
          ? 'Submit this script to TitanX for verification? The device may reboot. A valid script may merge into GitLab for the team.'
          : '将完整脚本提交给 TitanX 验证？设备可能重启。脚本有效后平台可自动合入 GitLab 并供团队使用。'].filter(Boolean).join('\n')))
          void work('正在提交脚本…',() => send('submit_script',fields));
      }
    }
    const actions:AuthorControls = {
      close, submit, paint:() => draw(),
      local:() => work('正在读取本地用例…',async () => {
        const local = await request<{cases:Case[]}>('/api/board-test-cases');
        const visual = await request<{cases:VisualCase[]}>('/api/visual-case-catalog')
          .catch(() => { a.warning = '暂时无法读取本地图形用例。'; return {cases:[]}; });
        a.templates = templates(local.cases,visual.cases);
        if (!a.templates.length) a.notice = '没有可带入的本地用例。';
      },true),
      reuse(index) {
        const item = a.templates?.[index];
        if (!item || a.tab !== 'new' || a.busy) return;
        const {draft} = a;
        if ((a.script || draft.name || draft.prerequisite || draft.steps.some(s => s.command || s.expected)) &&
            !window.confirm('用所选本地用例替换当前定义和脚本草稿？')) return;
        applyTemplate(item);
        a.templates = undefined;
        a.copiedPrompt = a.notice = '';
        draw(true);
      },
      copy() {
        if (!a.code && !a.draft.name.trim() && !a.draft.steps.some(s => s.command.trim())) {
          a.warning = '请先填写用例名称或步骤。'; draw(); return;
        }
        a.warning = '';
        const text = aiRequest(a);
        const copied = copyText?.(text,true,host);
        a.copiedPrompt = copied ? undefined : text;
        a.notice = copied ? '已复制。打开 TitanX 用例库，粘贴到「AI 助手」中。' : '请手动复制下方内容到 TitanX 的 AI 助手。';
        draw();
      },
      edit() {
        if (a.busy || a.tab !== 'review' || !a.snapshot || !editable(a) || unresolved(a)) return;
        if (a.dirty && !window.confirm('放弃未提交的评审内容并编辑用例？')) return;
        const item = a.snapshot.case;
        a.draft = {...freshAuthor('').draft,name:item.name,prerequisite:item.prerequisite || '',
          mode:item.execution_mode === 'ai_visual' ? 'ai_visual' : 'board',
          steps:item.steps.map(({command,expected}) => ({command,expected}))};
        a.dirty = false;
        a.notice = a.warning = '';
        a.tab = 'edit';
        draw(true);
      },
      find:() => {
        if (!a.code.trim() || a.busy) return;
        a.code = a.code.trim();
        void work('正在读取用例…',async () => {
          a.tab = 'review';
          a.submission = undefined;
          try { await refresh(); }
          catch (error) {
            // A mistyped code must remain editable. Keep the sign-in flow
            // for an expired session and a verified definition if options fail.
            if (!a.snapshot && (error as {status?:number})?.status !== 401) a.tab = 'lookup';
            throw error;
          }
        },true);
      },
      reload:() => work('正在更新…',refresh),
      receipt:() => work('正在核对原请求…',receipt),
      tab(name) {
        if (a.busy || !a.snapshot || a.tab === name || unresolved(a)) return;
        if (a.tab === 'edit') {
          if (a.dirty && !window.confirm('放弃未保存的修改？')) return;
          a.dirty = false;
        }
        clearDevices();
        a.tab = name;
        a.copiedPrompt = undefined;
        a.notice = a.warning = '';
        if (name === 'script' && !a.guide) void work('正在读取脚本规范…',refresh,true);
        else {
          draw(true);
          if (name === 'script') void devices(1);
        }
      },
      reviewers:() => work('正在查询评审人…',async () => {
        a.reviewers = (await read<{reviewers:Reviewer[]}>('reviewers')).reviewers;
        a.chosen = [];
      }),
      importScript:file => work('正在读取脚本文件…',async () => {
        const creating=a.tab==='new' && a.draft.mode!=='ai_visual';
        if (!creating && a.tab !== 'script' || verifying(a) || unresolved(a)) return;
        const {script,target:location} = await (creating ? readScriptFile(file) : readTeamScript(file));
        if (openView !== a || !allowed() || a.script && !window.confirm('使用本地文件覆盖编辑区的脚本？')) return;
        if (creating) a.draft.mode=location;
        a.target = location;
        a.script = script;
        a.scriptDirty = true;
        a.notice = '文件已载入，尚未提交。请核对脚本、执行位置和验证设备。';
        if (!creating) void devices(1);
      }),
      loadScript:() => work('正在读取主分支脚本…',async () => {
        const script = await read<Script>('script',{case_code:a.code});
        if (script.case_code !== a.code) throw new Error('脚本用例编号不匹配。');
        a.current = script;
        if (script.found && script.engine === 'shell' && script.content && openView === a &&
            (!a.script || window.confirm('使用主分支脚本覆盖编辑区的内容？'))) {
          a.script = script.content;
          if (script.target && script.target !== 'unverified') target(script.target);
          a.scriptDirty = false;
        }
      }),
      target, devices,
      source(value) {
        if (a.source === value || a.boardScope && value !== 'personal') return;
        a.source = value;
        a.query = '';
        void devices(1);
      },
      search(value) {
        a.query = value;
        clearDevices();
        draw();
      },
      check:() => work('正在查询验证结果…',async () => {
        const id = a.verifyID.trim();
        const submission = a.submission;
        const same = id && submission?.action === 'submit_script' && submission.state === 'accepted' &&
          submission.case_code === a.code && submission.verify_id === id;
        const v = await read<Verification>('verification',{case_code:a.code,...(id && {verify_id:id}),
          ...(same && {request_id:submission.request_id})});
        if (openView !== a || !allowed()) return;
        if (v.case_code !== a.code || id && v.verify_id !== id) throw new Error('验证记录不匹配。');
        a.fromLatest = !id || !!a.fromLatest && id === a.verification?.verify_id;
        a.verification = v;
        if (v.verify_id) a.verifyID = v.verify_id;
        if (v.merge_status === 'merged' && !waitingForScript(a)) await definition();
        if (!a.devices) void devices(1);
      }),
    };
    if (lookup) draw(true);
    else void work(code ? '正在载入用例…' : '正在读取 TitanX 分类和项目…',refresh,true);
  }
  return {open,reset};
}
