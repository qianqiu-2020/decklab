import type {Step,Summary} from './case-plan-model';

// Only the approved ten-step definition uses the Pinyin input receipts.
export const pinyin={project:'Debian',id:'TX-4990',code:'DEBIAN_OS_DEBIAN_FCITX_0001',
  sha256:'ea7666cfa6073c6a6d5fc775eb9e91eef6bd9bc90a618558ce4b61529a5e0c83'};
// Reports and saved plans may still reference the original project.
const legacyPinyin={id:'TX-4931',code:'OS_DEBIAN_FCITX_0001',
  sha256:'500a22725e84bbc306efb20a2e4af30edf2c65e11af6df799550a66c47509a7a'};

const versions=[pinyin,legacyPinyin];
export const pinyinReference=(id?:string|null,sha?:string)=>
  versions.some(v=>id===v.id && sha===v.sha256);
export const isPinyin=(id?:string|null,code?:string,sha?:string)=>
  versions.some(v=>id===v.id && code===v.code && sha===v.sha256);

// Hand-written K3 plans may omit the code. The ID and digest trigger a
// capability check, but only a resolved definition can confirm the code.
export const pinyinStep=(step:Step)=>
  step.kind==='visual' && pinyinReference(step.case_id,step.visual_sha256);

export function matchesPinyin(step:Step,row:Summary,code?:string) {
  return pinyinStep(step) && row?.kind==='visual' && row.stage===step.stage &&
    row.case_id===step.case_id && row.visual_sha256===step.visual_sha256 &&
    row.desktop_transport===step.desktop_transport && isPinyin(row.case_id,code,row.visual_sha256) &&
    (step.case_code===undefined ? row.chip!=='K1' && row.release_check===undefined : step.case_code===code);
}

export const pinyinLabel=(confirmed:boolean)=>confirmed===true ? '拼音输入已确认' : '拼音输入未确认';
export const pinyinUnavailable='当前工位无法核验拼音输入，请核对工位版本和用例目录。';
