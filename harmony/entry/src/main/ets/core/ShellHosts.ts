import { conversationActionLayout, conversationHeaderLayout, NEW_CHAT_PLACEMENT } from './ConversationPlacements';
import type { ConversationHeaderLayout } from './ConversationPlacements';
import { secondaryPlacementLayout } from './SecondaryPlacements';
import type { NativePlacementActions, UIPlacementFormFactor } from './UIPlacementProjection';
import type { UIPlacementRead } from './UIPlacementsLegacyCompat';

// Row decoration and compact workspace identities already have single-purpose contracts.
export { compactWorkspacePlacementID, showDirectionBadges } from './SecondaryPlacements';

// One owner's accepted read and window. ArkUI computes only the surfaces a host uses.
// The master list and a destination can belong to different owners.
export class ShellPlacements {
  private readonly read: UIPlacementRead | undefined;
  private readonly form: UIPlacementFormFactor;

  constructor(read: UIPlacementRead | undefined, form: UIPlacementFormFactor) {
    this.read = read;
    this.form = form;
  }

  get header(): ConversationHeaderLayout {
    return conversationHeaderLayout(this.read, this.form);
  }

  get newChatInTitle(): boolean {
    return this.header.visibility.get(NEW_CHAT_PLACEMENT) === 'pinned';
  }

  get newAgentInTitle(): boolean {
    return secondaryPlacementLayout(this.read, this.form, 'agentDirectory')
      .visibility.get('core/agents.directory-new-agent') === 'pinned';
  }

  get workspaceTabs(): NativePlacementActions {
    return secondaryPlacementLayout(this.read, this.form, 'workspaceTabs');
  }

  messages(hiddenTools: readonly string[]): NativePlacementActions {
    return conversationActionLayout(this.read, this.form, 'messages', hiddenTools);
  }

  composer(hiddenTools: readonly string[]): NativePlacementActions {
    return conversationActionLayout(this.read, this.form, 'composer', hiddenTools);
  }
}

// Both ordinary and folded layouts give the pending card the same home.
// Send, stop, transcript retry and queue recovery also stay outside optional placements.
export type DecisionHost = 'agent' | 'assistant' | 'none';

export function decisionHost(pending: boolean, viewingHistory: boolean, session: boolean): DecisionHost {
  if (!pending || viewingHistory) return 'none';
  return session ? 'agent' : 'assistant';
}
