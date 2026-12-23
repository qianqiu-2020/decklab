import {taskError} from '../tasks/client';
import type {LocalRoundEvidence, RoundInspection, TeamRound} from './round-evidence-model';
import {RoundEvidence, RoundList} from './round-evidence-view';
import {roundStates, type BoardResult, type BoardTask, type Round} from './run-model';


interface InspectorOptions {
  prefix?:string;
  byId(id: string): HTMLElement;
  fetch: typeof window.fetch;
  scope(): {key: string; serial: string; connection_id: string};
  artifactURL(id: string): string;
  states: Record<string, string>;
  visible(): boolean;
  copyText?(text: string, silent: boolean): unknown;
  copied(): void;
}

const {h, render:mount} = window.preact;

export function createRoundInspector({byId, fetch, scope, artifactURL, visible, states, copyText, copied, prefix = 'board-tests-'}: InspectorOptions) {
  const roundsHost = byId(prefix+'rounds'), inspectorHost = byId(prefix+'inspector');
  let task: BoardTask | null = null;
  let round: Round | undefined;
  let archived: LocalRoundEvidence | undefined;
  let inspection: RoundInspection | null = null;
  let logRequest: AbortController | null = null;
  const pageSize = 20;
  let pageRequest: AbortController | null = null;
  let page: {start:number; end:number; rows:Round[]} | undefined;
  let pageError = '';
  const active = () => task?.state === 'running' || task?.state === 'queued';

  function paintInspector() {
    const view = inspection;
    mount(h(RoundEvidence, {view, states, prefix, logs:next => {
      if (!task || !view?.row || view !== inspection || !view.evidence || logRequest) return;
      const pages = view.logPages || [], cursor = view.evidence.next_log_cursor;
      if (next ? !cursor : !pages.length) return;
      void inspectTeamRound(view, view.row, task.id, view.note, next ? [...pages, cursor!] : pages.slice(0,-1));
    }, copy:copyText && (() => {
      if (view === inspection && view?.serial && copyText(view.serial.raw, true)) copied();
    }), retry:() => { if (view === inspection) void inspectRound(view?.row, true); }}), inspectorHost);
  }

  function paintRounds() {
    if (!task) return;
    const result = task.result || {};
    const total = result.source === 'titanx' && !result.cases ? result.total_rounds || 0 : 0;
    mount(h(RoundList, {taskId:task.id, rows:page?.rows || recentRounds(result), selected:round?.round, selectedCase:round?.task_case_id,
      page:total > pageSize ? {total, start:page?.start || total-pageSize+1, end:page?.end || total,
        busy:!!pageRequest, error:pageError, jump:n => { void loadPage(n,total); }} : undefined,
      choose:row => {
        pageRequest?.abort();
        pageRequest = null;
        pageError = '';
        paintRounds();
        void inspectRound(row);
      }}), roundsHost);
  }

  async function loadPage(n: number, total: number) {
    if (!task || !Number.isSafeInteger(n) || n < 1 || n > total || pageRequest) return;
    const taskId = task.id, target = scope();
    const end = total - Math.floor((total-n)/pageSize) * pageSize;
    const start = Math.max(1,end-pageSize+1);
    const request = pageRequest = new AbortController();
    const params = new URLSearchParams({...target, view:'round', task_id:taskId,
      round:String(start), page_size:String(end-start+1)});
    const current = () => visible() && request === pageRequest && task?.id === taskId &&
      scope().serial === target.serial && scope().connection_id === target.connection_id;
    pageError = '';
    paintRounds();
    try {
      const response = await fetch('/api/team-test-cases?' + params, {signal:request.signal});
      const data = await response.json();
      if (!current()) return;
      if (!response.ok) throw new Error(data.error || '读取本轮回执失败');
      if (data.task_id !== taskId || data.serial !== target.serial || data.total_rounds !== total ||
          !Array.isArray(data.rounds) || data.rounds.length !== end-start+1 ||
          data.rounds.some((row:Round,i:number) => row?.round !== start+i)) throw new Error('回执与所选轮次不匹配');
      const rows: Round[] = data.rounds.reverse();
      page = {start,end,rows};
      roundsHost.scrollTop = 0;
      void inspectRound(rows[end-n]);
      const selected = roundsHost.querySelector('[data-round="' + n + '"]');
      if (selected) roundsHost.scrollTop = Math.max(0,selected.getBoundingClientRect().bottom - roundsHost.getBoundingClientRect().bottom);
    } catch (error) {
      if (current()) pageError = taskError(error).message;
    } finally {
      if (request === pageRequest) {
        pageRequest = null;
        paintRounds();
      }
    }
  }

  function clear(note?: string) {
    pageRequest?.abort();
    pageRequest = null;
    page = undefined;
    pageError = '';
    task = null;
    round = undefined;
    archived = undefined;
    mount(null, roundsHost);
    resetInspector(note ? {note} : null);
  }

  function render(run: BoardTask, focus?:number) {
    if (task?.id !== run.id) clear();
    task = run;
    const rows = page?.rows || recentRounds(run.result || {});
    paintRounds();
    if (focus!==undefined) {
      void inspectRound(rows.find(row=>row.batchCode && row.task_case_id===focus));
    } else if (!logRequest || !round) {
      void inspectRound(rows.find(row => row.round===round?.round && row.task_case_id===round?.task_case_id) ||
        (run.result?.cases ? undefined : round) || rows[0]);
    }
  }

  function resetInspector(next: RoundInspection | null = null) {
    logRequest?.abort();
    logRequest = null;
    inspection = next;
    paintInspector();
  }

  function recentRounds(result: BoardResult):Round[] {
    if (result.source==='titanx' && Array.isArray(result.cases)) {
      // Batches keep all rounds. Number 1 can occur once per member.
      return result.cases.flatMap(m=>(m.recent_rounds||[]).filter(row=>
        m.case_code && Number.isSafeInteger(m.task_case_id) && m.task_case_id!>0 &&
        row.task_case_id===m.task_case_id && m.job_id && row.job_id===m.job_id
      ).map(row=>({...row,batchCode:m.case_code})));
    }
    const rows = [...(result.recent_rounds || [])].reverse();
    const issue = result.first_issue || (result.source === 'titanx'
      ? result.recent_rounds?.find(row => row.status !== 'passed') : undefined);
    return issue ? [issue, ...rows.filter(row => row.round !== issue.round)] : rows;
  }

  function currentInspection(view: RoundInspection, request: AbortController) {
    return visible() && inspection === view && request === logRequest && !request.signal.aborted;
  }

  async function inspectTeamRound(view: RoundInspection, row: Round, taskId: string, summary: string, pages?: string[]) {
    const request = logRequest = new AbortController();
    const params = new URLSearchParams({...scope(), view:'round', task_id:taskId, round:String(row.round)});
    if (row.batchCode) params.set('task_case_id',String(row.task_case_id));
    if (pages) {
      if (pages.length) params.set('log_cursor', pages[pages.length-1]);
      view.loadingLogs = true;
      view.logError = '';
      paintInspector();
    }
    try {
      const response = await fetch('/api/team-test-cases?' + params, {signal:request.signal});
      const data: TeamRound = await response.json();
      if (!currentInspection(view, request)) return;
      if (!response.ok) throw new Error(data.error || '读取本轮回执失败');
      if (row.batchCode && (data.case_code!==row.batchCode || data.round.task_case_id!==row.task_case_id ||
          data.round.round!==row.round || data.round.job_id!==row.job_id) ||
          data.round.round !== undefined && data.round.round !== row.round) throw new Error('回执与所选轮次不匹配');
      if (pages && view.evidence) {
        if (data.round.round !== row.round || data.next_log_cursor && pages.includes(data.next_log_cursor))
          throw new Error('回执与所选轮次不匹配');
        view.logPages = pages;
        view.evidence = {...view.evidence, logs:data.logs, next_log_cursor:data.next_log_cursor};
        return;
      }
      const channels = [...new Set((data.commands || []).filter(step => step.round === row.round)
        .map(step => ({'serial-command':'UART 串口','ssh-command':'SSH','adb-command':'ADB'}[step.kind])))];
      view.note = [row.batchCode, summary, '计划 ' + view.platformTaskId,
        data.execution_mode === 'ai_visual' ? '图形用例 · 远程桌面' :
          channels.length ? '本轮命令通道 · ' + channels.join('、') : '没有匹配的本轮命令回执',
        data.round.started_at, data.round.ended_at].filter(Boolean).join(' · ');
      view.evidence = data;
      paintInspector();
    } catch (error) {
      if (!currentInspection(view, request)) return;
      if (pages) {
        view.logError = taskError(error).message;
        return;
      }
      view.note = taskError(error).message;
      view.retry = true;
      paintInspector();
    } finally {
      if (request === logRequest) {
        logRequest = null;
        if (pages && view === inspection) {
          view.loadingLogs = false;
          paintInspector();
        }
      }
    }
  }

  async function inspectRound(row?: Round | null, retry = false) {
    round = row || undefined;
    if (archived?.round.round !== row?.round) archived = undefined;
    const result = task?.result || {};
    const verified = archived?.serial_artifact;
    const id = archived ? verified?.artifact_id
      : row?.serial_artifact_id || (row?.serial_size ? result.serial_artifact_id : '');
    const signature = JSON.stringify([task?.id, row, id, active(), archived?.serial_error, result.serial_artifact_error]);
    if (!retry && inspection?.signature === signature) return;
    const view: RoundInspection = {row:row || undefined, signature, note:''};
    paintRounds();
    if (!row || !task) {
      view.note = active() ? '等待首轮结果' : '暂无可查看的轮次';
      resetInspector(view);
      return;
    }
    const taskId = task.id;
    const logVerified = result.source === 'titanx' && row.status === 'passed' && row.status_source === 'round_log';
    const summary = [roundStates[row.status], logVerified && '已核对 TitanX 本轮日志', row.reason].filter(Boolean).join(' · ');
    view.commands = (row.command_results || []).map(step =>
      '命令 ' + step.index + ' ' + (roundStates[step.status] || '未执行')
      + (step.expected_matched === true ? '（匹配串口）' : ''));
    if (row.failed_expected) view.commands.push('预期串口输出 · ' + row.failed_expected);
    if (result.source === 'titanx') {
      view.team = true;
      view.platformTaskId = result.platform_task_id;
      view.note = '正在读取本轮回执…';
      resetInspector(view);
      return inspectTeamRound(view, row, taskId, summary);
    }
    if (!id) {
      const missing = archived?.serial_error || row.serial_artifact_error || result.serial_artifact_error
        || (active() && row.serial_size ? '本次任务结束后可查看串口归档。' : '这轮没有保存串口日志。');
      view.note = [summary, missing].filter(Boolean).join(' · ');
      resetInspector(view);
      return;
    }
    view.download = {url:artifactURL(id), label:row.serial_artifact_id ? '下载本轮串口' : '下载本次串口'};
    view.note = '正在读取本轮串口…';
    resetInspector(view);
    const request = logRequest = new AbortController();
    const options: RequestInit = {signal:request.signal};
    if (!row.serial_artifact_id) {
      const offset = verified?.offset ?? row.serial_offset ?? 0;
      const size = verified?.size ?? row.serial_size ?? 0;
      options.headers = {Range:'bytes=' + offset + '-' + (offset + size - 1)};
    }
    try {
      const response = await fetch(view.download.url, options);
      if (!response.ok || options.headers && response.status !== 206) throw new Error('串口日志暂不可用或已过期。');
      const raw = await response.text();
      if (!currentInspection(view, request)) return;
      const prefix = 'DECKLAB-CASE ' + taskId + ' ' + row.round + ' ';
      const preview = raw.replace(/\r\n/g,'\n').replace(/\x1b\[[0-?]*[ -/]*[@-~]/g,'')
        .split('\n').map(line => line.startsWith(prefix) ? line.slice(prefix.length) : line).join('\n').trimStart();
      view.serial = {raw, preview};
      view.note = [summary, row.serial_lines ? row.serial_lines + ' 行' : '',
        row.serial_incomplete ? '串口记录有缺口' : ''].filter(Boolean).join(' · ');
      paintInspector();
    } catch (error) {
      if (!currentInspection(view, request)) return;
      view.note = taskError(error).message;
      paintInspector();
    } finally {
      if (request === logRequest) logRequest = null;
    }
  }
  async function findRound(number: number, signal: AbortSignal) {
    if (!task?.result?.report_artifact_id) return null;
    const {id} = task;
    const board = scope();
    const query = new URLSearchParams({...board, view:'round', task_id:id, round:String(number)});
    const response = await fetch('/api/board-test-cases?' + query, {signal, cache:'no-store'});
    const evidence: LocalRoundEvidence & {error?: string} = await response.json();
    if (response.status === 404 && evidence.error === '该任务尚无此轮回执') return null;
    if (!response.ok) throw new Error(evidence.error || '轮次记录暂不可用或已过期。');
    if (evidence.task_id !== id || evidence.serial !== board.serial || evidence.round?.round !== number) {
      throw new Error('回执与所选轮次不匹配');
    }
    return evidence;
  }

  async function jump(number: number) {
    if (!Number.isSafeInteger(number) || number < 1 || !task) return;
    const recent = recentRounds(task.result || {}).find(row => row.round === number);
    if (recent) { inspectRound(recent); return; }
    const view: RoundInspection = {row:round, signature:inspection?.signature, team:inspection?.team, note:'正在查找轮次…'};
    resetInspector(view);
    const request = logRequest = new AbortController();
    try {
      const evidence = await findRound(number, request.signal);
      if (!currentInspection(view, request)) return;
      if (evidence) {
        archived = evidence;
        void inspectRound(evidence.round, true);
      } else {
        view.note = '没有找到这一轮。';
        paintInspector();
      }
    } catch(error) {
      if (!currentInspection(view, request)) return;
      view.note = taskError(error).message;
      paintInspector();
    } finally {
      if (request === logRequest) logRequest = null;
    }
  }

  paintInspector();
  return {clear, render, jump};
}
