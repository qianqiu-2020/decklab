import type {Entry} from './team-catalogue';
import type {BoardTask} from './run-model';

const {h} = window.preact;

export function Route({where, via}: {where:string; via:string}) {
  return h('dl',{class:'case-route'},
    h('div',null,h('dt',null,'执行位置'),h('dd',null,where)),
    h('div',null,h('dt',null,'通路'),h('dd',null,via)));
}

export function LocalRoute({ports = false}: {ports?:boolean}) {
  return h(Route,{where:ports ? '板端 · 当前 Shell 用户' : '板端 · root',
    via:ports ? '上位机通过串口逐步下发并读取结果' : '上位机通过 ADB 下发，串口回收结果'});
}

export function executionSite(target?:string) {
  return target === 'desktop' ? '上位机 · 图形执行器' : target === 'pc' ? '上位机 · Shell' :
    target === 'board' ? '板端 · Shell' : '未记录执行位置';
}

export function TeamRoute({item}: {item:Entry}) {
  if (item.execution_mode === 'ai_visual')
    return h(Route,{where:'上位机 · 图形执行器',via:'远程桌面操作板卡'});
  if (item.target === 'pc') {
    const channels = (item.script_channels || []).map(value => value === 'serial' ? '串口' : value.toUpperCase());
    return h(Route,{where:executionSite(item.target),via:channels.length ? '脚本指定 ' + channels.join('、') + '，实际通路见逐轮回执' : '由脚本选择，执行后查看回执'});
  }
  if (item.target === 'board') return h(Route,{where:executionSite(item.target),via:'TitanX 可通过 SSH、ADB 或串口下发，实际通路见逐轮回执'});
  if (item.automated && !item.personal) return h(Route,{where:'由 TitanX 调度',via:'见计划执行详情'});
  return null;
}

export function ReceiptRoute({task}: {task:BoardTask}) {
  const result = task.result;
  if (result?.execution_mode === 'ai_visual')
    return h(Route,{where:'上位机 · 图形执行器',via:'远程桌面操作板卡'});
  if (result?.source === 'titanx' || task.kind === 'team-plan') {
    const batch=result?.cases;
    const target=batch?.length && batch.every(m=>m.target==='board') ? 'board' : result?.target;
    return h(Route,{where:executionSite(target),via:'查看每轮的命令回执'});
  }
  return h(LocalRoute,{ports:task.kind === 'serial-command'});
}
