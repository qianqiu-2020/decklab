// One flash page can begin with a station board record or a discovered USB attachment.
interface FlashConsoleLink {
  state?: string;
  serial?: string;
  serial_label?: string;
  usb_serial?: string;
  usb_label?: string;
  reason?: string;
}

interface FlashUSBSelector {
  port_path?: number[];
  vendor_id?: number;
  product_id?: number;
  usb_address?: number;
}

interface FlashTargetSnapshot {
  key?: string;
  connection_id?: string;
  label?: string;
  product?: string;
  serial?: string;
  chip?: string;
  id?: string;
  target_id?: string;
  generation?: string;
  target_generation?: string;
  mode?: string;
  present?: boolean;
  usb?: FlashUSBSelector;
  device?: FlashUSBSelector;
  usb_location?: string | number;
  usb_link_speed?: number | null;
  console_link?: FlashConsoleLink | null;
  stream_flash_extended?: boolean;
  stream_nor_supported?: boolean;
  stream_active_only?: boolean;
  k1_disk_write?: boolean;
  eeprom_identity_supported?: boolean;
  eeprom_identity_write_supported?: boolean;
  custom_fastboot_sequence?: boolean;
  controlled_download_supported?: boolean;
}

interface FlashBoard extends FlashTargetSnapshot {
  card?: {mode: FlashCardMode; selected?: string; inspected?: FlashCardDisk};
  supported?: boolean;
  reason?: string;
  last_verified_serial?: string;
  usb_companion_path?: number[];
  usb_wiring?: {flash?: {state?: string; path?: string}};
  discoveryGeneration?: string;
  pairingIssue?: {generation?: string; hint: string};
  serialIdentity?: string | null;
  observingTask?: boolean;
  recoveryStorage?: string;
  fastDraft?: {refreshing?: boolean; pick?: object};
  fastManualDisks?: boolean;
  fastDiskCheck?: Pick<FlashInspectionDiskReceipt, 'id' | 'size' | 'physical_device'>;
  diskInventory?: FlashStorageInventoryReceipt;
  diskDetails?: FlashStorageInventoryReceipt | null;
  fastInventory?: FlashStorageInventoryReceipt;
  fastInventoryReceipt?: FlashTaskReceipt;
  priorityInventory?: FlashTaskReceipt | null;
}

// Backend data can disappear when a device disconnects or remain unavailable on a board page.
interface FlashTargetStorage {
  id: string;
  physical_device?: string;
  size?: number;
  capacity_verified?: boolean;
  verify?: boolean;
}

interface FlashCapabilityArtifact extends FlashFirmwareArtifact {
  size: number;
  sha256: string;
  serial?: string;
  directory_bytes?: number;
  firmware?: FlashCapabilityArtifact | null;
}

interface FlashCapabilities extends FlashTargetSnapshot {
  removable_media_supported?: boolean;
  removable_media_kinds?: string[];
  removable_media?: FlashCardInventory;
  board_serial?: string;
  binding_revision?: number;
  supported?: boolean;
  reason?: string;
  diagnostic?: string;
  can_prepare_from_image?: boolean;
  preparable?: boolean;
  modes?: string[];
  reset_after_supported?: boolean;
  readback_supported?: boolean;
  verification?: {required?: boolean};
  image_preparation_supported?: boolean;
  loader_sources?: string[];
  stream_flash_supported?: boolean;
  stream_prepare_only?: boolean;
  stream_prefer_usb3?: boolean;
  nor_workspace_supported?: boolean;
  ram_boot_supported?: boolean;
  ram_boot_reason?: string;
  bootrom_preview_supported?: boolean;
  storage_inventory_only?: boolean;
  storage_inventory_supported?: boolean;
  storage_inventory_versions_supported?: boolean;
  storage_inventory_scope?: 'active' | 'physical';
  storage_inventory_preferred?: boolean;
  storages?: FlashTargetStorage[];
  artifacts?: FlashCapabilityArtifact[];
  flash_configuration?: {tuning?: {write_bps?: number}; system_disk?: string} | null;
}

// Older collectors return the capability fields at the top level.
interface FlashTargetProbe extends FlashCapabilities {
  target?: FlashBoard;
  capabilities?: FlashCapabilities;
}

interface FlashTargetPickerView {
  board: FlashBoard | null;
  pageBoard: FlashBoard | null;
  discovered: FlashBoard[];
  manual: boolean;
  linked: boolean;
  chip?: string;
  loaderSpeed: number | null;
  ram: boolean;
  busy: boolean;
  preparing: boolean;
  locked: boolean;
  canDiscover: boolean;
  offerBinding: boolean;
  bindLocked: boolean;
}
