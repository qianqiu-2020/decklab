import {deckLabFlashTaskRecord} from './task-record';
import {deckLabFlashCatalogue} from './catalogue';
import {deckLabFlashControlledDownload} from './controlled-download';
import {deckLabFlashDeviceLaunch} from './device-launch';
import {deckLabFlashEeprom} from './eeprom';
import {deckLabFastbootSequence} from './fastboot-sequence';
import {deckLabFlashFirmwareInputs} from './firmware-inputs';
import {deckLabFlashImageDelete} from './image-delete';
import {deckLabFlashImageInputs} from './image-inputs';
import {deckLabFlashImagePreparation} from './image-preparation';
import {deckLabFlashImageSelection} from './image-selection';
import {deckLabFlashImageTransfer} from './image-transfer';
import {deckLabFlashPackageSource} from './package-source';
import {deckLabFlashPlanPreview} from './plan-preview';
import {deckLabFlashPreviewSubmission} from './preview-submission';
import {deckLabFlashProgress} from './progress';
import {deckLabFlashStorageInventory} from './storage-inventory';
import {deckLabFlashStorageView} from './storage-view';
import {deckLabFlashStreamSource} from './stream-source';
import {deckLabFlashTargetEntry} from './target-entry';
import {deckLabFlashTargets} from './targets';
import {deckLabFlashTaskObservation} from './task-observation';
import {deckLabFlashTaskPresentation} from './task-presentation';
import {deckLabFlashTaskRestore} from './task-restore';
import {deckLabFlashWorkspaceControls} from './workspace-controls';
import {deckLabFlashWorkspaceLifecycle} from './workspace-lifecycle';
import {deckLabFlashWorkspace} from './workspace';
import {deckLabFlashWriteConfirmation} from './write-confirmation';
import {deckLabFlashWriteReview} from './write-review';

/* Register the typed flash controllers together on the existing browser entry. */
export const flashEvidence = {
  ...deckLabFlashTaskRecord,
  ...deckLabFlashStorageView,
  ...deckLabFlashWriteReview,
  ...deckLabFlashCatalogue,
  ...deckLabFlashControlledDownload,
  ...deckLabFlashDeviceLaunch,
  ...deckLabFlashEeprom,
  ...deckLabFastbootSequence,
  ...deckLabFlashFirmwareInputs,
  ...deckLabFlashImageDelete,
  ...deckLabFlashImageInputs,
  ...deckLabFlashImagePreparation,
  ...deckLabFlashImageSelection,
  ...deckLabFlashImageTransfer,
  ...deckLabFlashPackageSource,
  ...deckLabFlashPlanPreview,
  ...deckLabFlashPreviewSubmission,
  ...deckLabFlashProgress,
  ...deckLabFlashStorageInventory,
  ...deckLabFlashStreamSource,
  ...deckLabFlashTargetEntry,
  ...deckLabFlashTargets,
  ...deckLabFlashTaskObservation,
  ...deckLabFlashTaskPresentation,
  ...deckLabFlashTaskRestore,
  ...deckLabFlashWorkspaceControls,
  ...deckLabFlashWorkspaceLifecycle,
  ...deckLabFlashWorkspace,
  ...deckLabFlashWriteConfirmation,
};
Object.assign(window, {DeckLabFlashEvidence:flashEvidence});
