type FlashStreamMedium = 'system' | 'nor';

// The Go registry records the reviewed options and the new USB generation together.
interface FlashStreamPreparationReceipt {
  target_id: string;
  target_generation: string;
  serial: string;
  binding_revision: number;
  source_url: string;
  source_sha256: string;
  system_storage: string;
  media: FlashStreamMedium[];
  reset_after: boolean;
  memory_budget: number;
  verify_archive: boolean;
}
