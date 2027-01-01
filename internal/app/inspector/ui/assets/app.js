// Native typed-event viewer. SDK batches are transport; event payloads stay native.
const $ = (selector) => document.querySelector(selector);
const state = {
  currentSession: null, selectedRecordID: null, detailRequest: 0, promptRequest: 0,
  records: [], seenIDs: new Set(), bySequence: new Map(), rows: new Map(), eventSource: null,
  calls: new Map(), results: new Map(), inferences: new Map(), outputPanel: null,
  selectedState: null, contextAbort: null, pendingSequence: null,
  sessionSummary: null, streamIdentity: null,
  filters: {message:true, inference:true, tool:true, system:true, state:true, hook:true, permission:true},
};
const timeline = $('#timeline'), detail = $('#detail-body');
const eventViews = new Map([
  ['session.create', {label:'Session · Start', kind:'state'}],
  ['session.update', {label:'Session · Update', kind:'state'}],
  ['branch.switch', {label:'Branch · Switch', kind:'state'}],
  ['branch.summarize', {label:'Branch · Summary', kind:'message'}],
  ['message.append', {label:'Message', kind:'message'}],
  ['context.compact', {label:'Context · Compaction', kind:'message'}],
  ['context.edit', {label:'Context · Edit', kind:'state'}],
  ['inference.start', {label:'Model · Request', kind:'inference'}],
  ['inference.finish', {label:'Model · Response', kind:'inference'}],
  ['permission.decide', {label:'Permission', kind:'permission'}],
  ['tool.finish', {label:'Tool · Execution', kind:'tool'}],
  ['instructions.update', {label:'Instructions', kind:'system'}],
  ['toolset.update', {label:'Tools', kind:'tool'}],
  ['skills.update', {label:'Skills', kind:'state'}],
  ['hook.finish', {label:'Hook', kind:'hook'}],
  ['annotation.add', {label:'Annotation', kind:'message'}],
]);
const hookTriggers = new Map([
  ['SessionStart', 'Session start'], ['SessionEnd', 'Session end'], ['UserPromptSubmit', 'Prompt submit'],
  ['PreToolUse', 'Before tool use'], ['PostToolUse', 'After tool use'], ['PostToolUseFailure', 'Tool failure'],
]);
function classify(type) { return eventViews.get(type)?.kind ?? 'unknown'; }
function passesFilter(rec, summary = describeStep(rec)) {
  return state.filters[summary.accent || classify(rec.type)] !== false;
}
function display(value) { return typeof value === 'string' ? value : JSON.stringify(value) ?? ''; }
function textElement(tag, text, className) {
  const node = document.createElement(tag); node.textContent = text;
  if (className) node.className = className;
  return node;
}
function setStatus(text) { $('#status').textContent = text; }
function escapeHTML(s) { return String(s).replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])); }
// Markdown is deliberately limited to inline links. Raw HTML never becomes DOM.
function renderInline(text) {
  return String(text).split(/(\[[^\]\n]*\]\([^\)\n]*\))/g).map(part => {
    const m = /^\[([^\]]*)\]\(([^\)]*)\)$/.exec(part);
    if (!m) return escapeHTML(part);
    try {
      const url = new URL(m[2]);
      if (!['https:', 'http:', 'mailto:'].includes(url.protocol)) return escapeHTML(part);
      return '<a href="' + escapeHTML(url.href) + '" target="_blank" rel="noopener noreferrer">' + escapeHTML(m[1]) + '</a>';
    } catch (_) { return escapeHTML(part); }
  }).join('');
}
const sessionPages = {cursors:[''], index:0, next:'', loading:false, items:new Map()};

function sessionLabel(item) {
  const title = item?.title?.trim();
  return item?.subagent ? (title ? 'Subagent · ' + title : 'Subagent') : (title || 'Untitled session');
}
function displaySession(id) {
  const item = {...(state.sessionSummary || sessionPages.items.get(id)), ...state.streamIdentity};
  const meta = $('#session-meta');
  const label = sessionLabel(item);
  meta.textContent = label;
  meta.title = label + ' · ' + id;
  const parent = $('#session-parent');
  parent.hidden = !item.parent;
  if (item.parent) {
    parent.href = '?session=' + encodeURIComponent(item.parent);
    parent.title = item.parent;
  }
}
async function loadSessionSummary(id, current) {
  try {
    const response = await fetch('/api/sessions/' + encodeURIComponent(id) + '/summary');
    if (!response.ok) return;
    const summary = await response.json();
    if (!current()) return;
    state.sessionSummary = summary;
    displaySession(id);
  } catch (_) { /* The timeline can still supply identity. */ }
}

function sessionPageControls() {
  $('#sessions-prev').disabled = sessionPages.loading || sessionPages.index === 0;
  $('#sessions-next').disabled = sessionPages.loading || !sessionPages.next;
  $('#sessions-refresh').disabled = sessionPages.loading;
}
async function loadSessions(index = 0, cursor = '') {
  if (sessionPages.loading) return;
  sessionPages.loading = true;
  sessionPageControls();
  const status = $('#sessions-page');
  status.textContent = 'Loading…';
  try {
    const response = await fetch('/api/sessions' + (cursor ? '?cursor=' + encodeURIComponent(cursor) : ''));
    if (!response.ok) throw new Error(response.statusText);
    const page = await response.json();
    sessionPages.items = new Map(page.items.map(item => [item.id, item]));
    const selected = sessionPages.items.get(state.currentSession);
    if (selected) {
      // A page can omit a preview to stay within its read budget. Only a
      // populated title supersedes the open session's cached summary.
      if (selected.title && state.sessionSummary) state.sessionSummary.title = selected.title;
      displaySession(state.currentSession);
    }
    const nodes = page.items.map(item => {
      const node = textElement('li', '');
      node.dataset.session = item.id;
      node.classList.toggle('active', item.id === state.currentSession);
      const button = textElement('button', '', 'session-button');
      button.type = 'button';
      const label = sessionLabel(item);
      button.title = label + ' · ' + item.id;
      button.addEventListener('click', () => openSession(item.id));
      button.appendChild(textElement('span', label, 'session-label'));
      const date = new Date(item.updatedAt);
      if (!Number.isNaN(date.getTime())) {
        const time = textElement('time', date.toLocaleString(undefined, {month:'short', day:'numeric', hour:'2-digit', minute:'2-digit'}), 'id');
        time.dateTime = date.toISOString();
        time.title = date.toLocaleString();
        button.appendChild(time);
      }
      if (item.attrsError) button.appendChild(textElement('span', 'Attributes unreadable: ' + item.attrsError, 'id'));
      node.appendChild(button);
      return node;
    });
    const list = $('#session-list');
    list.replaceChildren(...(nodes.length ? nodes : [textElement('li', 'No sessions on this page.', 'session-empty')]));
    list.scrollTop = 0;
    sessionPages.index = index;
    sessionPages.cursors = [...sessionPages.cursors.slice(0, index), cursor];
    sessionPages.next = page.next || '';
    status.textContent = 'Page ' + (index + 1);
  } catch (error) {
    status.textContent = 'Sessions unavailable: ' + error.message;
  } finally {
    sessionPages.loading = false;
    sessionPageControls();
  }
}
$('#sessions-prev').addEventListener('click', () => {
  const index = sessionPages.index - 1;
  if (index >= 0) loadSessions(index, sessionPages.cursors[index]);
});
$('#sessions-next').addEventListener('click', () => {
  if (sessionPages.next) loadSessions(sessionPages.index + 1, sessionPages.next);
});
$('#sessions-refresh').addEventListener('click', () => loadSessions());
function openSession(id, sequence = null) {
  if (state.eventSource) state.eventSource.close();
  state.currentSession = id; state.selectedRecordID = null;
  state.sessionSummary = state.streamIdentity = null;
  for (const row of $('#session-list').children) row.classList.toggle('active', row.dataset.session === id);
  state.detailRequest++; state.promptRequest++;
  cancelContextLoad();
  state.pendingSequence = sequence;
  $('#show-history').disabled = false;
  $('#show-history').setAttribute('aria-pressed', 'false');
  $('#show-tree').disabled = false;
  $('#show-tree').setAttribute('aria-pressed', 'false');
  $('#show-routing').disabled = false;
  $('#show-routing').setAttribute('aria-pressed', 'false');
  state.records = []; state.seenIDs.clear(); state.bySequence.clear(); state.rows.clear();
  state.calls.clear(); state.results.clear(); state.inferences.clear();
  timeline.replaceChildren();
  updateTimelineCount();
  detail.replaceChildren(textElement('p', 'Select a step to inspect its details.', 'detail-empty'));
  $('#prompt-body').replaceChildren(); $('#prompt-meta').textContent = '';
  if ($('main').classList.contains('show-prompt')) refreshPromptPanel();
  displaySession(id);
  setStatus('connecting');
  const source = new EventSource('/api/sessions/' + encodeURIComponent(id) + '/stream');
  state.eventSource = source;
  const current = () => state.currentSession === id && state.eventSource === source;
  loadSessionSummary(id, current);
  source.onmessage = event => {
    if (!current()) return;
    try { ingestBatch(JSON.parse(event.data), event.data); setStatus('live'); }
    catch (error) { setStatus('Unreadable batch: ' + error.message); }
  };
  source.addEventListener?.('diagnostic', event => {
    if (!current()) return;
    try { setStatus('Read stopped: ' + JSON.parse(event.data).error); }
    catch (_) { setStatus('Read stopped: invalid diagnostic'); }
    source.close();
    showDiagnostics(id, source);
  });
  source.onerror = () => { if (current()) setStatus('disconnected · retrying'); };
}
async function showDiagnostics(id, source) {
  const generation = ++state.detailRequest;
  ++state.promptRequest;
  try {
    const response = await fetch('/api/sessions/' + encodeURIComponent(id) + '/records');
    const result = await response.json();
    if (state.currentSession !== id || state.eventSource !== source || state.detailRequest !== generation) return;
    $('#show-routing').setAttribute('aria-pressed', 'false');
    detail.replaceChildren(textElement('h2', 'Read diagnostic'), textElement('p', result.error || ''),
      textElement('h3', 'Unvalidated file text (first 1 MiB; not committed events)'),
      textElement('pre', result.unvalidatedText || ''));
  } catch (_) { /* The stream already reported its error. */ }
}
function ingestBatch(envelope, exactJSON) {
  const key = envelope.tail.sequence + ':' + envelope.tail.hash;
  if (state.seenIDs.has(key)) return;
  const records = envelope.batch.records;
  const batchJSON = exactJSON ?? JSON.stringify(envelope);
  state.seenIDs.add(key);
  const start = state.records.length;
  let hasInference = false;
  for (let ri = 0; ri < records.length; ri++) {
    const record = records[ri];
    // Keep unknown application records and malformed event containers visible.
    const events = record.name === 'san.events' && Array.isArray(record.data?.events) ? record.data.events : [record];
    for (let ei = 0; ei < events.length; ei++) {
      const raw = events[ei];
      const rec = raw && typeof raw === 'object' ? raw : {raw};
      if (rec.type === 'inference.start' || rec.type === 'inference.finish') hasInference = true;
      if (rec.seq === 1 && rec.type === 'session.create' && rec.v === 1 && state.currentSession) {
        const parent = rec.payload?.parent?.session;
        const agent = rec.payload?.agent_id;
        if (parent || (agent && agent !== 'main')) {
          state.streamIdentity = {subagent:true, parent};
          displaySession(state.currentSession);
        }
      }
      if (Number.isSafeInteger(rec.seq) && rec.seq > 0 && !state.bySequence.has(rec.seq)) {
        state.bySequence.set(rec.seq, state.records.length);
      }
      state.records.push({ ...rec, _key: key + ':' + ri + ':' + ei, _batchJSON: batchJSON });
      indexToolMessages(rec);
      indexInference(rec);
    }
  }
  for (let i = start; i < state.records.length; i++) appendTimelineRow(state.records[i], i);
  updateTimelineCount();
  updateModelOutput();
  if (hasInference && $('#show-routing').getAttribute('aria-pressed') === 'true') {
    renderRoutingPanel();
  }
  if (state.bySequence.has(state.pendingSequence)) selectEvent(state.currentSession, state.pendingSequence);
}
function inferenceStart(rec) {
  if (rec.type === 'inference.start') return rec;
  if (!rec.source || rec.source.session) return null;
  const start = state.records[state.bySequence.get(rec.source.seq)];
  return start?.type === 'inference.start' && supported(start) ? start : null;
}
function indexInference(rec) {
  if (!supported(rec) || !['inference.finish', 'message.append', 'context.compact', 'branch.summarize', 'annotation.add'].includes(rec.type)) return;
  const start = inferenceStart(rec);
  if (!start) return;
  let pair = state.inferences.get(start.seq);
  if (!pair) state.inferences.set(start.seq, pair = {messages: [], annotations: []});
  if (rec.type === 'inference.finish') pair.finish = rec;
  else if (rec.type === 'annotation.add' && typeof rec.payload?.text === 'string' && rec.payload.text.trim()) pair.annotations.push(rec);
  else if ((rec.type === 'context.compact' || rec.type === 'branch.summarize') && rec.payload?.summary) pair.messages.push(rec);
  else if (Array.isArray(rec.payload?.messages) && rec.payload.messages.length) pair.messages.push(rec);
}
const asides = new Map([
  ['recall', {name:'Auto Memory', operation:'Recall'}],
  ['memory-update', {name:'Auto Memory', operation:'Update'}],
  ['auto-skill', {name:'Auto Skill', operation:'Review'}],
  ['btw', {name:'By the Way'}], ['recap', {name:'Recap'}], ['suggest', {name:'Suggestion'}],
  ['fast', {name:'Fast'}],
  ['flow', {name:'Flow Draft'}], // legacy: historical /flow sessions
  ['autopilot', {name:'AutoPilot'}],
]);
const inferenceLabels = new Map([
  ['judge', 'Judge Side'], ['group', 'Group Side'], ['compaction', 'Compaction'], ['hook', 'Hook'],
]);
function inferenceLabel(rec, label) {
  const purpose = inferenceStart(rec)?.payload?.purpose;
  if (typeof purpose !== 'string' || purpose === 'turn') return label;
  const aside = asides.get(purpose);
  if (aside) return `${rec.type === 'inference.start' ? 'Model Request' : 'Model Response'} · Aside — ${aside.name}`;
  return label + ' · ' + (inferenceLabels.get(purpose) ?? purpose);
}
function indexToolMessages(rec) {
  if (rec.type !== 'message.append' || rec.v !== 1 || !Array.isArray(rec.payload?.messages)) return;
  for (const message of rec.payload.messages) {
    if (!Array.isArray(message?.content)) continue;
    for (const block of message.content) {
      if (block?.type === 'tool_call' && block.tool_call?.id && !state.calls.has(block.tool_call.id)) {
        state.calls.set(block.tool_call.id, {seq: rec.seq, block});
      } else if (block?.type === 'tool_result' && block.tool_result?.tool_call_id && !state.results.has(block.tool_result.tool_call_id)) {
        state.results.set(block.tool_result.tool_call_id, {seq: rec.seq, block});
      }
    }
  }
}
function formatTime(value) {
  if (!Number.isFinite(value) || value <= 0) return undefined;
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? undefined : date.toLocaleString();
}
function splitTrailingReminders(text, onReminder) {
  const trimmedEnd = text.trimEnd().length;
  let end = trimmedEnd;
  const close = '\n</system-reminder>';
  while (end >= close.length && text.startsWith(close, end - close.length)) {
    const start = text.lastIndexOf('<system-reminder', end - close.length);
    if (start < 0 || (start !== 0 && text.slice(start - 2, start) !== '\n\n')) break;
    const headerEnd = text.indexOf('\n', start);
    if (headerEnd < 0) break;
    const header = /^<system-reminder(?: source="([^"]*)")?>$/.exec(text.slice(start, headerEnd));
    if (!header || text.indexOf(close, headerEnd) !== end - close.length) break;
    if (onReminder) onReminder(header[1], text.slice(headerEnd + 1, end - close.length));
    end = text.slice(0, start).trimEnd().length;
  }
  return end === trimmedEnd ? text : text.slice(0, end);
}
function messageOverview(payload) {
  const messages = Array.isArray(payload.messages) ? payload.messages : [];
  const blocks = messages.flatMap(message => Array.isArray(message?.content) ? message.content : []);
  const only = type => blocks.length > 0 && blocks.every(block => block?.type === type);
  const toolResult = only('tool_result'), toolCall = only('tool_call');
  const role = messages.length === 1 ? messages[0]?.role : null;
  const label = payload.accepted === true ? 'Message · Queued' : toolResult ? 'Tool · Result' : toolCall ? 'Tool · Call'
    : role === 'user' ? 'Message · User' : role === 'assistant' ? 'Message · Assistant' : undefined;
  const previews = [];
  let hasReminder = false;
  for (const message of messages) {
    if (!Array.isArray(message?.content)) continue;
    for (const block of message.content) {
      if (previews.length >= 2) break;
      if (block?.type === 'text' && typeof block.text === 'string') {
        // Omit only complete, trailing harness reminders from the user preview.
        const text = message.role === 'user' ? splitTrailingReminders(block.text) : block.text;
        hasReminder ||= text !== block.text;
        if (text.trim()) previews.push(text);
      } else if (block?.type === 'tool_call' && block.tool_call?.name) {
        previews.push(toolCall ? block.tool_call.name : 'Call ' + block.tool_call.name);
      } else if (block?.type === 'tool_result') {
        const name = block.tool_result?.tool_name || state.calls.get(block.tool_result?.tool_call_id)?.block.tool_call?.name;
        if (name) previews.push(toolResult ? name : 'Result: ' + name);
      } else if (block?.type === 'image') {
        previews.push(block.image?.file_name || 'Image');
      }
    }
  }
  const failed = toolResult && blocks.some(block => block.tool_result?.is_error);
  return {label, preview: previews.length ? previews.join(' · ') : hasReminder ? 'System reminder' : messages.length > 1 ? messages.length + ' messages' : '',
    accent: toolCall || toolResult ? 'tool' : undefined, status: failed ? 'Error' : undefined, failed};
}
function timelineOverview(rec, label) {
  const p = rec.payload || {};
  const duration = Number.isFinite(p.duration_ms) ? p.duration_ms + ' ms' : '';
  const toolName = state.calls.get(p.call_id)?.block.tool_call?.name;
  const join = (...parts) => parts.filter(Boolean).join(' · ');
  const status = {success:'Success', failure:'Failed', allow:'Allowed', deny:'Denied', cancelled:'Cancelled',
    ran:'Ran', blocked:'Blocked', error:'Error'};
  const outcome = p.outcome || p.decision;
  const terminal = {status: Object.hasOwn(status, outcome) ? status[outcome] : undefined,
    failed: ['failure', 'deny', 'blocked', 'error'].includes(outcome)};
  switch (rec.type) {
    case 'session.create': return {preview:join(p.config?.model, p.fork && 'Forked session', p.parent && 'Child session')};
    case 'session.update': {
      const changes = {...p.config, ...p.state};
      return {preview:Object.keys(changes).map(key => key.replaceAll('_', ' ')).join(', ')};
    }
    case 'branch.switch': return {preview:p.head ? 'Head #' + p.head : ''};
    case 'branch.summarize': return {preview:p.from ? 'Summary of #' + p.from : ''};
    case 'message.append': return messageOverview(p);
    case 'context.compact': return {preview:p.through ? 'Through #' + p.through : ''};
    case 'context.edit': return {preview:join(p.target && '#' + p.target, p.content == null ? 'omitted' : 'replaced', p.reason)};
    case 'inference.start': return {label:inferenceLabel(rec, label), preview:join(p.request?.model,
      p.input?.standalone ? 'standalone' : p.input?.conversation ? 'conversation' : '', p.route?.reason)};
    case 'inference.finish': {
      const start = inferenceStart(rec);
      const startPurpose = start?.payload?.purpose;
      const fastDec = startPurpose === 'fast' ? parseFastOutput(p.output?.text, start?.payload?.route?.reason) : null;
      const fastTag = fastDec ? (fastDec.action + (fastDec.choice ? ' #' + fastDec.choice : '')) : '';
      return {label:inferenceLabel(rec, label),
        preview:join(fastTag, p.stop_reason?.replaceAll('_', ' '), duration, p.reason), ...terminal,
        status: outcome === 'success' && asides.has(startPurpose) ? 'Model completed' : terminal.status};
    }
    case 'permission.decide': return {label:join(label, toolName), preview:join(p.by && 'By ' + p.by, p.scope, p.reason), ...terminal};
    case 'tool.finish': return {preview:join(toolName, duration, p.details?.Path, p.reason), ...terminal};
    case 'hook.finish': return {label:join(label, hookTriggers.get(p.trigger) ?? p.trigger), preview:join(duration, p.matcher, p.reason) ||
      (typeof p.hook === 'string' && /^[\w./-]+$/.test(p.hook) ? p.hook : ''), ...terminal};
    case 'instructions.update':
    case 'toolset.update':
    case 'skills.update': {
      const set = Object.entries(p.set || {}), removed = Array.isArray(p.remove) ? p.remove : [];
      if (rec.type === 'skills.update' && set.length + removed.length === 1) {
        return {preview:set.length ? join(...set[0]) : join(removed[0], 'removed')};
      }
      return {preview:join(set.length && set.length + ' updated', removed.length && removed.length + ' removed')};
    }
    case 'annotation.add': return {preview:p.text};
    default: return {};
  }
}
function describeStep(rec) {
  const type = display(rec.type || 'Unknown event');
  if (!supported(rec)) return {label:type, status:'Unsupported (raw)'};
  try {
    const label = eventViews.get(rec.type).label;
    const overview = timelineOverview(rec, label);
    return {...overview, label:overview.label ?? label};
  }
  catch (_) { return {label:type, status:'Malformed (raw)'}; }
}
function appendTimelineRow(rec, index) {
  const summary = describeStep(rec);
  if (!passesFilter(rec, summary)) return;
  const type = display(rec.type || 'Unknown event');
  const source = rec.source ? '← ' + display(rec.source.session || '') + '#' + display(rec.source.seq) : '';
  const preview = display(summary.preview || '').trim().replace(/\s+/g, ' ');
  const row = textElement('button', '', 'timeline-row');
  row.type = 'button';
  row.title = type;
  row.dataset.kind = summary.accent || classify(rec.type);
  row.appendChild(textElement('span', '#' + display(rec.seq ?? '?'), 'step-seq'));
  const line = textElement('span', '', 'step-line');
  line.appendChild(textElement('span', summary.label, 'step-label'));
  if (preview) {
    const previewEl = textElement('span', preview.length > 180 ? preview.slice(0, 180).trimEnd() + '…' : preview, 'step-preview');
    previewEl.title = preview;
    line.appendChild(previewEl);
  }
  if (summary.status) line.appendChild(textElement('span', summary.status, summary.failed ? 'step-status failed' : 'step-status'));
  if (source) line.appendChild(textElement('span', source, 'step-source'));
  row.appendChild(line);
  markRow(row, rec._key === state.selectedRecordID);
  row.addEventListener('click', () => showDetail(index));
  state.rows.set(rec._key, row);
  timeline.appendChild(row);
}
function markRow(row, selected) {
  if (!row) return;
  row.classList.toggle('active', selected);
  row.setAttribute('aria-current', selected ? 'true' : 'false');
}
function updateTimelineCount() {
  const total = state.records.length, visible = state.rows.size;
  $('#timeline-count').textContent = (visible === total ? total : visible + ' of ' + total) + (total === 1 ? ' step' : ' steps');
}
function renderTimeline() {
  state.rows.clear();
  timeline.replaceChildren();
  state.records.forEach(appendTimelineRow);
  updateTimelineCount();
}
function selectEvent(id, seq) {
  if (id !== state.currentSession) { openSession(id, seq); return; }
  state.pendingSequence = null;
  const index = state.bySequence.get(seq);
  if (index === undefined) return;
  showDetail(index);
  const row = state.rows.get(state.selectedRecordID);
  row?.scrollIntoView({block: 'nearest'});
}
function supported(rec) { return eventViews.has(rec.type) && rec.v === 1; }
function cancelContextLoad() {
  state.contextAbort?.abort();
  state.contextAbort = null;
  state.selectedState = null;
  state.outputPanel = null;
}
async function readSessionJSON(id, view, seq, signal) {
  const response = await fetch('/api/sessions/' + encodeURIComponent(id) + '/' + view + '/' + seq, {signal});
  const body = await response.text();
  if (!response.ok) throw new Error(body.trim());
  return body;
}
async function readState(id, seq, signal) {
  return JSON.parse(await readSessionJSON(id, 'state', seq, signal));
}
async function loadSnapshot(body, load, render) {
  body.replaceChildren(textElement('p', 'Loading…', 'detail-note'));
  try {
    body.replaceChildren(...render(await load()));
  } catch (error) {
    body.replaceChildren(textElement('p', 'Native reconstruction unavailable: ' + error.message, 'detail-note'));
  }
}
async function showHistory() {
  const id = state.currentSession;
  if (!id) return;
  markRow(state.rows.get(state.selectedRecordID), false);
  state.selectedRecordID = null;
  cancelContextLoad();
  state.detailRequest++;
  state.pendingSequence = null;
  $('#show-history').setAttribute('aria-pressed', 'true');
  $('#show-tree').setAttribute('aria-pressed', 'false');
  $('#show-routing').setAttribute('aria-pressed', 'false');
  const body = document.createElement('div');
  detail.replaceChildren(textElement('p', 'Session overview', 'detail-type'),
    textElement('h2', 'Session history', 'detail-title'), body);
  detail.scrollTop = 0;
  const snapshot = readState(id, 0);
  if ($('main').classList.contains('show-prompt')) refreshPromptPanel(undefined, () => snapshot);
  await loadSnapshot(body, () => snapshot, result => {
    const messages = result.history ?? [];
    return [textElement('p', 'Through step #' + result.seq + ' · Includes messages before compaction.', 'detail-note'),
      section('Messages · ' + messages.length, ...messageViews(messages))];
  });
}
function renderSessionTree(tree, id) {
  const nodes = Array.isArray(tree.nodes) ? tree.nodes : [];
  const bySeq = new Map(nodes.map(n => [n.seq, n]));
  const root = bySeq.get(1) ?? nodes[0];
  if (!root) return [textElement('p', 'No tree nodes recorded.', 'detail-note')];

  const compact = seq => {
    const node = bySeq.get(seq);
    if (!node) return [];
    const kids = (node.children || []).flatMap(compact);
    const keep = node.seq === 1 || node.seq === tree.head || !!node.label || kids.length > 1 ||
      ['message.append', 'context.compact', 'branch.summarize', 'context.edit'].includes(node.type);
    return keep ? [{node, children: kids}] : kids;
  };
  const roots = compact(root.seq);
  const list = document.createElement('ul');
  list.className = 'session-tree';
  const walk = (item, prefix, isLast, isRoot) => {
    const n = item.node;
    const nodePrefix = isRoot ? '' : prefix + (isLast ? '└─ ' : '├─ ');
    const childPrefix = isRoot ? '' : prefix + (isLast ? '   ' : '│  ');
    const li = document.createElement('li');
    li.className = 'tree-item' + (n.seq === tree.head ? ' is-head' : n.onBranch ? ' on-branch' : '');
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'tree-node';
    btn.addEventListener('click', () => selectEvent(id, n.seq));
    if (nodePrefix) btn.appendChild(textElement('span', nodePrefix, 'tree-branch'));
    btn.appendChild(textElement('span', n.seq === tree.head ? '●' : n.onBranch ? '◉' : '○', 'tree-dot'));
    btn.appendChild(textElement('span', '#' + n.seq, 'tree-seq'));
    btn.appendChild(textElement('span', eventViews.get(n.type)?.label ?? n.type, 'tree-type'));
    if (n.label) btn.appendChild(textElement('span', n.label, 'tree-label'));
    const rec = state.records[state.bySequence.get(n.seq)];
    const preview = rec ? describeStep(rec).preview : '';
    if (preview) btn.appendChild(textElement('span', preview, 'tree-preview'));
    if (n.seq === tree.head) btn.appendChild(textElement('span', 'HEAD', 'tree-head'));
    li.appendChild(btn);
    list.appendChild(li);
    item.children.forEach((child, idx) => walk(child, childPrefix, idx === item.children.length - 1, false));
  };
  roots.forEach((r, idx) => walk(r, '', idx === roots.length - 1, true));

  const usage = tree.totalUsage;
  const usageNote = usage && (usage.input || usage.output)
    ? ` · Total tokens: ${((usage.input || 0) + (usage.output || 0)).toLocaleString()}`
    : '';
  return [
    textElement('p', `${tree.branches || 1} branch(es) · Active head #${tree.head}${usageNote}`, 'detail-note'),
    section('Branch tree', list),
  ];
}
async function showTree() {
  const id = state.currentSession;
  if (!id) return;
  markRow(state.rows.get(state.selectedRecordID), false);
  state.selectedRecordID = null;
  cancelContextLoad();
  const generation = ++state.detailRequest;
  state.pendingSequence = null;
  $('#show-history').setAttribute('aria-pressed', 'false');
  $('#show-tree').setAttribute('aria-pressed', 'true');
  $('#show-routing').setAttribute('aria-pressed', 'false');
  const body = document.createElement('div');
  detail.replaceChildren(textElement('p', 'Session tree', 'detail-type'),
    textElement('h2', 'Branches', 'detail-title'), body);
  detail.scrollTop = 0;
  body.replaceChildren(textElement('p', 'Loading…', 'detail-note'));
  try {
    const response = await fetch('/api/sessions/' + encodeURIComponent(id) + '/tree');
    if (!response.ok) throw new Error(await response.text() || response.statusText);
    const tree = await response.json();
    if (state.currentSession !== id || state.detailRequest !== generation) return;
    body.replaceChildren(...renderSessionTree(tree, id));
  } catch (error) {
    if (state.currentSession === id && state.detailRequest === generation) {
      body.replaceChildren(textElement('p', 'Tree unavailable: ' + error.message, 'detail-note'));
    }
  }
}
function computeRoutingStats() {
  const fast = {total: 0, voice: 0, actions: new Map(), durations: [], tokens: 0};
  const turn = {total: 0, routed: 0, sticky: 0, escalated: 0, router: 0, fallback: 0, input: 0, cacheRead: 0, output: 0};
  const models = new Map();
  const trace = [];
  const countedTurns = new Set();
  for (const rec of state.records) {
    if (!supported(rec) || rec.type !== 'inference.start') continue;
    const p = rec.payload || {};
    if (p.purpose !== 'fast' && p.purpose !== 'turn') continue;
    const fin = state.inferences.get(rec.seq)?.finish?.payload;
    const model = p.request?.model || '(unknown)';
    const effort = p.request?.generation_options?.effort || '';
    const dur = Number.isFinite(fin?.duration_ms) ? fin.duration_ms : null;
    const u = fin?.usage || {};
    const inTok = Number.isFinite(u.input) ? u.input : 0;
    const cacheRead = Number.isFinite(u.cache_read) ? u.cache_read : 0;
    const outTok = Number.isFinite(u.output) ? u.output : 0;
    const key = model + '\0' + effort;
    let bucket = models.get(key);
    if (!bucket) models.set(key, bucket = {model, effort, calls: 0, durations: [], input: 0, cacheRead: 0, output: 0});
    bucket.calls++;
    if (dur !== null) bucket.durations.push(dur);
    bucket.input += inTok;
    bucket.cacheRead += cacheRead;
    bucket.output += outTok;

    const routeReason = p.route?.reason || '';
    if (p.purpose === 'fast') {
      fast.total++;
      if (routeReason.startsWith('fast-voice')) fast.voice++;
      if (dur !== null) fast.durations.push(dur);
      fast.tokens += inTok + outTok;
      const dec = fin?.outcome === 'success' ? parseFastOutput(fin?.output?.text, routeReason) : null;
      const act = dec?.action || (!fin ? 'PENDING' : fin.outcome === 'failure' ? 'ERROR' : fin.outcome === 'cancelled' ? 'CANCELLED' : 'RAW');
      fast.actions.set(act, (fast.actions.get(act) || 0) + 1);
      const detail = dec ? (dec.action + (dec.choice ? ' #' + dec.choice : '') + (dec.reason ? ' · ' + dec.reason : '')) : (act !== 'RAW' ? act : (routeReason || 'fast'));
      trace.push({seq: rec.seq, role: 'S1', model, effort, detail, dur, cachePct: null, failed: fin?.outcome === 'failure'});
    } else {
      turn.total++;
      turn.input += inTok;
      turn.cacheRead += cacheRead;
      turn.output += outTok;
      if (p.route) {
        const turnKey = p.turn_id || ('#' + rec.seq);
        if (!countedTurns.has(turnKey)) {
          countedTurns.add(turnKey);
          turn.routed++;
          if (routeReason.startsWith('sticky')) turn.sticky++;
          else if (routeReason.startsWith('escalate:')) turn.escalated++;
          else if (routeReason.startsWith('fallback')) turn.fallback++;
          else if (routeReason) turn.router++;
        }
      }
      const denom = inTok + cacheRead;
      const cachePct = cacheRead > 0 && denom > 0 ? Math.round((cacheRead * 100) / denom) : null;
      if (p.route) {
        trace.push({seq: rec.seq, role: 'S2', model, effort, detail: routeReason || 'turn', dur, cachePct, failed: fin?.outcome === 'failure'});
      }
    }
  }
  return {fast, turn, models: [...models.values()], trace};
}

function durationSummary(list) {
  if (!list.length) return undefined;
  const sorted = [...list].sort((a, b) => a - b);
  const avg = Math.round(sorted.reduce((a, b) => a + b, 0) / sorted.length);
  const p95 = sorted[Math.min(sorted.length - 1, Math.max(0, Math.ceil(sorted.length * 0.95) - 1))];
  return sorted.length > 1 ? `${avg} ms avg · ${p95} ms p95` : `${avg} ms`;
}

function renderRoutingPanel() {
  const id = state.currentSession;
  if (!id) return;
  const stats = computeRoutingStats();
  const nodes = [];
  if (stats.fast.total === 0 && stats.turn.total === 0) {
    nodes.push(textElement('p', 'No model inferences recorded in this session yet.', 'detail-note'));
  } else {
    const actionBreakdown = [...stats.fast.actions.entries()].map(([k, v]) => `${v} ${k}`).join(' · ');
    const cacheDenom = stats.turn.input + stats.turn.cacheRead;
    const cacheRatio = cacheDenom > 0 && stats.turn.cacheRead > 0
      ? `${Math.round((stats.turn.cacheRead * 100) / cacheDenom)}% (${stats.turn.cacheRead.toLocaleString()} read)`
      : undefined;
    const s2Breakdown = [
      stats.turn.sticky && `${stats.turn.sticky} sticky`,
      stats.turn.escalated && `${stats.turn.escalated} escalated`,
      stats.turn.router && `${stats.turn.router} router`,
      stats.turn.fallback && `${stats.turn.fallback} fallback`,
    ].filter(Boolean).join(' · ');

    nodes.push(section('Summary', fields([
      ['System 1 (Fast)', stats.fast.total ? `${stats.fast.total} call${stats.fast.total === 1 ? '' : 's'}${stats.fast.voice ? ` (${stats.fast.voice} voice)` : ''}` : '0 calls'],
      ['Fast actions', actionBreakdown || undefined],
      ['Fast latency', durationSummary(stats.fast.durations)],
      ['Fast tokens', stats.fast.tokens ? stats.fast.tokens.toLocaleString() : undefined],
      ['System 2 (Turn)', `${stats.turn.total} call${stats.turn.total === 1 ? '' : 's'}${stats.turn.routed ? ` (${stats.turn.routed} routed)` : ''}`],
      ['Routing outcomes', s2Breakdown || undefined],
      ['Prompt cache hit', cacheRatio],
    ])));

    if (stats.models.length > 0) {
      const list = document.createElement('ul');
      list.className = 'routing-list';
      for (const m of stats.models) {
        const li = document.createElement('li');
        li.className = 'routing-model-row';
        li.appendChild(textElement('span', m.effort ? `${m.model} (${m.effort})` : m.model, 'routing-model-name'));
        const meta = [
          `${m.calls}×`,
          durationSummary(m.durations),
          m.cacheRead > 0 ? `${m.cacheRead.toLocaleString()} cache` : '',
          (m.input + m.output) > 0 ? `${(m.input + m.output).toLocaleString()} tok` : '',
        ].filter(Boolean).join(' · ');
        li.appendChild(textElement('span', meta, 'routing-model-meta'));
        list.appendChild(li);
      }
      nodes.push(section('Models & efforts', list));
    }

    if (stats.trace.length > 0) {
      const list = document.createElement('ul');
      list.className = 'routing-list';
      for (const step of stats.trace) {
        const li = document.createElement('li');
        const btn = textElement('button', '', 'routing-trace-row');
        btn.type = 'button';
        btn.addEventListener('click', () => selectEvent(id, step.seq));
        btn.appendChild(textElement('span', '#' + step.seq, 'step-seq'));
        btn.appendChild(textElement('span', step.role, 'routing-badge ' + (step.role === 'S1' ? 'is-s1' : 'is-s2')));
        btn.appendChild(textElement('span', step.effort ? `${step.model} (${step.effort})` : step.model, 'routing-trace-model'));
        btn.appendChild(textElement('span', step.detail, step.failed ? 'routing-trace-detail failed' : 'routing-trace-detail'));
        const tail = [step.cachePct !== null ? `${step.cachePct}% cache` : '', step.dur !== null ? `${step.dur} ms` : ''].filter(Boolean).join(' · ');
        if (tail) btn.appendChild(textElement('span', tail, 'routing-trace-meta'));
        li.appendChild(btn);
        list.appendChild(li);
      }
      nodes.push(section('Routing trace · ' + stats.trace.length, list));
    }
  }
  detail.replaceChildren(
    textElement('p', 'Auto routing observability', 'detail-type'),
    textElement('h2', 'Auto routing', 'detail-title'),
    ...nodes,
  );
}

function showRouting() {
  const id = state.currentSession;
  if (!id) return;
  markRow(state.rows.get(state.selectedRecordID), false);
  state.selectedRecordID = null;
  cancelContextLoad();
  state.detailRequest++;
  state.pendingSequence = null;
  $('#show-history').setAttribute('aria-pressed', 'false');
  $('#show-tree').setAttribute('aria-pressed', 'false');
  $('#show-routing').setAttribute('aria-pressed', 'true');
  renderRoutingPanel();
  detail.scrollTop = 0;
}

async function showDetail(index) {
  const rec = state.records[index]; if (!rec) return;
  const id = state.currentSession, key = rec._key;
  markRow(state.rows.get(state.selectedRecordID), false);
  state.selectedRecordID = key;
  markRow(state.rows.get(key), true);
  state.detailRequest++;
  state.pendingSequence = null;
  $('#show-history').setAttribute('aria-pressed', 'false');
  $('#show-tree').setAttribute('aria-pressed', 'false');
  $('#show-routing').setAttribute('aria-pressed', 'false');
  const eventType = textElement('p', '#' + display(rec.seq ?? '?') + ' · ' + display(rec.type || 'Unknown event'), 'detail-type');
  const title = textElement('h2', describeStep(rec).label, 'detail-title');
  const meta = fields([['Time', formatTime(rec.time)], ['Source', eventReference(rec.source, id)]]);
  cancelContextLoad();
  const hasSequence = supported(rec) && Number.isSafeInteger(rec.seq) && rec.seq > 0;
  const controller = hasSequence ? new AbortController() : null;
  state.contextAbort = controller;
  let snapshot;
  const load = controller ? () => snapshot ??= readState(id, rec.seq, controller.signal) : null;
  state.selectedState = load;
  const request = load && rec.type === 'inference.start' ? document.createElement('div') : null;
  const response = supported(rec) && rec.type === 'inference.finish' ? rec : null;
  const output = request || response ? document.createElement('div') : null;
  const panels = [];
  if (request) panels.push(detailGroup('Model input', 'Formatted view of the request. Expand Raw SDK request to see the original message and block boundaries.',
    request, rawRequest(() => readSessionJSON(id, 'request', rec.seq, controller.signal))));
  if (output) {
    panels.push(detailGroup('Model output', '', output));
    state.outputPanel = {node: output, start: inferenceStart(rec), finish: response, rendered: null};
    updateModelOutput();
  }
  if (load && !request) panels.push(contextPanel(load, !response));
  detail.replaceChildren(eventType, title, ...panels, eventPanel(rec, id, meta), rawBatch(rec));
  detail.scrollTop = 0;
  if ($('main').classList.contains('show-prompt')) refreshPromptPanel(rec);
  if (request) await loadSnapshot(request, load, result => result.request
    ? [...(rec.payload?.purpose === 'recall' ? recallRequestNodes(result.request) : []), ...requestNodes(result.request)]
    : [textElement('p', 'No model request was recorded for this step.', 'detail-note')]);
}
async function refreshPromptPanel(rec, load = rec ? state.selectedState : () => readState(state.currentSession, 0)) {
  const id = state.currentSession, key = state.selectedRecordID;
  const generation = ++state.promptRequest;
  const current = () => state.currentSession === id && state.selectedRecordID === key && generation === state.promptRequest;
  const body = $('#prompt-body');
  const scope = rec ? (rec.type === 'inference.start' ? 'Request at step #' : 'Context after step #') + (rec.seq ?? '?') : 'Latest session context';
  $('#prompt-meta').textContent = scope;
  if (rec && !load) {
    body.replaceChildren(textElement('p', 'No native context for this record.', 'detail-note'));
    return;
  }
  body.replaceChildren(textElement('p', 'Loading…', 'detail-note'));
  try {
    const snapshot = await load();
    if (current()) body.replaceChildren(...promptNodes(rec?.type === 'inference.start' ? snapshot.request : snapshot.context));
  } catch (error) {
    if (current()) body.replaceChildren(textElement('p', 'Native reconstruction unavailable: ' + error.message, 'detail-note'));
  }
}
function togglePrompt(show) {
  $('main').classList.toggle('show-prompt', show);
  $('#toggle-prompt').setAttribute('aria-expanded', String(show));
  if (show && state.currentSession) refreshPromptPanel(state.records.find(r => r._key === state.selectedRecordID));
  if (!show) ++state.promptRequest;
}
function toggleDetailWidth(wide) {
  $('main').classList.toggle('detail-wide', wide);
  const button = $('#detail-expand');
  const label = wide ? 'Restore details width' : 'Expand details';
  button.title = label;
  button.setAttribute('aria-label', label);
  button.setAttribute('aria-expanded', String(wide));
}
$('#detail-expand').addEventListener('click', () => toggleDetailWidth(!$('main').classList.contains('detail-wide')));
$('#show-history').addEventListener('click', showHistory);
$('#show-tree').addEventListener('click', showTree);
$('#show-routing').addEventListener('click', showRouting);
$('#toggle-prompt').addEventListener('click', () => togglePrompt(!$('main').classList.contains('show-prompt')));
$('#prompt-close').addEventListener('click', () => togglePrompt(false));
$('#prompt-backdrop').addEventListener('click', () => togglePrompt(false));
$('#prompt-expand').addEventListener('click', () => {
  const main = $('main'), wide = !main.classList.contains('prompt-wide');
  main.classList.toggle('prompt-wide', wide);
  $('#prompt-expand').setAttribute('aria-pressed', String(wide));
});
document.addEventListener('keydown', event => {
  if (event.key !== 'Escape' || event.defaultPrevented) return;
  if ($('main').classList.contains('show-prompt')) togglePrompt(false);
  else if ($('main').classList.contains('detail-wide')) toggleDetailWidth(false);
  else return;
  event.preventDefault();
});
for (const [id, kind] of Object.entries({'filter-state':'state','filter-tools':'tool','filter-system':'system',
  'filter-inference':'inference','filter-message':'message','filter-hook':'hook','filter-permission':'permission'})) {
  $('#' + id).addEventListener('change', event => {
    state.filters[kind] = event.target.checked;
    renderTimeline();
  });
}
const initialSession = new URL(location.href).searchParams.get('session');
if (initialSession) openSession(initialSession);
loadSessions();
