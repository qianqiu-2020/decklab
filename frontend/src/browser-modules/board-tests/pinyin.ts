import type {Step,Summary} from './case-plan-model';

// Only the approved ten-step definition uses the Pinyin input receipts.
export const pinyin={id:'TX-4931',code:'OS_DEBIAN_FCITX_0001',
  sha256:'500a22725e84bbc306efb20a2e4af30edf2c65e11af6df799550a66c47509a7a'};

export const pinyinReference=(id?:string|null,sha?:string)=>id===pinyin.id && sha===pinyin.sha256;
export const isPinyin=(id?:string|null,code?:string,sha?:string)=>
  pinyinReference(id,sha) && code===pinyin.code;

// Hand-written K3 plans may omit the code. The ID and digest trigger a
// capability check, but only a resolved definition can confirm the code.
export const pinyinStep=(step:Step)=>
  step.kind==='visual' && pinyinReference(step.case_id,step.visual_sha256);

export function matchesPinyin(step:Step,row:Summary,code?:string) {
  return pinyinStep(step) && row?.kind==='visual' && row.stage===step.stage &&
    row.desktop_transport===step.desktop_transport && isPinyin(row.case_id,code,row.visual_sha256) &&
    (step.case_code===undefined ? row.chip!=='K1' && row.release_check===undefined : step.case_code===code);
}

export const pinyinLabel=(confirmed:boolean)=>confirmed===true ? '拼音输入已确认' : '拼音输入未确认';
export const pinyinUnavailable='当前工位无法核验拼音输入，请核对工位版本和用例目录。';
