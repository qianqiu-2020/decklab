import {sshRestorePhases} from '../../tasks/ssh-restore';

export const flashPhaseLabels: Record<string, string> = {
  ...sshRestorePhases,
  'checking-upload':'核对上传文件 SHA-256', 'checking-image-sha256':'核对镜像 SHA-256',
  'expanding-image':'解压镜像（压缩包读取）', 'checking-payloads':'核对包内载荷', 'checking-layout':'核对现场布局',
  'reading-payload-metadata':'读取分区文件系统信息', 'sealing-preview':'DeckLab 保存预览',
  'reading-nor':'读取整片 NOR', 'checking-nor-baseline':'检查备份后板上内容是否变化',
  'checking-image':'核对写入计划与载荷', verifying:'回读校验', 'verifying-nor':'回读整片 NOR 并校验',
  'verifying-system':'回读所选系统盘分区', writing:'整体写入', resetting:'刷写完成，正在复位', 'preparing-loader':'加载临时刷机器',
  prepare:'准备临时刷机器', calibrating:'实测刷写参数', 'awaiting-selection':'等候核对写入范围', 'writing-nor':'写入 NOR',
  'streaming-image':'压缩包读取', 'reading-zip-directory':'读取 ZIP 目录', 'reading-archive-checksum':'读取镜像摘要',
  'writing-gpt':'写入系统盘分区表', 'image-ready':'镜像已准备', 'ramboot-identify':'核对板型与内存', 'ramboot-prepare':'准备临时内存镜像',
  'ramboot-transfer':'传送并核验内存载荷', 'ramboot-handoff':'交接给临时系统', 'reading-system-layout':'读取系统盘分区表',
  'reading-system-metadata':'读取系统盘版本信息',
  'boot-priority-pending':'等待核对板卡与启动介质', 'writing-boot-priority':'正在保存 EEPROM…',
  'boot-priority-completed':'已回读校验，下次启动生效。', 'boot-priority-recovery':'启动介质修改结果待确认',
  'boot-priority-cancelled':'已取消启动介质修改', 'boot-priority-failed':'启动介质修改失败',
};
