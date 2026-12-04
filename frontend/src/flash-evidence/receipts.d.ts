// Task details are filled in as the collector admits, prepares and runs an operation.
interface FlashDraftReceipt {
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
  size?: number;
  label?: string;
}

interface FlashInspectionDiskReceipt {
  id: string;
  size?: number;
  physical_device?: string;
  capacity_source?: string;
  capacity_verified?: boolean;
}

interface FlashStorageInventoryReceipt {
  storages: FlashInspectionDiskReceipt[];
  boot_priority_editable?: boolean;
  default_storage?: string;
  priority_source?: string;
}

interface FlashInspectionReceipt {
  layout_digest?: string;
  storages?: FlashInspectionDiskReceipt[];
}

interface FlashWriteScopeReceipt {
  storage?: string;
  component?: string;
  partition?: string;
  target?: string;
  kind?: string;
  offset?: number;
  size?: number;
  write_size?: number;
  sha256?: string;
}

interface FlashPlanReceipt extends FlashDraftReceipt, FlashWorkspacePlan {
  target_id?: string;
  target_generation?: string;
  binding_revision?: number;
  layout_digest?: string;
  writes?: FlashWriteScopeReceipt[];
  storage_layouts?: FlashInspectionDiskReceipt[];
  physical_storage?: string;
  skip_ec?: boolean;
  ec?: {state?: string; version_text?: string};
  write_layout?: boolean;
  components?: (FlashPlanArtifactReceipt | {id?: undefined; name?: string; label?: string})[];
  catalogue?: {format?: string; name?: string; selected?: boolean}[];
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
  artifact?: {id?: string; name?: string; sha256?: string; size?: number};
}

interface FlashTaskDetailsReceipt extends NonNullable<FlashWorkspaceTaskView['flash']> {
  request_id?: string;
  request_serial?: string;
  phase?: string;
  attempt_id?: string;
  target_id?: string;
  target_generation?: string;
  prepared_target_generation?: string;
  native_priority?: string;
  bootrom_preview?: boolean;
  bootrom_workspace?: boolean;
  prepared_loader_observed?: boolean;
  dispatch_issued?: boolean;
  prepared_stream_from?: string;
  native_execute?: string;
  include_versions?: boolean;
  storage_inventory_only?: boolean;
  k1_nor_only?: boolean;
  confirmation_mode?: string;
  layout_digest?: string;
  nor_before?: FlashTaskBackupReceipt;
  nor_after?: FlashTaskBackupReceipt;
  source_url?: string;
  source_sha256?: string;
  selection_deadline?: number;
  builtin_layout?: {choices?: object[]};
  configuration?: object;
  plan?: FlashPlanReceipt;
  prepared_plan?: FlashPlanReceipt;
  inspection?: FlashInspectionReceipt;
  write_inspection?: FlashInspectionReceipt;
  payload_candidates?: {storage?: string; partition?: string; artifact_id?: string}[];
  preview_intent?: FlashDraftReceipt;
  preview_source?: FlashPlanArtifactReceipt;
  preview_firmware?: FlashPlanArtifactReceipt;
  preview_progress?: FlashPreviewProgressReceipt;
  storage_inventory?: FlashStorageInventoryReceipt;
}

interface FlashTaskReceipt extends FlashWorkspaceTaskView {
  kind: string;
  request_id?: string;
  error?: string;
  created?: number;
  updated?: number;
  started?: number;
  board_targets?: string[];
  progress?: FlashTaskProgressReceipt;
  result?: FlashPreviewReceipt & NonNullable<FlashWorkspaceTaskView['result']> & {target_generation?: string; write_result?: string};
  flash?: FlashTaskDetailsReceipt;
  flash_targets?: {target_id?: string; generation?: string; target_generation?: string}[];
}
