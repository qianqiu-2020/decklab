import {active, createClient, createRequest, errorMessage, stateLabel, taskError} from '../../frontend/src/browser-modules/tasks/client';
import {createCommandReceipt} from '../../frontend/src/browser-modules/tasks/command-receipt';
import {createTaskDrawer} from '../../frontend/src/browser-modules/tasks/drawer';
import {adbRecoverable, confirm as confirmRecovery, confirmAttempt} from '../../frontend/src/browser-modules/tasks/recovery';
import {phaseLabel, fileTransferName, fileTransferRoute, controlTransportLabel, configuredControlRoute,
  taskControlTransport, taskStageTransport, taskTransportRoute, desktopActionLabel} from '../../frontend/src/browser-modules/tasks/presentation';

// Expose the task helpers to tests that drive them without the workbench.
const taskModule = {
  create: createTaskDrawer, createClient, createRequest, createCommandReceipt, adbRecoverable,
  errorMessage, taskError, stateLabel, isActive: active,
  phaseLabel, fileTransferName, fileTransferRoute, configuredControlRoute, controlTransportLabel,
  taskControlTransport, taskStageTransport, taskTransportRoute, desktopActionLabel,
  confirmRecovery, confirmAttempt,
};
Object.assign(window, {DeckLabTasks: taskModule});
