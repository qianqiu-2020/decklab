import type {SerialStep} from './model';

export function SerialSteps({steps,unconfirmed}:{steps:SerialStep[]; unconfirmed:boolean}) {
  const {h} = window.preact;
  return h('ol',{class:'serial-case-steps'},steps.map((step,i) => {
    const observed = typeof step.exit_code === 'number';
    const label = observed ? '退出码 ' + step.exit_code : !step.started_at ? '未执行' : unconfirmed ? '结果待核实' : '执行中';
    return h('li',{key:i},
      h('div',{class:'ta-state'},h('strong',null,'步骤 ',i+1),h('span',null,label)),
      h('pre',{'data-i18n-ignore':''},step.command),
      step.expected && h('p',null,'预期输出 ',h('code',{'data-i18n-ignore':''},step.expected),
        observed && (step.expected_matched ? ' · 已找到' : ' · 未找到')),
      observed && h('pre',{'data-i18n-ignore':''},step.stdout || '（无输出）'),
      !!step.stdout_truncated_bytes && h('p',null,'另有 ',step.stdout_truncated_bytes,' 字节，请查看原串口记录。'));
  }));
}
