import { Wire } from './Wire';
import type { EngineSwitchContext } from '../core/EngineSwitch.ts';
import { engineSwitchOf } from '../core/EngineSwitch.ts';

export const legacyProduct: string = 'jarvis';
export const legacyContextTag: string = 'jarvis-context';
export const legacyFileTag: string = 'jarvis-file';

export function wireContextAttribute(value: string): string {
  return value.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

export function wireContextBody(value: string): string {
  if (!value.includes('<')) return value;
  const tag = new RegExp('<(\\s*\\/?\\s*(?:persona|' + legacyProduct + ')-context\\b)', 'gi');
  return value.replace(tag, '&lt;$1');
}

export function wireForwardBlock(source: Record<string, Object>, tag: string): string {
  const value = (key: string): string => Wire.text(source, key);
  const keys = ['kind', 'title', 'url', 'msg', 'role', 'author', 'chat', 'project', 'machine', 'time'];
  const attrs = keys.filter(k => k === 'kind' || k === 'title' || !!value(k)).map(k => k + '="' + wireContextAttribute(value(k)) + '"').join(' ');
  return '<' + tag + ' ' + attrs + '>\n' + wireContextBody(value('text')) + '\n</' + tag + '>';
}

export function hasExtensionSlots(features: string[]): boolean {
  return features.includes('extension_ui_slots') || features.includes('plugin_ui_slots');
}
export function extensionSlotsPath(features: string[]): string {
  return '/api/v1/' + (features.includes('extensions') ? 'extensions' : 'plugins') + '/-/ui?placement=nav_page';
}
export function extensionSidePanelSlotsPath(features: string[]): string {
  return '/api/v1/' + (features.includes('extensions') ? 'extensions' : 'plugins') + '/-/ui?placement=side_panel';
}
export function extensionAllSlotsPath(features: string[]): string {
  return '/api/v1/' + (features.includes('extensions') ? 'extensions' : 'plugins') + '/-/ui';
}
export function extensionIdentity(data: Record<string, Object>): string { return Wire.text(data, 'extension') || Wire.text(data, 'plugin'); }
export function extensionCatalogueEvent(kind: string): boolean {
  return ['extension_auth', 'extension_operation', 'extension_upgrade', 'plugin_upgrade', 'extensions', 'plugins'].includes(kind);
}
export function extensionUIEvent(kind: string): boolean { return kind === 'extension_ui' || kind === 'plugin_ui'; }

function attribute(value: string): string {
  return value.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

function quoteBlock(source: Record<string,Object>, tag: string): string {
  const title=wireContextAttribute(Wire.text(source,'title')), id=Wire.text(source,'msg'), part=Wire.text(source,'part');
  const msg=id ? ' msg="'+wireContextAttribute(id)+'"' : '';
  const selection=part==='selection' ? ' part="selection"' : '';
  return '<'+tag+' kind="quote" title="'+title+'" url=""'+msg+selection+'>\n'+
    wireContextBody(Wire.text(source,'text'))+'\n</'+tag+'>';
}

function workspaceBlock(source: Record<string, Object>, tag: string): string {
  const title = wireContextAttribute(Wire.text(source, 'title'));
  const url = wireContextAttribute(Wire.text(source, 'url'));
  const machine = wireContextAttribute(Wire.text(source, 'machine'));
  const cwd = wireContextAttribute(Wire.text(source, 'cwd'));
  const branch = Wire.text(source, 'branch');
  const branchAttr = branch ? ' branch="' + wireContextAttribute(branch) + '"' : '';
  return '<' + tag + ' kind="workspace" title="' + title + '" url="' + url + '" machine="' + machine + '" cwd="' + cwd + '"' +
    branchAttr + '>\n' + wireContextBody(Wire.text(source, 'text')) + '\n</' + tag + '>';
}

function contextBlock(source: Record<string, Object>, tag: string): string {
  const title = wireContextAttribute(Wire.text(source, 'title'));
  const url = wireContextAttribute(Wire.text(source, 'url'));
  const fields = Wire.text(source, 'direction_id') ? ['direction_id', 'conversation_id', 'session_id', 'machine_id', 'manager'] : [];
  const attrs = fields.filter((key: string) => !!Wire.text(source, key))
    .map((key: string) => ' ' + key + '="' + wireContextAttribute(Wire.text(source, key)) + '"').join('');
  return '<' + tag + ' kind="context" title="' + title + '" url="' + url + '"' + attrs + '>\n' +
    wireContextBody(Wire.text(source, 'text')) + '\n</' + tag + '>';
}

// Naming literals are confined to the compatibility boundary, as on the other clients.
export function withSourceContext(text: string, context: string, features: string[]): string {
  if (!context) return text;
  const data = Wire.parse(context);
  const tag = features.includes('persona_contracts_v1') ? 'persona-context' : 'jarvis-context';
  const entries = Wire.rows(data, 'contexts');
  const sources = entries.length ? entries : [data];
  return sources.map((source: Record<string, Object>) => {
    const kind = Wire.text(source, 'kind');
    if (kind === 'forward') return wireForwardBlock(source, tag);
    if (kind === 'quote') return quoteBlock(source, tag);
    if (kind === 'workspace') return workspaceBlock(source, tag);
    if (kind === 'context') return contextBlock(source, tag);
    return '<' + tag + ' kind="' + attribute(Wire.text(source, 'kind', 'context')) +
      '" title="' + attribute(Wire.text(source, 'title')) + '">' +
      JSON.stringify(source).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;') + '</' + tag + '>';
  }).join('\n') + '\n\n' + text;
}

export class MessageDisplay {
  text: string = '';
  sources: string = '';
  engineSwitch?: EngineSwitchContext;
}

function unescapeAttr(raw: string): string {
  return raw.replace(/&quot;/g, '"').replace(/&apos;/g, '\'').replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&amp;/g, '&');
}

function attrOf(attrs: string, name: string): string {
  const m = new RegExp('\\b' + name + '="([^"]*)"').exec(attrs);
  return m ? unescapeAttr(m[1]).trim() : '';
}

export function messageDisplay(input: string, collaborationRoles: boolean = false): MessageDisplay {
  const result = new MessageDisplay(); result.text = input;
  const titles: string[] = []; let remaining = input;
  for (let index = 0; index < 32; index++) {
    const match = remaining.match(/^<(persona-context|jarvis-context)\b([^>]*)>([\s\S]*?)<\/(persona-context|jarvis-context)>\s*/);
    if (!match || match[1] !== match[4]) break;
    const tag = match[1], attrs = match[2], body = match[3];
    const kind = attrOf(attrs, 'kind');
    if (tag === 'persona-context' && kind === 'engine-switch') {
      const engineSwitch = engineSwitchOf(kind, attrs, body, collaborationRoles);
      if (engineSwitch && !result.engineSwitch) result.engineSwitch = engineSwitch;
      // Compact envelopes may include role data when the feature has been turned off.
      if (engineSwitch || attrOf(attrs, 'handoff_id')) {
        remaining = remaining.slice(match[0].length);
        continue;
      }
    }
    const title = attrs.match(/\btitle="([^"]*)"/);
    if (title) titles.push(unescapeAttr(title[1]));
    remaining = remaining.slice(match[0].length);
  }
  if (remaining !== input) { result.text = remaining; result.sources = titles.join(' · '); }
  return result;
}
