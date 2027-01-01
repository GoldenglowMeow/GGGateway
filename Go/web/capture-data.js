'use strict';

// Keep native parsing for ordinary captures. JSON's reviver source and
// rawJSON handle integer IDs on new engines. Older WebViews need a token
// pass. Escape literal leading NULs so no user string can become a number.
const hasRawNumbers = typeof JSON.rawJSON === 'function' &&
  JSON.parse('1', (_, v, ctx) => ctx?.source === '1');
const largeInteger = s => /^-?\d{16,}$/.test(s) && !Number.isSafeInteger(Number(s));
function mapExactTokens(text, encode) {
  const tokens = /"(?:\\.|[^"\\])*"|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g;
  return text.replace(tokens, (token, pos) => {
    if (token[0] !== '"')
      return encode && largeInteger(token) ? '"\\u0000' + token + '"' : token;
    if (!token.startsWith('"\\u0000')) return token;
    let end = pos + token.length;
    while (/\s/.test(text[end])) end++;
    if (text[end] === ':') return token;
    if (encode) return '"\\u0000' + token.slice(1);
    const rest = token.slice(7, -1);
    return rest.startsWith('\\u0000') ? '"' + rest + '"' : rest;
  });
}
function parseExactJSON(text) {
  if (!/(?:^|[:\[,])\s*-?\d{16}/.test(text)) return JSON.parse(text);
  if (hasRawNumbers)
    return JSON.parse(text, (_, value, ctx) =>
      typeof value === 'number' && !Number.isSafeInteger(value) && largeInteger(ctx?.source)
        ? BigInt(ctx.source) : value);
  return JSON.parse(mapExactTokens(text, true), (_, v) =>
    typeof v !== 'string' || v[0] !== '\0' ? v : v[1] === '\0' ? v.slice(1) : BigInt(v.slice(1)));
}
function stringifyExactJSON(value, space, replacer) {
  if (!replacer) {
    try { return JSON.stringify(value, null, space); }
    catch (err) { if (!(err instanceof TypeError)) throw err; }
  }
  let tagged = false;
  const text = JSON.stringify(value, function (k, v) {
    if (replacer) v = replacer.call(this, k, v);
    if (typeof v === 'bigint') {
      if (hasRawNumbers) return JSON.rawJSON(String(v));
    } else if (hasRawNumbers || typeof v !== 'string' || v[0] !== '\0') return v;
    tagged = true;
    return '\0' + v;
  }, space);
  return tagged ? mapExactTokens(text, false) : text;
}

// A terminal Responses event already contains the full output, including
// annotations and generated images. Never append its text to earlier deltas.
function mergeResponses(frames) {
  const terminal = frames.at(-1)?.response;
  if (terminal?.output?.length) return stringifyExactJSON(terminal);
  let response = {};
  const output = new Map();
  for (const f of frames) {
    if (f.response) response = f.response;
    if (f.type === 'error') response = { ...response, status: 'failed', error: f.error || f };
    if (f.item && (f.type === 'response.output_item.added' || f.type === 'response.output_item.done'))
      output.set(f.output_index, f.item);
    // A disconnected stream may only have an initial item and partial text.
    const item = output.get(f.output_index);
    if (!item) continue;
    if (f.type === 'response.function_call_arguments.delta') item.arguments = (item.arguments || '') + f.delta;
    if (f.type === 'response.reasoning_summary_part.added') (item.summary ??= []).push(f.part);
    if (f.type === 'response.content_part.added') (item.content ??= []).push(f.part);
    if (f.type === 'response.output_text.delta' || f.type === 'response.reasoning_summary_text.delta') {
      const part = f.type === 'response.output_text.delta' ? item.content?.[f.content_index] : item.summary?.[f.summary_index];
      if (part) part.text += f.delta;
    }
  }
  if (!response.output?.length && output.size)
    response.output = [...output].sort(([a], [b]) => a - b).map(([, item]) => item);
  return stringifyExactJSON(response);
}

function appendStepContent(parts, part) {
  const prev = parts.at(-1);
  if (part.type === 'text' && prev?.type === 'text') prev.text += part.text;
  else parts.push(part);
}
// The input has already passed JSON.parse. Slice a top-level member without
// passing its numeric literals through Number (also works on older WebViews).
function rawObjectMember(json, key) {
  let depth = 0, start = -1;
  for (let i = 0; i < json.length; i++) {
    const ch = json[i];
    if (ch === '"') {
      const from = i;
      while (++i < json.length && json[i] !== '"') if (json[i] === '\\') i++;
      if (depth !== 1 || start >= 0) continue;
      let j = i + 1;
      while (/\s/.test(json[j])) j++;
      if (json[j] === ':' && JSON.parse(json.slice(from, i + 1)) === key) start = j + 1;
    } else if (depth === 1 && start >= 0 && (ch === ',' || ch === '}')) {
      return json.slice(start, i).trim();
    } else if (ch === '{' || ch === '[') depth++;
    else if (ch === '}' || ch === ']') depth--;
  }
}
// Append only validated JSON values. Keep arguments as JSON, never as a
// quoted string, and avoid sentinel strings that might also occur in a prompt.
function withRawMember(object, key, raw) {
  const head = stringifyExactJSON({ ...object, [key]: undefined }).slice(0, -1);
  return head + (head.length === 1 ? '' : ',') + stringifyExactJSON(key) + ':' + raw + '}';
}
// Interactions only sends metadata in interaction.completed. Assemble steps
// by index so concurrent function calls keep their own argument fragments.
function mergeInteractions(frames, sources) {
  let interaction = {};
  const steps = new Map(), args = new Map(), rawSteps = new Map();
  for (const [position, f] of frames.entries()) {
    if (f.interaction) interaction = { ...interaction, ...f.interaction };
    if (f.event_type === 'interaction.status_update') interaction.status = f.status;
    if (f.error) interaction = { ...interaction, status: 'failed', error: f.error };
    if (f.event_type === 'step.start') {
      steps.set(f.index, f.step);
      const source = sources?.[position];
      if (f.step?.type === 'function_call' && source && /\d{16}/.test(source)) {
        const step = rawObjectMember(source, 'step');
        if (step) rawSteps.set(f.index, step);
      }
    }
    if (f.event_type !== 'step.delta') continue;
    const step = steps.get(f.index), delta = f.delta;
    if (!step || !delta) continue;
    if (delta.type === 'arguments_delta') args.set(f.index, (args.get(f.index) || '') + delta.arguments);
    else if (delta.type === 'thought_signature') step.signature = delta.signature;
    else if (delta.type === 'thought_summary') appendStepContent((step.summary ??= []), delta.content);
    else if (delta.type === 'text_annotation_delta') {
      const part = step.content?.at(-1);
      if (part?.type === 'text') (part.annotations ??= []).push(...(delta.annotations || []));
    } else if (step.type === 'model_output') appendStepContent((step.content ??= []), delta);
    else if (step.type === delta.type) steps.set(f.index, { ...step, ...delta });
  }
  for (const [index, raw] of args) {
    try {
      JSON.parse(raw);
      rawSteps.set(index, withRawMember(steps.get(index), 'arguments', raw));
    } catch {
      steps.get(index).arguments = raw;
    }
  }
  if (interaction.steps?.length) return stringifyExactJSON(interaction);
  const ordered = [...steps].sort(([a], [b]) => a - b);
  if (!rawSteps.size) return stringifyExactJSON({ ...interaction, steps: ordered.map(([, step]) => step) });
  const items = ordered.map(([index, step]) => rawSteps.get(index) ?? stringifyExactJSON(step));
  return withRawMember(interaction, 'steps', '[' + items.join(',') + ']');
}
function mergeClient(parts) {
  if (!parts.length) return '';
  try {
    const frames = parts.map(parseExactJSON);
    if (frames.some((f) => f.type?.startsWith('response.'))) return mergeResponses(frames);
    if (frames.some((f) => /^(interaction|step)\./.test(f.event_type))) return mergeInteractions(frames, parts);
    if (parts.length < 2) return '';
    let result,
      content = '',
      thought = '',
      tools = [],
      finish,
      usage,
      annotations = [];
    const gem = frames.some((f) => Array.isArray(f.candidates));
    if (gem) {
      const merged = [],
        candidate = { index: 0 };
      result = {};
      for (const frame of frames) {
        const { candidates, ...meta } = frame;
        Object.assign(result, meta);
        for (const c of candidates || []) {
          const { content, ...other } = c;
          Object.assign(candidate, other);
          for (const part of content?.parts || []) {
            const prev = merged.at(-1);
            if (
              prev?.text != null &&
              part.text != null &&
              !!prev.thought === !!part.thought &&
              !prev.thoughtSignature
            ) {
              prev.text += part.text;
              if (part.thoughtSignature) prev.thoughtSignature = part.thoughtSignature;
            } else merged.push(part);
          }
        }
      }
      if (merged.length) candidate.content = { role: 'model', parts: merged };
      if (Object.keys(candidate).length > 1) result.candidates = [candidate];
    } else {
      if (!frames.some((x) => x.choices?.[0]?.delta)) return '';
      const { id, created, model } = frames[0];
      result = { id, created, model, object: 'chat.completion' };
      for (const f of frames) {
        const choice = f.choices?.[0];
        const d = choice?.delta || {};
        content += d.content || '';
        thought += d.reasoning_content || '';
        for (const tool of d.tool_calls || []) {
          const { index, ...rest } = tool;
          if (index != null && tools[index]?.function)
            tools[index].function.arguments += tool.function?.arguments || '';
          else tools.push(rest);
        }
        if (d.annotations) annotations.push(...d.annotations);
        finish = choice?.finish_reason ?? finish;
        usage = f.usage ?? usage;
      }
      const msg = { role: 'assistant', content: content || (!tools.length ? '' : null) };
      if (thought) msg.reasoning_content = thought;
      if (tools.length) msg.tool_calls = tools;
      if (annotations.length) msg.annotations = annotations;
      result.choices = [{ index: 0, message: msg, finish_reason: finish }];
      if (usage) result.usage = usage;
    }
    return stringifyExactJSON(result);
  } catch {
    return '';
  }
}

// Keep transport heartbeats in the raw capture only, as with SSE comments.
const geminiHeartbeat = '{"candidates":[{"content":{"parts":[{"text":""}],"role":"model"},"index":0}]}';
function fragments(text, upstream) {
  if (!text) return [];
  if (upstream) text = text.trimStart().replace(/^\)\]\}\x27\s*/, '');
  if (/^\s*(?:data:|event:|id:|retry:|:)/.test(text))
    return text
      .trim()
      .split(/\r?\n\r?\n/)
      .map((block) => block.split(/\r?\n/).filter((line) => line.startsWith('data:'))
        .map((line) => line.slice(5).trim()).join('\n'))
      .filter((data) => data && data !== '[DONE]');
  try {
    const x = parseExactJSON(text);
    if (Array.isArray(x)) {
      const a = upstream ? x.flatMap((row) => (Array.isArray(row) ? row : [row])) : x;
      const parts = [];
      for (const v of a) {
        const encoded = stringifyExactJSON(v);
        if (upstream || encoded !== geminiHeartbeat) parts.push(encoded);
      }
      return parts;
    }
  } catch {}
  return [];
}
function capParts(v) {
  const d = v.data || {};
  return d.upstreamRounds || [d];
}

const preparedCaptures = new WeakMap();
function responsePack(raw = '', headers, upstream = false, merged = '') {
  let parts, combined;
  return {
    raw, headers,
    get fragments() {
      return (parts ??= raw.length <= 4194304 ? fragments(raw, upstream) : []);
    },
    get merged() {
      return upstream ? merged : (combined ??= mergeClient(this.fragments));
    },
  };
}
function capturePacks(x) {
  if (preparedCaptures.has(x)) return preparedCaptures.get(x);
  const d = x.data || {};
  const packs = {
    request: {
      raw: d.request || (x.method || 'GET') + ' ' + (x.path || '/') + ' HTTP/1.1',
      headers: d.requestHeaders,
      archivePart: x.requestParts?.[0] ? 0 : null,
      archiveChunks: x.requestParts?.[0] || 0,
      fullLoaded: false,
      fullPending: false,
      fullError: '',
      title: isUpstreamControl(x) ? '发往上游' : null,
    },
    response: x.stream
      ? responsePack(d.response, d.responseHeaders)
      : { raw: d.response || '', headers: d.responseHeaders },
  };
  if (isUpstreamControl(x)) packs.response.title = '上游响应';
  const rounds = capParts(x);
  if (rounds.some((r) => r.sent || r.upstream || r.deferredUpstream)) {
    packs.rounds = rounds.map((r, i) => ({
      sent: {
        raw: r.sent || '',
        archivePart: x.requestParts?.[i + 1] ? i + 1 : null,
        archiveChunks: x.requestParts?.[i + 1] || 0,
        fullLoaded: false,
        fullPending: false,
        fullError: '',
      },
      upstream: r.deferredUpstream ? { deferred: true } : responsePack(r.upstream, undefined, true, r.merged),
    }));
  }
  preparedCaptures.set(x, packs);
  return packs;
}
