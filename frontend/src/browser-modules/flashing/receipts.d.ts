// Task details are filled in as the collector admits, prepares and runs an operation.
type FlashFirmwareArtifact = import('./evidence/firmware-inputs').FlashFirmwareArtifact;

type FlashImageVerification = import('./evidence/image-inputs').FlashImageVerification;
type FlashFirmwareTable = import('./evidence/catalogue').FlashFirmwareTable;
type FlashWorkspacePlan = import('./evidence/workspace').FlashWorkspacePlan;
type FlashWorkspaceTaskView = import('./evidence/workspace').FlashWorkspaceTaskView;

type FlashCardMode = 'boot-card' | 'production-card';
interface FlashCardDisk {
  media_id: string; id: string; kind: 'sd' | 'usb'; size: number;
  sector_size: number; capacity_verified: boolean; usb_hint?: string;
}
interface FlashCardInventory {
  removable: boolean; read_only: boolean; full_backup: boolean;
  board_serial: string; target_generation: string; media: FlashCardDisk[];
}
interface FlashCardResult {
  mode: FlashCardMode; media: FlashCardDisk; written_bytes?: number; verified_bytes: number;
  board_serial: string; target_generation: string; artifact_sha256: string;
}

interface FlashDraftReceipt {
  media_id?: string;
  mode?: string;
  verify?: FlashImageVerification;
  reset_after?: boolean;
  loader_source?: string;
  artifact_id?: string;
  firmware_table?: string;
  firmware_artifact_id?: string;
  target_storage?: string;
}

interface FlashPlanArtifactReceipt extends FlashFirmwareArtifact {
  sha256?: string;
  size?: number;
  label?: string;
}

interface FlashFilesystemReceipt {type?: string; label?: string; empty?: boolean}
interface FlashVersionFact {source?: string; value: string}
interface FlashKernelReceipt {release: string; build?: string; build_info?: string}
interface FlashPayloadComparisonReceipt {
  phase: string;
  size: number;
  matches?: boolean;
  sha256?: string;
  expected_sha256?: string;
}
interface FlashPayloadFactsReceipt {
  version?: string;
  format?: string;
  version_state?: string;
  versions?: FlashVersionFact[];
  description?: string;
  built_at?: string;
  size?: number;
  filesystem?: FlashFilesystemReceipt;
  sparse?: boolean;
  expanded_size?: number;
  kernels?: FlashKernelReceipt[];
  kernel_modules?: string[];
  boot?: {loader?: string; entries?: string[]; kernel_files?: string[]; efi?: string[]; configs?: string[]};
  partitions?: FlashPartitionReceipt[];
  payload_comparison?: FlashPayloadComparisonReceipt;
  sha256?: string;
  sha256_scope?: string;
}
interface FlashPartitionReceipt {
  name?: string;
  id?: string;
  index?: number;
  offset?: number;
  size?: number;
  remaining?: boolean;
  filesystem?: FlashFilesystemReceipt;
  boot?: FlashPayloadFactsReceipt['boot'];
  kernels?: FlashKernelReceipt[];
  content?: FlashPayloadFactsReceipt;
  versions?: FlashVersionFact[];
  version?: string;
}
interface FlashPayloadMetadataReceipt {
  storage: string;
  partition?: string;
  sha256?: string;
  content: FlashPayloadFactsReceipt;
  board_comparison?: FlashPayloadComparisonReceipt & {backup_id?: string; backup_sha256?: string};
}

interface FlashPayloadCandidate {
  id?: string; artifact_id?: string; name?: string; size?: number; sha256?: string; storage?: string; partition?: string;
}

interface FlashInspectionDiskReceipt {
  id: string;
  media_type?: string;
  label?: string;
  name?: string;
  component?: string;
  size?: number;
  physical_device?: string;
  capacity_source?: string;
  sector_size?: number;
  capacity_verified?: boolean;
  partitions?: FlashPartitionReceipt[];
  error?: string;
}

interface FlashStorageInventoryReceipt extends Partial<FlashCardInventory> {
  storages: FlashInspectionDiskReceipt[];
  inventory_scope?: 'active' | 'physical';
  unresponsive_slots?: string[];
  read_only?: boolean;
  versions_supported?: boolean;
  boot_priority_editable?: boolean;
  default_storage?: string;
  priority_source?: string;
  ec?: {state?: string; version?: string; copy?: string};
}

interface FlashInspectionReceipt {
  layout_digest?: string;
  storages?: FlashInspectionDiskReceipt[];
}

interface FlashWriteScopeReceipt {
  storage?: string;
  storage_id?: string;
  component?: string;
  partition?: string;
  partition_id?: string;
  target?: string;
  kind?: string;
  offset?: number;
  capacity?: number;
  size?: number;
  bytes?: number;
  write_size?: number;
  sha256?: string;
  write_sha256?: string;
}

interface FlashEraseScopeReceipt {
  storage: string;
  component?: string;
  name?: string;
  id?: string;
  offset: number;
  size: number;
}

interface FlashPlanReceipt extends FlashDraftReceipt, FlashWorkspacePlan {
  artifact?: Partial<FlashPlanArtifactReceipt>;
  media?: FlashCardDisk; board_serial?: string; total_bytes?: number; image_type?: string;
  target_id?: string;
  target_generation?: string;
  binding_revision?: number;
  layout_digest?: string;
  writes?: FlashWriteScopeReceipt[];
  erase_ranges?: FlashEraseScopeReceipt[];
  ram_loaders?: {name: string; sha256: string; size: number}[];
  warnings?: string[];
  storage_layouts?: FlashInspectionDiskReceipt[];
  physical_storage?: string;
  skip_ec?: boolean;
  ec?: {state?: string; version_text?: string};
  write_layout?: boolean;
  components?: (FlashPlanArtifactReceipt | {id?: undefined; name?: string; label?: string})[];
  catalogue?: FlashFirmwareTable[];
  payload_metadata?: FlashPayloadMetadataReceipt[];
}

interface FlashPreviewReceipt extends FlashPlanReceipt {
  plan?: FlashPlanReceipt;
  inspection?: FlashInspectionReceipt;
}

interface FlashProgressCounterReceipt {
  phase?: string;
  partition?: string;
  done?: number;
  total?: number;
  bytes_per_second?: number;
  step_started_ms?: number;
}

interface FlashTaskProgressReceipt extends FlashProgressCounterReceipt {
  component?: string;
  storage?: string;
  partition_total?: number;
  partition_done?: number;
  stream?: {read?: FlashProgressCounterReceipt; write?: FlashProgressCounterReceipt};
}

interface FlashPreviewProgressReceipt extends FlashStageProgress, FlashTaskProgressReceipt {}

interface FlashTaskBackupReceipt {
  artifact?: {id?: string; name?: string; sha256?: string; size: number};
  partitions?: FlashPartitionReceipt[];
}

type FlashOperationOutcome = string | {status?: string; message?: string};
interface FlashWriteExtent {offset: number; size: number}
interface FlashWrittenMedium {
  target: string;
  partition_table: string;
  writes?: {partition: string; extents?: FlashWriteExtent[]}[];
}
interface FlashComponentReceipt {
  write_result: string;
  verify_result?: string;
  boot_result?: string;
}
interface FlashRunReceipt {
  component_results?: {nor?: FlashComponentReceipt; system?: FlashComponentReceipt};
  ssh_key_restore?: import('../tasks/model').SshKeyRestore;
  layout_source?: string;
  handoff?: string;
  ram_boot?: {limitations?: string[]};
  ec_result?: FlashOperationOutcome;
  write_result?: FlashOperationOutcome;
  verify_result?: FlashOperationOutcome;
  boot_result?: FlashOperationOutcome;
  media_written?: {system?: FlashWrittenMedium; nor?: FlashWrittenMedium};
  verification_scope?: string;
  readback_bytes?: number;
  verified_bytes?: number;
}

interface FlashTaskDetailsReceipt extends NonNullable<FlashWorkspaceTaskView['flash']>, Omit<FlashRunReceipt, 'write_result'> {
  error_code?: string;
  storage_writes?: string;
  failure?: {state?: string; write_started?: boolean};
  cleanup_confirmed?: boolean;
  recovery_confirmation?: import('../tasks/recovery').Confirmation;
  request_id?: string;
  request_serial?: string;
  plan_id?: string; media_result?: FlashCardResult;
  phase?: string;
  attempt_id?: string;
  target_id?: string;
  target_generation?: string;
  prepared_target_generation?: string;
  native_priority?: string;
  native_prepare?: string;
  resolved_serial?: string;
  source_inventory_task_id?: string;
  boot_priority_change?: {state: string; verify_result?: string};
  bootrom_preview?: boolean;
  bootrom_chip?: string;
  bootrom_workspace?: boolean;
  bootrom_ram_boot?: boolean;
  ram_loader_issued?: boolean;
  prepared_loader_observed?: boolean;
  prepared_system_storage?: string;
  prepared_k1_disk_loader?: boolean;
  stream_options?: {media?: FlashStreamMedium[]};
  dispatch_issued?: boolean;
  prepared_stream_from?: string;
  native_execute?: string;
  include_versions?: boolean;
  storage_inventory_only?: boolean;
  removable?: boolean;
  k1_nor_only?: boolean;
  confirmation_mode?: string;
  layout_digest?: string;
  nor_before?: FlashTaskBackupReceipt;
  nor_after?: FlashTaskBackupReceipt;
  source_url?: string;
  source_sha256?: string;
  selection_deadline?: number;
  builtin_layout?: {system_disk: string; recommended_sha256?: string; choices: {
    name: string; family: 'debian' | 'bianbu' | 'buildroot'; archive_sha256: string}[]};
  media?: FlashStreamMedium[];
  configuration?: NonNullable<FlashCapabilities['flash_configuration']>;
  retain_backup?: boolean;
  selection_request?: {retain_backup?: boolean};
  plan?: FlashPlanReceipt;
  prepared_plan?: FlashPlanReceipt;
  inspection?: FlashInspectionReceipt;
  write_inspection?: FlashInspectionReceipt;
  payload_candidates?: FlashPayloadCandidate[];
  preview_intent?: FlashDraftReceipt;
  preview_source?: FlashPlanArtifactReceipt;
  preview_firmware?: FlashPlanArtifactReceipt;
  preview_progress?: FlashPreviewProgressReceipt;
  storage_inventory?: FlashStorageInventoryReceipt;
}

interface FlashTaskReceipt extends FlashWorkspaceTaskView {
  kind: string;
  outcome?: string;
  actor?: string;
  request_id?: string;
  error?: string;
  created?: number;
  updated?: number;
  started?: number;
  board_targets?: (string | {serial?: string})[];
  progress?: FlashTaskProgressReceipt;
  result?: FlashPreviewReceipt & NonNullable<FlashWorkspaceTaskView['result']> & FlashRunReceipt & {
    cleanup_confirmed?: boolean; storage_writes?: string; media_result?: FlashCardResult;
    target_generation?: string; stream_preparation?: FlashStreamPreparationReceipt;
    recovery_confirmation?: import('../tasks/recovery').Confirmation};
  flash?: FlashTaskDetailsReceipt;
  flash_targets?: {target_id?: string; generation?: string; target_generation?: string}[];
}
