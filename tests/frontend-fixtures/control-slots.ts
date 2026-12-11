import {createControlSlots} from '../../frontend/src/browser-modules/control-slots';
import * as diagnosis from '../../frontend/src/browser-modules/control-slots/diagnosis';

Object.assign(window, {
  DeckLabControlSlots: createControlSlots(window, () => window.dispatchEvent(new Event('decklab-wiring-saved'))),
  DeckLabWiringDiagnosis: {
    diagnosisText: diagnosis.diagnosisText,
    stepText: diagnosis.stepText,
    statusText: diagnosis.statusText,
    severityText: diagnosis.severityText,
    actionText: diagnosis.actionText,
    orderedChecks: diagnosis.orderedChecks,
    steps: diagnosis.DIAGNOSIS_STEPS,
  },
});
