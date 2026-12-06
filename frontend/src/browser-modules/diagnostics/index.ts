import {boardActions} from './board-actions';
import {create} from './controller';
import {identityAssociation} from './identity-association';
import {probeSettings} from './probe-settings';

const diagnostics = {create};
export {boardActions, diagnostics, identityAssociation, probeSettings};

Object.assign(window, {
  DeckLabBoardActions: boardActions,
  DeckLabDiagnostics: diagnostics,
  DeckLabIdentityAssociation: identityAssociation,
  DeckLabProbeSettings: probeSettings,
});
