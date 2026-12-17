import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import test from 'node:test';

const scripts = fileURLToPath(new URL('../scripts/', import.meta.url));
const python = (args, input) => execFileSync('python3', ['-IB', ...args], { cwd: scripts, encoding: 'utf8', input });

function check(path, current, before = '') {
  return JSON.parse(python(['-c', `
import json, sys
sys.path.insert(0, '.')
from shell_boundaries import check
path, current, before = json.load(sys.stdin)
print(json.dumps(list(check({path: current}, {path: before}))))
`], JSON.stringify([path, current, before])));
}

test('all production ArkUI imports and shell mounts respect the shared slot catalog', () => {
  assert.match(python(['shell_boundaries.py']), /0 violations/);
});

test('standalone pages, nested components and Core cannot reach shell internals', () => {
  for (const [path, code, target] of [
    ['pages/Report.ets', "import { Conversation as Chat } from '../components/Conversation.ets'", 'Conversation'],
    ['components/report/View.ets', "import type { ComposerChoice } from '../ConversationComposerTools'", 'ConversationComposerTools'],
    ['components/Feature.ets', "import * as Shell from './sub/../SidebarDirectionEntry'", 'SidebarDirectionEntry'],
    ['features/inbox/Entry.ets', "export { AssistantChatTitle as Title } from '../../components/AssistantChatMarks'", 'AssistantChatMarks'],
    ['modules/index.ts', "export * from '../pages/Index'", 'pages/Index'],
    ['components/Feature.ets', "import './ShellHoverDeck'", 'ShellHoverDeck'],
    ['components/Feature.ets', "const overlay = await import(/* lazy */ './ShellOverlayHost')", 'ShellOverlayHost'],
    ['components/Feature.ets', "import { sidebarGroupColor, SidebarConversationGroups as Groups } from './SidebarConversationGroups'", 'SidebarConversationGroups'],
    ['core/Feature.ts', "import { Report } from '../components/Report'", 'Core cannot import UI'],
    ['components/Conversation.ets', "import { conversationActionLayout as raw } from '../core/ConversationPlacements'", 'ShellHosts']
  ]) {
    assert.ok(check(path, code).some(line => line.includes(target)), code);
  }
});

test('new feature imports, extra mounts and inline menu actions cannot publish shell entries', () => {
  const path = 'pages/Index.ets';
  const before = `import { Reports } from '../components/Reports';
    struct Index {
      @Builder destination() { Reports() }
      @Builder sidebarChats() { Text('Chats') }
    }`;
  for (const code of [
    "import { Sales } from '../pages/Sales';",
    "import { Tool } from '../components/Tool';",
    "import * as Tools from '../components/Tool';"
  ]) assert.ok(check(path, code + before, before).length, code);

  const add = snippet => before.replace("Text('Chats')", snippet);
  assert.match(check(path, add('Reports()'), before).join(), /Reports.*sidebarChats/);
  assert.match(check(path, add("Button('Open').onClick(() => this.openReports())"), before).join(), /openReports/);
  assert.match(check('components/ConversationInteractionHost.ets',
    "struct Chips { @Builder chipMenu() { MenuItem({ content: 'New' }).onClick(() => this.newAction()) } }").join(), /newAction/);
});

test('Core contracts, shared helpers, aliases, comments, copy and layout remain free to change', () => {
  assert.deepEqual(check('components/reports/Page.ets', `
    import { ShellPlacements } from '../../core/ShellHosts';
    import { sidebarGroupColor as color } from '../SidebarConversationGroups';
    const header = new ShellPlacements(read, form).header;
    // import '../ShellOverlayHost'
    /* export * from '../../pages/Index' */
    const prose = "import { Conversation } from '../Conversation'";
    const pattern = /import\\(['"]Conversation/;
  `), []);

  const source = `import { Recent } from '../components/Recent';
    struct Index { @Builder sidebarChats() {
      Recent()
      Button('Help').padding(8).onClick(() => this.openHelp())
    } }`;
  const styled = source.replace('{ Recent }', '{ Recent as Latest }').replace('Recent()', 'Latest()')
    .replace("'Help'", "'Get help'").replace('padding(8)', 'padding(12).fontColor(Colors.ink)');
  assert.deepEqual(check('pages/Index.ets', styled, source), []);
  assert.deepEqual(check('pages/Index.ets', styled.replace('Latest()', ''), source), []);
});
