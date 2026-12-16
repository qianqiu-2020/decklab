import type {Case} from './local-definition';
import type {VisualCase} from './visual-runs';
import type {Draft} from './team-author-model';

export type Template = Pick<Draft,'name'|'steps'|'mode'>;

// Bring over the displayed definition only. Local scripts, account settings,
// input permissions and run history are never submitted as execution policy.
export function templates(local:Case[], visual:VisualCase[]):Template[] {
  const choices:Template[] = [];
  for (const item of local) {
    if (item.kind === 'shell' && item.commands?.length) {
      choices.push({name:item.name,mode:'board',steps:item.commands.map(pair => ({
        command:pair.command || '',
        expected:pair.expected ? '退出码为 0，串口输出包含「' + pair.expected + '」' : '退出码为 0',
      }))});
    } else if (item.step_pairs?.length) {
      choices.push({name:item.name,mode:'pc',steps:item.step_pairs.map(({command,expected}) =>
        ({command:command || '',expected:expected || ''}))});
    }
  }
  for (const item of visual) {
    const steps = item.step_pairs?.length ? item.step_pairs : [{command:item.steps,expected:item.assertion}];
    choices.push({name:item.title,mode:'ai_visual',steps:steps.map(({command,expected}) => ({command,expected}))});
  }
  return choices;
}
