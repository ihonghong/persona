import { secondaryAction, secondaryActionKey, secondaryActions } from '../core/SecondaryPlacements';
import type { SecondaryAction } from '../core/SecondaryPlacements';
import { compactWorkspacePlacementID, ShellPlacements } from '../core/ShellHosts';
import { nativeActionOrder } from '../core/UIPlacementProjection';
import type { UIPlacementFormFactor } from '../core/UIPlacementProjection';
import { Colors } from '../design/Colors';
import { ButtonStyles } from '../design/Controls';
import { Haptics } from '../platform/Haptics';
import { tr } from '../design/Strings';
import { Tokens } from '../design/Tokens';
import { ClientModel } from '../models/ClientModel';
import type { ChatActionEntry } from './SessionReviewMenu';
import { SecondaryMore } from './SecondaryPlacementActions';

const filesID = 'core/files.workspace-browser';
const gitID = 'core/files.workspace-git';

export function compactWorkspaceMenu(shell: ShellPlacements, items: ChatActionEntry[]): ChatActionEntry[] {
  if (!items.some((item: ChatActionEntry) => !!compactWorkspacePlacementID(item.identity || ''))) return items;
  const layout = shell.workspaceTabs;
  const visible = items.filter((item: ChatActionEntry) => {
    const id = compactWorkspacePlacementID(item.identity || '');
    return !id || layout.visibility.get(id) === 'more';
  });
  const managed = visible.map((item: ChatActionEntry) => compactWorkspacePlacementID(item.identity || '')).filter((id: string) => !!id);
  const order = nativeActionOrder(managed, layout);
  let index = 0;
  return visible.map((item: ChatActionEntry) => {
    if (!compactWorkspacePlacementID(item.identity || '')) return item;
    const id = order[index++];
    return visible.find((candidate: ChatActionEntry) => compactWorkspacePlacementID(candidate.identity || '') === id)!;
  });
}

@ComponentV2
export struct WorkspacePlacementTabs {
  @Require @Param model: ClientModel;
  @Require @Param formFactor: UIPlacementFormFactor;
  @Require @Param selectedTab: number;
  @Param compact: boolean = false;
  @Param style: 'workbench' | 'detached' | 'title' = 'workbench';
  @Event onSelect: (tab: number) => void = (_tab: number) => {};

  private get target(): string {
    return this.model.scope() + ':' + String(this.model.connectionGeneration()) + ':' + this.model.target();
  }

  private tabFor(id: string): number { return id === filesID ? 0 : id === gitID ? 1 : 2; }

  private fileTabs(position: 'pinned' | 'more'): SecondaryAction[] {
    const layout = new ShellPlacements(this.model.publicPlacementRead, this.formFactor).workspaceTabs;
    return secondaryActions(layout, position, [
      secondaryAction(filesID, tr('files'), true, this.target, this.selectedTab === 0),
      secondaryAction(gitID, tr('git'), true, this.target, this.selectedTab === 1),
    ]);
  }

  @Computed get pinnedTabs(): SecondaryAction[] {
    const items = this.fileTabs('pinned');
    if (this.style !== 'title') items.push(secondaryAction('terminal', tr('terminal'), true, this.target, this.selectedTab === 2));
    return items;
  }

  @Computed get moreTabs(): SecondaryAction[] { return this.style === 'title' ? [] : this.fileTabs('more'); }

  private select(item: SecondaryAction, position: 'pinned' | 'more'): void {
    const items = position === 'pinned' ? this.pinnedTabs : this.moreTabs;
    if (!items.some((current: SecondaryAction) => current.id === item.id && current.identity === item.identity)) return;
    Haptics.selection();
    this.onSelect(this.tabFor(item.id));
  }

  build() {
    if (this.pinnedTabs.length > 0 || this.moreTabs.length > 0) {
      Row({ space: Tokens.spaceSm }) {
        ForEach(this.pinnedTabs, (item: SecondaryAction) => {
          Button({ type: ButtonType.Capsule }) {
            Text(item.label)
              .fontSize(Tokens.typeSize('label', this.compact))
              .minFontScale(Tokens.typeMinScale('label')).maxFontScale(Tokens.typeMaxScale('label'))
              .fontWeight(item.selected ? FontWeight.Bold : FontWeight.Medium)
              .fontColor(item.selected ? Colors.link : Colors.secondary)
              .maxLines(1).textOverflow({ overflow: TextOverflow.Ellipsis })
          }
          .constraintSize({ minHeight: this.style === 'workbench' ? 28 : 30 })
          .padding(this.style === 'workbench' ? { left: 10, right: 10, top: 5, bottom: 5 } :
            { left: Tokens.spaceM, right: Tokens.spaceM, top: Tokens.spaceXs, bottom: Tokens.spaceXs })
          .responseRegion(this.style === 'workbench' ? { x: 0, y: -8, width: '100%', height: Tokens.controlBar } : ButtonStyles.barTouchRegion(30))
          .backgroundColor(item.selected ? this.style === 'workbench' ? Colors.needsWash : Colors.selection : Colors.control)
          .accessibilitySelected(item.selected === true)
          .onClick(() => this.select(item, 'pinned'))
          .id(this.style === 'workbench' ? 'fold.workbench.code.' + (item.id === filesID ? 'files' : item.id === gitID ? 'git' : 'terminal') :
            this.style === 'detached' ? 'workstation.code.tab.' + String(this.tabFor(item.id)) : 'session.workspace.tab.' + String(this.tabFor(item.id)))
        }, (item: SecondaryAction) => secondaryActionKey(item) + ':' + this.style + ':' + String(this.compact))
        SecondaryMore({ items: this.moreTabs, run: (item: SecondaryAction) => this.select(item, 'more') })
      }
    }
  }
}
