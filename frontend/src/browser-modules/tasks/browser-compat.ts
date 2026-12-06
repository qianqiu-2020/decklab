import {active, createClient, createRequest, errorMessage, stateLabel, taskError} from './client';
import {createCommandReceipt} from './command-receipt';
import {createTaskDrawer} from './drawer';
import {adbRecoverable, confirm as confirmRecovery, confirmAttempt} from './recovery';
import {phaseLabel, fileTransferName, fileTransferRoute, controlTransportLabel, configuredControlRoute,
  taskControlTransport, taskStageTransport, taskTransportRoute, desktopActionLabel} from './presentation';

// This entry point remains available to pages and tools loading the standalone task script.
const taskModule = {
  create: createTaskDrawer, createClient, createRequest, createCommandReceipt, adbRecoverable,
  errorMessage, taskError, stateLabel, isActive: active,
  phaseLabel, fileTransferName, fileTransferRoute, configuredControlRoute, controlTransportLabel,
  taskControlTransport, taskStageTransport, taskTransportRoute, desktopActionLabel,
  confirmRecovery, confirmAttempt,
};
Object.assign(window, {DeckLabTasks: taskModule});
