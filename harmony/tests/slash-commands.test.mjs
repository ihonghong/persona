import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import {
  allSlashCommands, canClearSession, matchingSlashCommands, typedLocalCommand
} from '../entry/src/main/ets/core/SlashCommands.ts';

// The HarmonyOS composer's "/" list follows the web's (web/src/lib/composer-commands.ts agentCommands).
const claudePane = {
  agent: 'claude', pane_id: 'p1', capabilities: { send: true, terminal: true, modes: true }
};
const ctx = (over = {}) => ({
  assistant: false, assistantPicker: false, session: true, features: ['session_clear'], canAskSide: true,
  permissions: true, data: claudePane, state: 'idle', machineOnline: true, machineClear: 'supported', ...over
});
const names = (c) => allSlashCommands(c).map((cmd) => cmd.name);

test('an idle Claude Code terminal offers the web palette\'s commands', () => {
  assert.deepEqual(names(ctx()), ['/model', '/btw', '/compact', '/context', '/permissions', '/loop', '/clear']);
});

test('/compact, /context and /loop go into the box as the Agent\'s own words', () => {
  const byName = Object.fromEntries(allSlashCommands(ctx()).map((cmd) => [cmd.name, cmd]));
  assert.equal(byName['/compact'].action, 'insert');
  assert.equal(byName['/compact'].text, '/compact');
  assert.equal(byName['/context'].text, '/context');
  assert.equal(byName['/loop'].text, '/loop ');
  assert.equal(byName['/permissions'].action, 'permissions');
  assert.equal(byName['/clear'].action, 'clear');
});

test('/clear is offered only for an idle terminal Agent on a computer that supports it', () => {
  assert.equal(canClearSession(ctx()), true);
  assert.equal(canClearSession(ctx({ state: 'working' })), false);
  assert.equal(canClearSession(ctx({ state: 'needs_you' })), false);
  assert.equal(canClearSession(ctx({ machineOnline: false })), false);
  assert.equal(canClearSession(ctx({ machineClear: 'unsupported' })), false);
  assert.equal(canClearSession(ctx({ machineClear: '' })), true, 'an older hub omits the machine field');
  assert.equal(canClearSession(ctx({ features: [] })), false);
  assert.equal(canClearSession(ctx({ data: { ...claudePane, pane_id: '' } })), false);
  assert.equal(canClearSession(ctx({ data: { ...claudePane, agent: 'gemini' } })), false);
  assert.equal(canClearSession(ctx({ data: { ...claudePane, source_kind: 'runtime' } })), false);
});

test('a typed /clear goes through the confirmed clear even while the Agent works, so it never reaches the terminal', () => {
  assert.equal(typedLocalCommand(ctx({ state: 'working' }), ' /clear ')?.action, 'clear');
  assert.equal(typedLocalCommand(ctx({ features: [] }), '/clear'), undefined, 'without the hub feature it is sent as before');
  assert.equal(typedLocalCommand(ctx(), '/permissions')?.action, 'permissions');
  assert.equal(typedLocalCommand(ctx({ permissions: false }), '/permissions'), undefined);
  assert.equal(typedLocalCommand(ctx(), '/compact'), undefined);
});

test('Codex and runtimes get only what they read as commands', () => {
  const codex = ctx({ data: { agent: 'codex', pane_id: 'p', capabilities: { send: true, terminal: true } } });
  assert.deepEqual(names(codex), ['/model', '/btw', '/compact', '/permissions', '/clear']);
  const runtime = ctx({ features: [], permissions: false, data: { agent: 'pi', source_kind: 'runtime', capabilities: { send: true } } });
  assert.deepEqual(names(runtime), ['/model', '/btw']);
});

test('a Persona conversation keeps its model picker and has no Agent commands', () => {
  const assistant = ctx({ assistant: true, assistantPicker: true, session: false, permissions: false, data: {} });
  assert.deepEqual(names(assistant), ['/model', '/switch', '/btw']);
});

test('the list narrows to the word typed so far', () => {
  assert.deepEqual(matchingSlashCommands(ctx(), '/c').map((cmd) => cmd.name), ['/compact', '/context', '/clear']);
  assert.deepEqual(matchingSlashCommands(ctx(), '/loop x'), []);
  assert.deepEqual(matchingSlashCommands(ctx(), 'hi'), []);
});

test('the composer asks before clearing and calls the hub\'s clear', () => {
  const conv = readFileSync(new URL('../entry/src/main/ets/components/Conversation.ets', import.meta.url), 'utf8');
  const convControllers = readFileSync(new URL('../entry/src/main/ets/components/ConversationControllers.ets', import.meta.url), 'utf8');
  const model = readFileSync(new URL('../entry/src/main/ets/models/ClientModel.ets', import.meta.url), 'utf8');
  assert.match(conv, /cmd\.action === 'clear'\) \{ this\.confirmClearSession\(\)/);
  assert.match(conv, /showAlertDialog\(\{ title: tr\('slash_clear_confirm_title'\)/);
  assert.match(conv, /runConversationSlashSubmit\(/);
  assert.match(convControllers, /typedLocalCommand\(host\.slashContext\(\), draftText\)/);
  assert.match(model, /'\/clear',\s*'POST'/);
});
