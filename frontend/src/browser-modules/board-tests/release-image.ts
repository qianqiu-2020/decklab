import {diskMedia} from '../flashing/evidence/storage-inventory';
import {details,firmwareItem,unknownChip,unknownVariant,type Picker,type StoreImage} from '../image-store/model';
import type {Image,Step} from './case-plan-model';

export type SystemSource='current'|'previous'|'daily'|'version'|'prepared';
export type ImagePicker=(select:((item:StoreImage)=>void)|null,options:Picker)=>void;
export const needsFlash=(source:SystemSource)=>source==='daily'||source==='version'||source==='prepared';
export const flashDefaults=():Step=>({kind:'flash',skip_ec:true,verify:'required'});

export function preparedImages(items:Image[]) {
  return items.filter(item=>item.state==='ready' && item.preparation_task?.state==='completed' && !item.preparation_task.flash?.recovery_required);
}

// Only filter recognizable conflicts in custom file names. The station
// still validates the sealed package contents and the actual target.
export function compatibleImage(item:Image,chip:string,firmware=false) {
  const info=details(item);
  if (info.chip!==unknownChip && info.chip!==chip || !['other','debian'].includes(info.os)) return false;
  const explicitFirmware=firmwareItem({name:item.name,kind:'package'}) || /(?:^|[-_])(?:spi[-_]?)?nor(?:[-_.]|$)/i.test(item.name);
  return firmware ? explicitFirmware || info.os==='other' && info.variant===unknownVariant : !explicitFirmware;
}

// A file name is useful for browsing, never sufficient for binding a plan.
// Match both the selected download and its current, board-visible sealed copy.
export function checkedDownloads(item:StoreImage,available:Image[]) {
  const match=(download:StoreImage)=>{
    const hits=available.filter(f=>f.id===download.id && f.name===download.name && f.sha256===download.sha256 &&
      /^[0-9a-f]{24}$/.test(f.id) && /^[0-9a-f]{64}$/.test(f.sha256));
    if (hits.length!==1) throw new Error('镜像尚未准备好或已变化，请核对控制机的镜像任务。');
    return hits[0];
  };
  const os=match(item),fw=item.firmware && match(item.firmware);
  if (fw && (fw.id===os.id || fw.sha256===os.sha256)) throw new Error('系统和固件不能使用同一个文件。');
  return {os,fw};
}

export function diskChoices(chip?:string) {
  const types=chip==='K1' ? ['mmc','nvme','usb'] : ['scsi','mmc','nvme','usb'];
  return types.flatMap(type=>[0,1,2,3].map(n=>[type+':'+n,diskMedia[type]+' · '+type+':'+n]));
}

export function verifiedFlash(step:Step,items:Image[],chip?:string) {
  const os=items.find(i=>i.id===step.artifact_id),fw=items.find(i=>i.id===step.firmware_artifact_id);
  if (!os || !step.target_storage || step.firmware_artifact_id && (!fw || fw.sha256===os.sha256) ||
      chip && (!compatibleImage(os,chip) || fw && !compatibleImage(fw,chip,true) || !diskChoices(chip).some(([id])=>id===step.target_storage)))
    throw new Error('请核对系统镜像、可选固件和要覆盖的物理盘。');
  return {...step};
}
