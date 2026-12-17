const startPrefix="Tool is running as a background task with task id:",endNotice=/\bTask id "([^"\n]+)" (?:was )?(finished|failed|canceled|cancelled|killed|stopped)\b/i,taskMessage=/^[ \t]*\[Message\] timestamp=(\S+) sender=(\S+) priority=\S+ content=([\s\S]*)/m,cronIteration=/\(iteration ([0-9]+)\)$/,timerDescRe=/^Timer:\s*((?:\d+(?:\.\d+)?[hms]\s*)+)(?:,|$)/i,timerUnitRe=/(\d+(?:\.\d+)?)([hms])/gi,heartbeatNotice=/^(?:\[Notice\]\s+)?Task(?:\s+id\s+"[^"\n]+")?\s+is\s+still\s+running\b/i,serverRestartNotice=/^(?:\[Notice\]\s+)?All your (subagents and )?background tasks have been stopped due to server restart\b/i,subagentIdleRe=/^Subagent ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}) has gone idle\b/i,genericHeaderRe=/^(?:Created At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\r?\nCompleted At: \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})(?:\r?\n|$))+/,emptyTaskList="No background tasks are currently running.",taskListHeader=/^You have ([1-9][0-9]*) background task\(s\) currently running:$/,taskListRow=/^- .* \(`([^`\s]+)`\)$/,taskStatusHeader=/^Task:\s*(\S+)\r?\nStatus:\s*([A-Za-z_]+)(?:\r?\n|$)/,emptySubagentList=/^You have 0 active subagent\(s\):(?:\s*\[\])?$/,embeddedUuidRe=/\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/gi,exactUuidRe=/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/,terminalStatuses=new Map([["DONE","completed"],["COMPLETED","completed"],["FINISHED","completed"],["ERROR","failed"],["FAILED","failed"],["CANCELED","killed"],["CANCELLED","killed"],["KILLED","killed"],["STOPPED","killed"]]),kinds=new Map([["schedule","monitor"],["run_workflow","workflow"],["invoke_subagent","agent"]]),timerExpiryGraceMs=6e4,retainedForMs=1440*60*1e3,endedLimit=20,taskName=/^task-[0-9]+$/,liveStep=new Set(["RUNNING","PENDING","IN_PROGRESS","QUEUED"]),failedPlannerStatuses=new Set(["ERROR","FAILED","CANCELED","CANCELLED","INTERRUPTED"]);export function toolName(raw){return typeof raw=="string"?raw.trim().replace(/^default_api:/,""):""}function normalizeStatus(raw){return String(raw??"").trim().toUpperCase().replace(/^CORTEX_STEP_STATUS_/,"")}function hasError(step){return typeof step?.error=="string"?step.error.trim()!=="":Boolean(step?.error)}export function isFailedPlannerStep(step){return hasError(step)||failedPlannerStatuses.has(normalizeStatus(step?.status))}export const runningLimit=50,backgroundStart=Symbol("backgroundStart");export function backgroundNotice(content){if(typeof content!="string")return"";if(content=content.trim(),content.startsWith("Created At:")){const newline=content.indexOf(`
`);content=newline<0?"":content.slice(newline+1).trimStart()}return content.startsWith(startPrefix)?content.slice(startPrefix.length):""}export function priorBackgroundNotice(step){return step[backgroundStart]?step[backgroundStart]:liveStep.has(normalizeStatus(step.status))&&backgroundNotice(step.content)?step.content:""}function toolString(value){if(typeof value!="string")return"";if(value.startsWith('"'))try{return JSON.parse(value)}catch{}return value}function toolNumber(value){if(typeof value=="number")return Number.isFinite(value)?value:Number.NaN;if(typeof value!="string")return Number.NaN;const text=toolString(value).trim();if(!text)return Number.NaN;const n=Number(text);return Number.isFinite(n)?n:Number.NaN}function toolStringArray(value){if(Array.isArray(value))return value.filter(v=>typeof v=="string");if(typeof value=="string")try{const parsed=JSON.parse(value);if(Array.isArray(parsed))return parsed.filter(v=>typeof v=="string")}catch{}return[]}function parseTimerDescriptionMs(description){if(typeof description!="string")return 0;const m=timerDescRe.exec(description.trim());if(!m)return 0;let totalSec=0;for(const unit of m[1].matchAll(timerUnitRe)){const n=Number(unit[1]);if(!Number.isFinite(n)||n<=0)continue;const mult=unit[2].toLowerCase()==="h"?3600:unit[2].toLowerCase()==="m"?60:1;totalSec+=n*mult}return totalSec>0&&totalSec<1e9?Math.round(totalSec*1e3):0}function scheduleConfig(description,call,conversation){const args=toolName(call?.name)==="schedule"&&call.args&&typeof call.args=="object"?call.args:void 0,rawMax=toolNumber(args?.MaxIterations),maxIterations=Number.isInteger(rawMax)&&rawMax>0?rawMax:0;if(description?.startsWith("Cron:")||toolString(args?.CronExpression).trim())return{oneShot:!1,condition:"",durationMs:0,maxIterations};if(args?.DurationSeconds!=null||description?.startsWith("Timer:")){let condition=toolString(args?.TimerCondition).trim();const lower=condition.toLowerCase();lower==="never"?condition="":lower==="any"?condition="any":condition&&(condition=exactUuidRe.test(lower)?lower:qualifiedTaskId(conversation,condition));const seconds=toolNumber(args?.DurationSeconds),durationMs=seconds>0&&seconds<1e9?Math.round(seconds*1e3):parseTimerDescriptionMs(description);return{oneShot:!0,condition,durationMs,maxIterations:0}}return{oneShot:!1,condition:"",durationMs:0,maxIterations}}function parseTime(value){return typeof value!="string"||!value?Number.NaN:Date.parse(value)}function qualifiedTaskId(conversation,id){return taskName.test(id)?`${conversation}/${id}`:id}function isOwnTaskId(conversation,id){const prefix=conversation+"/";return id.startsWith(prefix)&&taskName.test(id.slice(prefix.length))}function toolOutput(content){if(typeof content!="string")return"";if(content.startsWith("Created At: ")){const match=genericHeaderRe.exec(content);if(match)return content.slice(match[0].length).replace(/^Output:\r?\n/,"")}const outIdx=content.indexOf(`
Output:
`);return outIdx>=0&&content.startsWith("Created At:")?content.slice(outIdx+9):content}function systemMessageBody(content){let trimmed=String(content??"").trim();const open=trimmed.lastIndexOf("<SYSTEM_MESSAGE>");return open>=0&&(trimmed=trimmed.slice(open+16)),trimmed.trim().replace(/<\/SYSTEM_MESSAGE>\s*$/,"").trim()}function serverRestartEvent(content,message,createdAt,order){if(message){if(message[2]!=="system")return null;const body=message[3].trim().replace(/<\/SYSTEM_MESSAGE>\s*$/,"").trim(),match=serverRestartNotice.exec(body);if(!match)return null;const stopsSubagents=Boolean(match[1]),at=parseTime(createdAt);if(Number.isFinite(at))return{at,rawAt:createdAt,order,stopsSubagents};const fallback=parseTime(message[1]);return{at:fallback,rawAt:Number.isFinite(fallback)?message[1]:createdAt,order,stopsSubagents}}const match=serverRestartNotice.exec(systemMessageBody(content));return match?{at:parseTime(createdAt),rawAt:createdAt,order,stopsSubagents:Boolean(match[1])}:null}function validToolResult(step,slot,calledAt,at){if(hasError(step)||normalizeStatus(step.status)!=="DONE"||!Number.isInteger(step.step_index)||step.step_index<0||!Number.isInteger(slot.planner?.step_index)||slot.planner.step_index<0||!Number.isFinite(calledAt)||!Number.isFinite(at)||at<calledAt||slot.planner.truncated_fields?.includes("tool_calls"))return!1;if(typeof step.content=="string"&&step.content.startsWith("Created At: ")){const newline=step.content.indexOf(`
`),created=(newline<0?step.content:step.content.slice(0,newline)).slice(12).trim(),started=parseTime(created);if(!Number.isFinite(started)||started<calledAt)return!1}return!0}function taskInventory(step,slot,calledAt,at,conversation){const call=slot?.tool;if(toolName(call?.name)!=="manage_task"||!validToolResult(step,slot,calledAt,at)||step.truncated_fields?.includes("content"))return null;const args=call.args;if(!args||typeof args!="object"||Array.isArray(args)||toolString(args.Action).toLowerCase()!=="list")return null;for(const[key,value]of Object.entries(args))if(key!=="Action"&&!(key==="TaskId"&&(value==null||typeof value=="string"&&toolString(value)==="")))return null;const output=toolOutput(step.content).trim();if(output===emptyTaskList)return new Set;const newline=output.indexOf(`
`);if(newline<0)return null;const header=taskListHeader.exec(output.slice(0,newline).trim());if(!header)return null;const count=Number(header[1]),body=output.slice(newline+1).trim(),ids=new Set;if(body.startsWith("[")){let items;try{items=JSON.parse(body)}catch{return null}if(!Array.isArray(items)||items.length!==count)return null;for(const item of items){if(!item||typeof item!="object"||typeof item.taskId!="string")return null;const id=qualifiedTaskId(conversation,item.taskId.trim());if(!isOwnTaskId(conversation,id)||ids.has(id))return null;ids.add(id)}return ids.size===count?ids:null}for(const line of body.split(`
`)){const match=taskListRow.exec(line.trim());if(!match)return null;const id=qualifiedTaskId(conversation,match[1]);if(!isOwnTaskId(conversation,id)||ids.has(id))return null;ids.add(id)}return ids.size===count?ids:null}function taskStatusObservation(step,slot,calledAt,at,conversation){const call=slot?.tool;if(toolName(call?.name)!=="manage_task"||!validToolResult(step,slot,calledAt,at))return null;const args=call.args;if(!args||typeof args!="object"||Array.isArray(args)||toolString(args.Action).toLowerCase()!=="status")return null;const requested=qualifiedTaskId(conversation,toolString(args.TaskId).trim());if(!isOwnTaskId(conversation,requested))return null;const match=taskStatusHeader.exec(toolOutput(step.content).trimStart());if(!match||qualifiedTaskId(conversation,match[1].trim())!==requested)return null;const rawStatus=normalizeStatus(match[2]);if(liveStep.has(rawStatus))return{id:requested,live:!0};const status=terminalStatuses.get(rawStatus);return status?{id:requested,status}:null}function subagentAction(step,slot,calledAt,at,conversation){const call=slot?.tool;if(toolName(call?.name)!=="manage_subagents"||!validToolResult(step,slot,calledAt,at))return null;const args=call.args;if(!args||typeof args!="object"||Array.isArray(args))return null;const action=toolString(args.Action).trim().toLowerCase();if(action==="kill_all")return{kind:"kill_all"};if(action==="kill"){const ids=[];for(const raw of toolStringArray(args.ConversationIds)){const m=raw.trim().toLowerCase();exactUuidRe.test(m)&&ids.push(m)}return ids.length?{kind:"kill",ids}:null}if(action==="list"){const output=toolOutput(step.content).trim();if(!step.truncated_fields?.includes("content")&&emptySubagentList.test(output))return{kind:"empty_list"};const ids=listedSubagents(output,conversation);return ids.length?{kind:"list",ids}:null}return null}function recordSeen(task,at,order){Number.isFinite(at)?!Number.isFinite(task.lastSeen)||at>task.lastSeen?(task.lastSeen=at,task.lastSeenOrder=order):at===task.lastSeen&&order>task.lastSeenOrder&&(task.lastSeenOrder=order):!Number.isFinite(task.lastSeen)&&order>task.lastSeenOrder&&(task.lastSeenOrder=order)}function recordMapSeen(map,key,ev){const prev=map.get(key);(!prev||ev.at>prev.at||ev.at===prev.at&&ev.order>prev.order)&&map.set(key,ev)}function compareEvents(a,b){const aTimed=Number.isFinite(a.at),bTimed=Number.isFinite(b.at);return aTimed&&bTimed&&a.at!==b.at?a.at-b.at:a.order-b.order}function eventAfterTask(ev,lastSeen,lastSeenOrder){return Number.isFinite(ev.at)&&Number.isFinite(lastSeen)?ev.at>lastSeen||ev.at===lastSeen&&ev.order>lastSeenOrder:ev.order>lastSeenOrder}function finish(task,status,at,inferred=!1){!task||task.status&&(!task.inferred||inferred)||(task.status=status,task.ended_at=at,task.inferred=inferred)}function firstForeignUuid(text,conversation){if(typeof text!="string"||!text)return"";const own=conversation.toLowerCase();for(const m of text.matchAll(embeddedUuidRe)){const id=m[0].toLowerCase();if(id!==own)return id}return""}
const subagentListHeader = /^You have [1-9][0-9]* active subagent\(s\):\s*/i;
const truncatedPreviewRe = /^The tool's output was truncated[^\r\n]*\r?\n+(?:Here is a preview[^\r\n]*:\r?\n+)?/i;
const conversationIdFieldRe = /(?<!\\)"conversationId"\s*:\s*"([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})"/gi;
const invokedSubagentHeader = /^Created the following (?:[1-9][0-9]* )?subagents?:\s*/i;
const invokedSubagentFooter = /\r?\nThe subagents? will send you a message[\s\S]*$/i;
const sentMessageRe = /^Message sent to (?:"([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})"|([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}))\.?$/i;
const sentChildrenRe = /^Message sent to [1-9][0-9]*(?: of [1-9][0-9]*)? subagents?:\s*([^.\r\n]+)(?:\.(?:\s+Failed to deliver to [\s\S]*)?)?$/i;
function listedSubagents(output, conversation) {
  const preview = truncatedPreviewRe.test(output)
    ? toolOutput(output.replace(truncatedPreviewRe, "").trimStart()).trimStart()
    : output;
  const header = subagentListHeader.exec(preview);
  const body = header ? preview.slice(header[0].length).trimStart() : preview;
  if (!header && !/^\[\s*\{/.test(body)) return [];
  const own = String(conversation ?? "").toLowerCase();
  const ids = new Set();
  if (body.startsWith("[")) {
    try {
      const parsed = JSON.parse(body);
      if (Array.isArray(parsed)) {
        for (const item of parsed) {
          if (!item || typeof item !== "object" || typeof item.conversationId !== "string") continue;
          const id = item.conversationId.trim().toLowerCase();
          if (exactUuidRe.test(id) && id !== own) ids.add(id);
        }
        return [...ids];
      }
    } catch {}
  }
  for (const m of body.matchAll(conversationIdFieldRe)) {
    const id = m[1].toLowerCase();
    if (id !== own) ids.add(id);
  }
  return [...ids];
}
function invokedSubagentIds(step, slot, calledAt, at, conversation) {
  if (toolName(slot?.tool?.name) !== "invoke_subagent" || !validToolResult(step, slot, calledAt, at) ||
      step.truncated_fields?.includes("content")) return [];
  const output = toolOutput(step.content).trimStart();
  const header = invokedSubagentHeader.exec(output);
  if (!header) return [];
  const payload = output.slice(header[0].length).replace(invokedSubagentFooter, "").trim();
  if (!payload) return [];
  try {
    const parsed = JSON.parse(payload);
    const items = Array.isArray(parsed) ? parsed : [parsed];
    const own = String(conversation ?? "").toLowerCase();
    const ids = new Set();
    for (const item of items) {
      if (!item || typeof item !== "object" || typeof item.conversationId !== "string") continue;
      const lower = item.conversationId.trim().toLowerCase();
      if (exactUuidRe.test(lower) && lower !== own) ids.add(lower);
    }
    return [...ids];
  } catch {
    return [];
  }
}
function sentSubagentMessages(step, slot, calledAt, at, conversation) {
  const call = slot?.tool;
  if (toolName(call?.name) !== "send_message" || !validToolResult(step, slot, calledAt, at) ||
      step.truncated_fields?.includes("content")) return [];
  const args = call.args;
  if (!args || typeof args !== "object" || Array.isArray(args)) return [];
  const recipient = toolString(args.Recipient ?? args.recipient).trim().toLowerCase();
  const own = String(conversation ?? "").toLowerCase();
  const output = toolOutput(step.content).trim();
  if (recipient === "@children") {
    const match = sentChildrenRe.exec(output);
    if (!match) return [];
    const ids = new Set();
    for (const m of match[1].matchAll(embeddedUuidRe)) {
      const id = m[0].toLowerCase();
      if (id !== own) ids.add(id);
    }
    return [...ids];
  }
  if (!exactUuidRe.test(recipient) || recipient === own) return [];
  const match = sentMessageRe.exec(output);
  return match && (match[1] || match[2]).toLowerCase() === recipient ? [recipient] : [];
}
export const nonDaemonShell = Symbol();
export function extractBackground(steps,conversation,now=Number.NaN){const tasks=new Map,pending=new Map,invokedSubagents=new Map,subagentEvents=[],restarts=[],messages=[],inventories=[],inventorySeen=new Map,statusSeen=new Map,statusEnds=new Map,subagentKillAlls=[],subagentKills=new Map,subagentIdles=new Map,subagentEmptyLists=[];let index=-1,order=-1;for(const step of steps){order+=1,index=Number.isInteger(step?.step_index)&&step.step_index>=0?step.step_index:index+1;const at=parseTime(step?.created_at),slot=pending.get(index);switch(pending.delete(index),step?.type){case"PLANNER_RESPONSE":{if(isFailedPlannerStep(step))break;const calls=Array.isArray(step.tool_calls)?step.tool_calls:[];for(let offset=0;offset<calls.length;offset+=1){const call=calls[offset],target=index+1+offset;pending.has(target)?pending.set(target,null):pending.set(target,{planner:step,plannerOrder:order,tool:call}),toolName(call?.name)==="manage_task"&&toolString(call.args?.Action).toLowerCase()==="kill"&&finish(tasks.get(qualifiedTaskId(conversation,toolString(call.args?.TaskId))),"killed",step.created_at)}break}case"SYSTEM_MESSAGE":case"CORTEX_STEP_TYPE_SYSTEM_MESSAGE":{const content=step.content??"",message=taskMessage.exec(content),notice=endNotice.exec(content);if(notice){const verb=notice[2].toLowerCase(),status=verb==="finished"?"completed":verb==="failed"?"failed":"killed";finish(tasks.get(qualifiedTaskId(conversation,notice[1])),status,Number.isFinite(at)?step.created_at:message?.[1])}const restart=serverRestartEvent(content,message,step.created_at,order);if(restart){restarts.push(restart);restart.stopsSubagents&&subagentEvents.push({kind:"restart",at:restart.at,rawAt:restart.rawAt,order:restart.order});break}if(message){const rawSender=message[2],sender=exactUuidRe.test(rawSender.toLowerCase())?rawSender.toLowerCase():qualifiedTaskId(conversation,rawSender),body=message[3].trim().replace(/<\/SYSTEM_MESSAGE>\s*$/,"").trim(),heartbeat=heartbeatNotice.test(body),iter=isOwnTaskId(conversation,sender)?cronIteration.exec(body):null,msgAt=Number.isFinite(at)?at:parseTime(message[1]),msgRawAt=Number.isFinite(at)?step.created_at:Number.isFinite(msgAt)?message[1]:step.created_at,task=tasks.get(sender);let cronCompleted=!1;if(task&&(recordSeen(task,msgAt,order),!notice)){if(iter){task.oneShot=!1,task.condition="",task.deadline=Number.NaN;const n=Number(iter[1]);if(Number.isSafeInteger(n)&&task.maxIterations>0&&n>=task.maxIterations){finish(task,"completed",msgRawAt,!0);cronCompleted=!0}}else if(task.oneShot&&!heartbeat)finish(task,"completed",msgRawAt)}if(body&&!heartbeat&&Number.isFinite(msgAt)&&(!iter||cronCompleted)){const idleMatch=sender==="system"?subagentIdleRe.exec(body):null;
  const subagentId = idleMatch ? idleMatch[1].toLowerCase() : "";
  if (!notice && !subagentId && (sender === "system" || body.startsWith("[Notice]"))) break;
  const event = { at: msgAt, rawAt: msgRawAt, order, sender, subagentId };
  messages.push(event);
  if (subagentId) {
    const notices = subagentIdles.get(subagentId);
    if (notices) notices.push(event);
    else subagentIdles.set(subagentId, [event]);
  }
}}break}case"GENERIC":{let call;if(slot?.planner){const calledAt=parseTime(slot.planner.created_at);
  const subSlot = step.step_index - slot.planner.step_index;
  for (const child of invokedSubagentIds(step, slot, calledAt, at, conversation)) {
    subagentEvents.push({ kind: "invoke", id: child, at: calledAt, rawAt: step.created_at, order: slot.plannerOrder, sub: subSlot });
  }
  for (const messaged of sentSubagentMessages(step, slot, calledAt, at, conversation)) {
    subagentEvents.push({ kind: "send", id: messaged, at: calledAt, rawAt: step.created_at, order: slot.plannerOrder, sub: subSlot });
  }
(!Number.isFinite(at)||!Number.isFinite(calledAt)||at>=calledAt)&&(call=slot.tool);const ev={at:calledAt,rawAt:slot.planner.created_at,order:slot.plannerOrder},ids=taskInventory(step,slot,calledAt,at,conversation);if(ids){inventories.push(ev);for(const id2 of ids)recordMapSeen(inventorySeen,id2,ev)}const obs=taskStatusObservation(step,slot,calledAt,at,conversation);if(obs)if(obs.live)recordMapSeen(statusSeen,obs.id,ev);else{let list=statusEnds.get(obs.id);list||statusEnds.set(obs.id,list=[]),list.push({...ev,status:obs.status})}const subAct=subagentAction(step,slot,calledAt,at,conversation);if(subAct){const sub=step.step_index-slot.planner.step_index;if(subAct.kind==="kill_all")subagentKillAlls.push({...ev,status:"killed"}),subagentEvents.push({kind:"kill_all",...ev,sub});else if(subAct.kind==="empty_list")subagentEmptyLists.push(ev),subagentEvents.push({kind:"empty_list",...ev,sub});else if(subAct.kind==="list")subagentEvents.push({kind:"list",ids:subAct.ids,...ev,sub});else if(subAct.kind==="kill"){subagentEvents.push({kind:"kill",ids:subAct.ids,...ev,sub});for(const subId of subAct.ids){let list=subagentKills.get(subId);list||subagentKills.set(subId,list=[]),list.push({...ev,status:"killed"})}}}}const content=step[backgroundStart]||step.content,notice=backgroundNotice(content);if(!notice)break;
  const startedAt = Number.isFinite(at) ? step.created_at : /^Created At: (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d))\r?\n/.exec(content)?.[1];
  const start = parseTime(startedAt);
const[first,...details]=notice.split(`
`),id=first.trim();if(!isOwnTaskId(conversation,id))break;let task=tasks.get(id);if(!task){const detailText=details.join(`
`),description=details.map(line=>line.trim()).find(line=>line.startsWith("Task Description:")),callName=toolName(call?.name),kind=kinds.get(callName)??"shell";task={id,kind,started_at:startedAt,lastSeen:Number.NaN,lastSeenOrder:order},description&&(task.description=description.slice(17).trim());const cfg=scheduleConfig(task.description,call,conversation);task.oneShot=cfg.oneShot,task.condition=cfg.condition,task.maxIterations=cfg.maxIterations,task.deadline=cfg.oneShot&&cfg.durationMs>0&&Number.isFinite(start)?start+cfg.durationMs:Number.NaN,kind==="agent"&&(task.subagentId=firstForeignUuid(detailText,conversation)),callName==="run_command"&&(task.command=toolString(call.args?.CommandLine)||toolString(call.args?.command)),tasks.set(id,task);
  if (callName === "run_command" && Number.isFinite(start) && start >= parseTime(slot.planner.created_at) &&
      !slot.planner.truncated_fields?.includes("tool_calls") && ![true, "true"].includes(call.args?.IsDaemon)) {
    task[nonDaemonShell] = true;
  }
}recordSeen(task,start,order);const updatedAt=parseTime(step.updated_at);Number.isFinite(updatedAt)&&recordSeen(task,updatedAt,order);let status=terminalStatuses.get(normalizeStatus(step.status));hasError(step)&&status==="completed"&&(status="failed"),status&&finish(task,status,step.updated_at||startedAt,!0);break}}}inventories.sort(compareEvents),subagentEmptyLists.sort(compareEvents);const runningAll=[],ended=[];let nextExpiry=Number.NaN;const pickEarliest=(best,ev,status)=>{const candidate=status?{...ev,status}:ev;return!best||compareEvents(candidate,best)<0?candidate:best};for(const record of tasks.values()){if(!record.status){let lastSeen2=record.lastSeen,lastSeenOrder2=record.lastSeenOrder;for(const seenMap of[inventorySeen,statusSeen]){const seen=seenMap.get(record.id);seen&&(!Number.isFinite(lastSeen2)||seen.at>lastSeen2||seen.at===lastSeen2&&seen.order>lastSeenOrder2)&&(lastSeen2=seen.at,lastSeenOrder2=seen.order)}const startedAt=parseTime(record.started_at);let best;for(const ev of restarts)(record.kind!=="agent"||ev.stopsSubagents)&&eventAfterTask(ev,lastSeen2,lastSeenOrder2)&&(best=pickEarliest(best,ev,"killed"));if(Number.isFinite(startedAt)&&Number.isFinite(lastSeen2)){const inventory=inventories.find(ev=>ev.at>lastSeen2);inventory&&(best=pickEarliest(best,inventory,"completed"))}if(record.oneShot&&record.condition&&Number.isFinite(startedAt))for(const ev of messages)ev.sender!==record.id&&(record.condition!=="any"&&record.condition!==ev.sender&&(!ev.subagentId||record.condition!==ev.subagentId)||Number.isFinite(record.deadline)&&ev.at>=record.deadline||eventAfterTask(ev,lastSeen2,lastSeenOrder2)&&(best=pickEarliest(best,ev,"killed")));for(const ev of statusEnds.get(record.id)??[])eventAfterTask(ev,lastSeen2,lastSeenOrder2)&&(best=pickEarliest(best,ev));if(record.kind==="agent"){for(const ev of subagentKillAlls)eventAfterTask(ev,lastSeen2,lastSeenOrder2)&&(best=pickEarliest(best,ev));
    if (record.subagentId) {
      for (const ev of subagentKills.get(record.subagentId) ?? []) {
        if (eventAfterTask(ev, lastSeen2, lastSeenOrder2)) best = pickEarliest(best, ev);
      }
      for (const ev of subagentIdles.get(record.subagentId) ?? []) {
        if (eventAfterTask(ev, lastSeen2, lastSeenOrder2)) best = pickEarliest(best, ev, "completed");
      }
    }
    if(Number.isFinite(startedAt)&&Number.isFinite(lastSeen2)){const emptySub=subagentEmptyLists.find(ev=>ev.at>lastSeen2);emptySub&&(best=pickEarliest(best,emptySub,"completed"))}}best&&finish(record,best.status,best.rawAt,!0)}if(!record.status&&record.oneShot&&Number.isFinite(record.deadline)&&Number.isFinite(now)){const expiry=record.deadline+timerExpiryGraceMs;now>=expiry?finish(record,"completed",new Date(record.deadline).toISOString(),!0):(!Number.isFinite(nextExpiry)||expiry<nextExpiry)&&(nextExpiry=expiry)}const{inferred,oneShot,condition,maxIterations,deadline,subagentId,lastSeen,lastSeenOrder,...task}=record;
  if (task.status) {
    if (Number.isFinite(Date.parse(task.ended_at))) ended.push(task);
  } else {
    runningAll.push(task);
  }
}subagentEvents.sort((a,b)=>compareEvents(a,b)||(a.sub||0)-(b.sub||0));const knownSubagents=new Set,allSubagents=new Set,pendingSends=new Map;for(const ev of subagentEvents)if(ev.kind==="invoke")knownSubagents.add(ev.id),allSubagents.add(ev.id),pendingSends.delete(ev.id),invokedSubagents.set(ev.id,ev.rawAt);else if(ev.kind==="list")for(const id of ev.ids){knownSubagents.add(id),allSubagents.add(id);if(pendingSends.has(id)){const pendingAt=pendingSends.get(id),cur=invokedSubagents.get(id);pendingSends.delete(id),(!cur||!(parseTime(cur)>parseTime(pendingAt)))&&invokedSubagents.set(id,pendingAt)}}else if(ev.kind==="send")knownSubagents.has(ev.id)?invokedSubagents.set(ev.id,ev.rawAt):pendingSends.set(ev.id,ev.rawAt);else if(ev.kind==="restart"||ev.kind==="empty_list")invokedSubagents.clear(),pendingSends.clear();else if(ev.kind==="kill_all")invokedSubagents.clear(),knownSubagents.clear(),pendingSends.clear();else if(ev.kind==="kill")for(const id of ev.ids)invokedSubagents.delete(id),knownSubagents.delete(id),pendingSends.delete(id);return ended.sort((a,b)=>Date.parse(a.ended_at)-Date.parse(b.ended_at)),{running: runningAll.length > runningLimit ? runningAll.slice(0, runningLimit) : runningAll,runningAll,ended:ended.slice(-endedLimit),invokedSubagents,allSubagents,...Number.isFinite(nextExpiry)?{nextExpiry}:{}}}export function backgroundRow(tasks,live,now=Date.now()){const ended=tasks.ended.filter(task=>now-Date.parse(task.ended_at)<retainedForMs);return{...live&&tasks.running.length?{background:tasks.running.slice(0,runningLimit)}:{},...ended.length?{background_ended:ended}:{}}}
