'use strict';

let viewSides = {
  request: 'request',
  response: 'response',
  format: 'merged',
  round: 0,
  tab: 'request',
  find: '',
  index: 0,
};
let findTimer = 0;
function clearFindTimer() {
  if (!findTimer) return;
  clearTimeout(findTimer);
  findTimer = 0;
}
function resetViewer() {
  clearFindTimer();
  viewSides = {
    request: 'request',
    response: 'response',
    format: 'merged',
    round: 0,
    tab: 'request',
    find: '',
    index: 0,
  };
}
const sideTitles = { request: '客户端请求', sent: '发往上游', upstream: '上游响应', response: '返回客户端' };
const AUTO_LOAD_ARCHIVE_CHUNKS = 16; // <= ~4 MB auto-loads inside the expanded viewer

async function loadArchivedRequest(x, force = false) {
  const viewerOpen = phone() ? pane === 'request' && viewSides.tab === 'request' : $('#viewer')?.open;
  if (!viewerOpen) return;
  const side = viewSides.request;
  const round = viewSides.round;
  const pack = selectedPack(capturePacks(x), side);
  if (!pack || pack.archivePart == null || pack.fullLoaded || pack.fullPending) return;
  if (!force && (pack.fullError || pack.archiveChunks > AUTO_LOAD_ARCHIVE_CHUNKS)) return;
  pack.fullPending = true;
  pack.fullError = '';
  const targetPart = pack.archivePart;
  if (force) refreshViewer('request');
  try {
    const blob = await api('exportCapture', { id: x.id, part: targetPart }, detailTask?.signal);
    const text = typeof blob === 'string' ? blob : await blob.text();
    pack.raw = text;
    pack.fullLoaded = true;
  } catch (e) {
    if (e.name === 'AbortError') return;
    pack.fullError = e.message || '加载完整请求失败';
  } finally {
    pack.fullPending = false;
  }
  const stillOpen = phone() ? pane === 'request' && viewSides.tab === 'request' : $('#viewer')?.open;
  if (
    selectedCapture() === x &&
    stillOpen &&
    viewSides.request === side &&
    (side !== 'sent' || viewSides.round === round)
  ) {
    refreshViewer('request');
  }
}

async function loadUpstream(x) {
  if (viewSides.response !== 'upstream' || (phone() && viewSides.tab !== 'response')) return;
  const round = viewSides.round;
  const slot = capturePacks(x).rounds?.[round];
  const pack = slot?.upstream;
  if (!pack?.deferred || pack.pending || pack.error) return;
  pack.pending = true;
  try {
    const data = await api('detail', { kind: 'captures', id: x.id, view: 'upstream', round }, detailTask?.signal);
    slot.upstream = responsePack(data.upstream, undefined, true, data.merged);
  } catch (e) {
    if (e.name === 'AbortError') return;
    pack.error = e.message;
  } finally {
    pack.pending = false;
  }
  // Switching round, opening another capture or closing the viewer may all
  // happen while the merge is in flight. Never repaint a different selection.
  if (selectedCapture() === x && viewSides.response === 'upstream' && viewSides.round === round &&
      (phone() ? pane === 'request' && viewSides.tab === 'response' : $('#viewer').open)) {
    refreshViewer('response');
  }
}

const SAFE_IMAGE_MIMES = new Set([
  'image/png',
  'image/jpeg',
  'image/jpg',
  'image/webp',
  'image/gif',
  'image/avif',
  'image/bmp',
]);
const viewerMedia = new Map();
const mediaBuckets = { request: [], response: [], preview: [], global: [] };
let mediaSeq = 0;
let activeMediaBucket = 'global';

function clearMediaBucket(bucket) {
  const ids = mediaBuckets[bucket];
  if (!ids?.length) return;
  for (const id of ids) {
    const entry = viewerMedia.get(id);
    if (entry?.blobUrl && typeof URL !== 'undefined' && typeof URL.revokeObjectURL === 'function') {
      URL.revokeObjectURL(entry.blobUrl);
    }
    viewerMedia.delete(id);
  }
  mediaBuckets[bucket] = [];
}
function withMediaBucket(bucket, fn) {
  const prev = activeMediaBucket;
  clearMediaBucket(bucket);
  activeMediaBucket = bucket;
  try {
    return fn();
  } finally {
    activeMediaBucket = prev;
  }
}
function looksLikeBase64(text) {
  const len = text.length;
  if (len < 64) return false;
  const pat = /^[A-Za-z0-9+/=\r\n_-]+$/;
  if (len <= 256) return pat.test(text);
  const mid = (len >> 1) - 32;
  return pat.test(text.slice(0, 128)) && pat.test(text.slice(mid, mid + 64)) && pat.test(text.slice(len - 64));
}
function normalizeBase64(b64) {
  let s = b64.replace(/\s+/g, '');
  if (s.includes('-') || s.includes('_')) {
    s = s.replace(/-/g, '+').replace(/_/g, '/');
    while (s.length % 4) s += '=';
  }
  return s;
}
function approxBase64Bytes(cleanB64) {
  const pad = cleanB64.endsWith('==') ? 2 : cleanB64.endsWith('=') ? 1 : 0;
  return Math.max(0, Math.floor((cleanB64.length * 3) / 4) - pad);
}
function base64ToBlobUrl(mime, cleanB64) {
  try {
    if (typeof atob === 'function' && typeof Blob !== 'undefined' && typeof URL !== 'undefined' && typeof URL.createObjectURL === 'function') {
      const bin = atob(cleanB64);
      const bytes = new Uint8Array(bin.length);
      for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
      return URL.createObjectURL(new Blob([bytes], { type: mime }));
    }
  } catch {}
  return '';
}
function parseMediaValue(value, siblingMime = '') {
  if (typeof value !== 'string' || value.length < 64) return null;
  if (value.startsWith('data:')) {
    const m = /^data:([a-z0-9.+-]+\/[a-z0-9.+-]+);base64,([A-Za-z0-9+/=\r\n_-]{64,})$/i.exec(value);
    if (!m) return null;
    const mime = m[1].toLowerCase();
    const isImage = SAFE_IMAGE_MIMES.has(mime);
    if (!isImage && m[2].length < 2048) return null;
    return { mime, b64: m[2], raw: value, isImage };
  }
  if (value.startsWith('![')) {
    const m = /^!\[[^\]]*\]\((data:(image\/(?:png|jpeg|jpg|webp|gif|avif|bmp));base64,([A-Za-z0-9+/=\r\n_-]{64,}))\)$/i.exec(value);
    if (m) return { mime: m[2].toLowerCase(), b64: m[3], raw: value, isImage: true };
  }
  if (siblingMime) {
    const mime = siblingMime.trim().toLowerCase();
    const isImage = SAFE_IMAGE_MIMES.has(mime);
    if ((isImage || value.length >= 2048) && looksLikeBase64(value)) {
      return { mime, b64: value, raw: value, isImage };
    }
  }
  return null;
}
function mediaLabel(mime, bytes) {
  const shortMime = mime.startsWith('image/')
    ? mime.slice(6).replace('jpeg', 'jpg').toUpperCase() + ' 图片'
    : mime.toUpperCase();
  return shortMime + ' · ' + captureSize(bytes);
}
function registerMedia(info) {
  const id = 'm' + ++mediaSeq;
  const cleanB64 = normalizeBase64(info.b64);
  const bytes = approxBase64Bytes(cleanB64);
  const blobUrl = info.isImage ? base64ToBlobUrl(info.mime, cleanB64) : '';
  const src = blobUrl || (info.isImage ? 'data:' + info.mime + ';base64,' + cleanB64 : '');
  const label = mediaLabel(info.mime, bytes);
  viewerMedia.set(id, { ...info, id, bytes, blobUrl, src, label });
  (mediaBuckets[activeMediaBucket] ||= []).push(id);
  return viewerMedia.get(id);
}
function renderMediaWidget(info) {
  const entry = registerMedia(info);
  const actions =
    '<span class="mediaActions">' +
    act('toggleBase64:' + entry.id, '查看 Base64', 'link mediaToggle') +
    act('copyMedia:' + entry.id, '复制 Base64', 'link') +
    '</span>';
  if (entry.isImage) {
    return (
      '<span class="mediaField" data-media-id="' + entry.id + '">' +
      '<span class="mediaCard">' +
      '<button type="button" class="mediaThumbBtn" data-action="zoomMedia:' + entry.id + '" title="点击查看大图">' +
      '<img class="mediaThumb" src="' + esc(entry.src) + '" alt="' + esc(entry.label) + '" loading="lazy">' +
      '</button>' +
      '<span class="mediaMeta"><span class="mediaBadge">' + esc(entry.label) + '</span>' + actions + '</span>' +
      '</span><span class="mediaRaw" hidden></span></span>'
    );
  }
  return (
    '<span class="mediaField" data-media-id="' + entry.id + '">' +
    '<span class="mediaPill"><span class="mediaBadge">' + esc(entry.label) + '</span>' + actions + '</span>' +
    '<span class="mediaRaw" hidden></span></span>'
  );
}
function renderJsonStringValue(value, siblingMime = '') {
  const direct = parseMediaValue(value, siblingMime);
  if (direct) return renderMediaWidget(direct);
  if (value.includes('data:image/') && value.includes(';base64,')) {
    const re = /(?:!\[[^\]]*\]\()?(data:(image\/(?:png|jpeg|jpg|webp|gif|avif|bmp));base64,([A-Za-z0-9+/=]{64,}))\)?/gi;
    let last = 0, out = '', matched = false, m;
    while ((m = re.exec(value))) {
      matched = true;
      if (m.index > last) out += '<span class="str">' + codeText(JSON.stringify(value.slice(last, m.index))) + '</span>';
      out += renderMediaWidget({ mime: m[2].toLowerCase(), b64: m[3], raw: m[1], isImage: true });
      last = m.index + m[0].length;
    }
    if (matched) {
      if (last < value.length) out += '<span class="str">' + codeText(JSON.stringify(value.slice(last))) + '</span>';
      return out;
    }
  }
  return '<span class="str">' + codeText(JSON.stringify(value)) + '</span>';
}

const MAX_TREE_NODES = 4000;
function withinTreeBudget(root, limit = MAX_TREE_NODES) {
  if (root === null || typeof root !== 'object') return true;
  const stack = [root];
  let count = 0;
  while (stack.length) {
    const cur = stack.pop();
    if (++count > limit) return false;
    if (Array.isArray(cur)) {
      if (count + cur.length > limit) return false;
      for (let i = cur.length - 1; i >= 0; i--) {
        const item = cur[i];
        if (item !== null && typeof item === 'object') stack.push(item);
        else if (++count > limit || (typeof item === 'number' && Math.abs(item) > Number.MAX_SAFE_INTEGER)) return false;
      }
    } else {
      const values = Object.values(cur);
      if (count + values.length > limit) return false;
      for (let i = values.length - 1; i >= 0; i--) {
        const item = values[i];
        if (item !== null && typeof item === 'object') stack.push(item);
        else if (++count > limit || (typeof item === 'number' && Math.abs(item) > Number.MAX_SAFE_INTEGER)) return false;
      }
    }
  }
  return true;
}
function codeHtml(value, comma = '', siblingMime = '') {
  if (value !== null && typeof value === 'object') {
    const array = Array.isArray(value),
      entries = Object.entries(value),
      start = array ? '[' : '{',
      end = array ? ']' : '}';
    if (!entries.length) return start + end + comma;
    const objMime = !array
      ? (typeof value.mimeType === 'string' ? value.mimeType : typeof value.mime_type === 'string' ? value.mime_type : '')
      : '';
    const pairMime =
      array &&
      value.length === 2 &&
      typeof value[0] === 'string' &&
      /^[a-z0-9.+-]+\/[a-z0-9.+-]+$/i.test(value[0]) &&
      typeof value[1] === 'string' &&
      value[1].length >= 64
        ? value[0]
        : '';
    const lines = entries
      .map(([key, item], i) => {
        const label = array ? '' : '<b>' + esc(JSON.stringify(key)) + '</b>: ';
        let childMime = !array ? (key === 'data' ? objMime : '') : i === 1 ? pairMime : '';
        if (key === 'result' && value.type === 'image_generation_call')
          childMime = 'image/' + (value.output_format || 'png');
        return (
          '<div class="codeLine' + (entries.length >= 8 ? ' lazyLine' : '') + '">' +
          label + codeHtml(item, i === entries.length - 1 ? '' : ',', childMime) + '</div>'
        );
      })
      .join('');
    return (
      '<details class="node" open><summary>' +
      start +
      '<span class="collapsedCount"> … ' +
      entries.length +
      ' 项 ' +
      end +
      comma +
      '</span></summary><div class="codeNest">' +
      lines +
      '</div>' +
      end +
      comma +
      '</details>'
    );
  }
  if (typeof value === 'string') return renderJsonStringValue(value, siblingMime) + comma;
  return '<span class="lit">' + codeText(JSON.stringify(value)) + '</span>' + comma;
}
// Keep every character in the document (including offscreen search targets),
// while letting the browser lay out long strings in independent blocks.
function codeText(text) {
  if (text.length <= 16384) return esc(text);
  let html = '<span class="codeRuns">';
  for (let start = 0, end; start < text.length; start = end) {
    end = Math.min(start + 4096, text.length);
    if (end < text.length) {
      const lineEnd = text.slice(start + 3072, end).lastIndexOf('\n');
      if (lineEnd >= 0) end = start + 3072 + lineEnd + 1;
      else if (text[end - 1] === '\r' && text[end] === '\n') end++;
      else if (text.charCodeAt(end) >= 0xdc00 && text.charCodeAt(end) <= 0xdfff) end--;
    }
    html += '<span>' + esc(text.slice(start, end)) + '</span>';
  }
  return html + '</span>';
}
// Fault-tolerant streaming JSON formatter & highlighter. Works identically on
// valid huge JSON (>4000 nodes) and truncated previews without requiring JSON.parse.
function formatJsonLexical(input, { inlineMedia = true, chunked = true } = {}) {
  let text = String(input ?? '');
  let footer = '';
  const footMatch = /\n…（[^）]+）\s*$/.exec(text);
  if (footMatch) {
    footer = footMatch[0].trim();
    text = text.slice(0, footMatch.index);
  }
  const n = text.length;
  const runs = [];
  let cur = [];
  let curBytes = 0;
  let curLines = 0;
  const push = (html, rawLen = 1, nl = 0) => {
    cur.push(html);
    curBytes += rawLen;
    curLines += nl;
  };
  const maybeSplit = () => {
    if (chunked && (curLines >= 64 || curBytes >= 4096)) {
      runs.push('<span>' + cur.join('') + '</span>');
      cur = [];
      curBytes = 0;
      curLines = 0;
    }
  };
  const nextNonSpace = (pos) => {
    while (pos < n) {
      const c = text.charCodeAt(pos);
      if (c !== 32 && c !== 9 && c !== 10 && c !== 13) return pos;
      pos++;
    }
    return n;
  };
  const stack = [];
  const indent = () => '  '.repeat(Math.min(stack.length, 32));
  let i = 0;
  while (i < n) {
    const ch = text[i];
    if (ch === ' ' || ch === '\t' || ch === '\n' || ch === '\r') {
      i++;
      continue;
    }
    if (ch === '{' || ch === '[') {
      const closeChar = ch === '{' ? '}' : ']';
      const nxt = nextNonSpace(i + 1);
      if (nxt < n && text[nxt] === closeChar) {
        push(ch + closeChar, 2);
        i = nxt + 1;
        continue;
      }
      stack.push({ type: ch, key: '', mime: '', arrIndex: 0 });
      push(ch + '\n' + indent(), 2, 1);
      i++;
      maybeSplit();
      continue;
    }
    if (ch === '}' || ch === ']') {
      stack.pop();
      push('\n' + indent() + ch, 2, 1);
      i++;
      maybeSplit();
      continue;
    }
    if (ch === ',') {
      const top = stack.at(-1);
      if (top) {
        top.key = '';
        if (top.type === '[') top.arrIndex++;
      }
      push(',\n' + indent(), 2, 1);
      i++;
      maybeSplit();
      continue;
    }
    if (ch === ':') {
      push(': ', 2);
      i++;
      continue;
    }
    if (ch === '"') {
      let j = i + 1;
      let escaped = false;
      while (j < n) {
        const c = text.charCodeAt(j);
        if (escaped) escaped = false;
        else if (c === 92) escaped = true;
        else if (c === 34) break;
        j++;
      }
      const closed = j < n && text[j] === '"';
      const rawToken = text.slice(i, closed ? j + 1 : n);
      const after = closed ? nextNonSpace(j + 1) : n;
      const top = stack.at(-1);
      const isKey = closed && after < n && text[after] === ':' && top?.type === '{';
      if (isKey) {
        let keyName = '';
        try { keyName = JSON.parse(rawToken); } catch {}
        if (top) top.key = keyName;
        push('<b>' + esc(rawToken) + '</b>', rawToken.length);
      } else {
        let decoded = null;
        if (closed && rawToken.length <= 4194304) {
          try { decoded = JSON.parse(rawToken); } catch {}
        }
        if (top && typeof decoded === 'string') {
          if (top.type === '{' && (top.key === 'mimeType' || top.key === 'mime_type')) top.mime = decoded;
          else if (top.type === '[' && top.arrIndex === 0 && /^[a-z0-9.+-]+\/[a-z0-9.+-]+$/i.test(decoded)) top.mime = decoded;
        }
        const siblingMime =
          top && ((top.type === '{' && top.key === 'data') || (top.type === '[' && top.arrIndex === 1))
            ? top.mime
            : '';
        if (inlineMedia && typeof decoded === 'string') {
          const media = parseMediaValue(decoded, siblingMime);
          if (media) {
            push(renderMediaWidget(media), 64);
            i = closed ? j + 1 : n;
            maybeSplit();
            continue;
          }
        }
        if (!closed && inlineMedia) {
          // Truncated preview cut mid-base64 image string: show clean notice instead of broken base64 wall
          const truncDataImg = /^"data:(image\/(?:png|jpeg|jpg|webp|gif|avif|bmp));base64,[A-Za-z0-9+/=]{64,}/i.exec(rawToken);
          if (truncDataImg) {
            const label = truncDataImg[1].slice(6).replace('jpeg', 'jpg').toUpperCase() + ' 图片';
            push('<span class="mediaPill"><span class="mediaBadge">' + esc(label) + '（预览已截断，展开可查看完整图片）</span></span>', 64);
            i = n;
            break;
          }
          if (siblingMime && SAFE_IMAGE_MIMES.has(siblingMime.toLowerCase()) && rawToken.length > 128 && looksLikeBase64(rawToken.slice(1))) {
            const label = siblingMime.slice(6).replace('jpeg', 'jpg').toUpperCase() + ' 图片';
            push('<span class="mediaPill"><span class="mediaBadge">' + esc(label) + '（预览已截断，展开可查看完整图片）</span></span>', 64);
            i = n;
            break;
          }
        }
        if (rawToken.length > 16384 && chunked) {
          push('<span class="str">' + codeText(rawToken) + '</span>', rawToken.length);
        } else {
          push('<span class="str">' + esc(rawToken) + '</span>', rawToken.length);
        }
      }
      i = closed ? j + 1 : n;
      maybeSplit();
      continue;
    }
    // Literals (numbers, true, false, null) or unexpected trailing tokens
    let j = i;
    while (j < n && !' \t\r\n{}[]:,"'.includes(text[j])) j++;
    const lit = text.slice(i, j);
    push('<span class="lit">' + esc(lit) + '</span>', lit.length);
    i = j;
    maybeSplit();
  }
  if (cur.length) {
    runs.push(chunked ? '<span>' + cur.join('') + '</span>' : cur.join(''));
  }
  const body = chunked && runs.length > 1 ? '<span class="codeRuns">' + runs.join('') + '</span>' : runs.join('');
  return body + (footer ? '<div class="truncNote">' + esc(footer) + '</div>' : '');
}
function renderPreviewSnippet(text, hasArchive) {
  return withMediaBucket('preview', () => {
    const raw = String(text ?? '');
    const clipped = raw.length > 12000 ? raw.slice(0, 12000) : raw;
    const trimmed = clipped.trimStart();
    let html;
    if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
      html = formatJsonLexical(clipped, { inlineMedia: true, chunked: false });
    } else {
      html = esc(clipped).replace(/&quot;([A-Za-z0-9_]+)&quot;:/g, '<b>"$1"</b>:');
    }
    if (raw.length > 12000 && !/…（[^）]+）\s*$/.test(clipped)) {
      html += '<div class="truncNote">' + (hasArchive ? '… 展开可查看完整请求' : '… 展开查看完整内容') + '</div>';
    }
    return html;
  });
}
function rawCode(s) {
  const txt = String(s ?? '');
  if (!txt) return '<div class="empty">无内容</div>';
  const trimmed = txt.trimStart();
  const jsonLike = trimmed.startsWith('{') || trimmed.startsWith('[');
  if (jsonLike && txt.length <= 4194304) {
    try {
      const parsed = JSON.parse(txt);
      if (withinTreeBudget(parsed)) return '<div class="jsonTree">' + codeHtml(parsed) + '</div>';
      return '<div class="plainCode">' + formatJsonLexical(txt, { inlineMedia: true, chunked: true }) + '</div>';
    } catch {
      return '<div class="plainCode">' + formatJsonLexical(txt, { inlineMedia: true, chunked: true }) + '</div>';
    }
  }
  if (jsonLike) return '<div class="plainCode">' + formatJsonLexical(txt, { inlineMedia: true, chunked: true }) + '</div>';
  return '<div class="plainCode">' + codeText(txt) + '</div>';
}
function displayFormat(side, pack) {
  const choices = [];
  if (pack.merged && pack.merged !== pack.raw) choices.push(['merged', '合并结果']);
  if (pack.fragments?.length > 1) choices.push(['parts', '流式分片 (' + pack.fragments.length + ')']);
  choices.push(['raw', '原始报文']);
  return { choices, show: choices.some(([v]) => v === viewSides.format) ? viewSides.format : choices[0][0] };
}
function selectedPack(data, side) {
  return data[side] || data.rounds?.[viewSides.round]?.[side] || data.rounds?.[0]?.[side];
}
function bodyText(pack, show) {
  return show === 'parts' ? pack.fragments.join('\n') : pack[show] || pack.raw;
}
function contentPanel(kind, data) {
  const req = kind === 'request',
    side = viewSides[kind];
  const pack = selectedPack(data, side) || data[kind];
  const tabs = req
    ? [
        ['request', '客户端请求'],
        ['sent', '发往上游'],
      ]
    : [
        ['response', '返回客户端'],
        ['upstream', '上游响应'],
      ];
  const hasTabs = !!data.rounds;
  const top = '<section class="viewPane" data-side="' + side + '"><div class="growrow sideTop">' +
    (hasTabs ? seg('viewSide', tabs, side) : '<b>' + (pack.title || sideTitles[side]) + '</b>');
  if (pack.deferred) {
    const status = pack.error
      ? esc(pack.error) + ' ' + act('viewSide:upstream', '重试', 'link')
      : '正在读取…';
    return top + '</div><div class="empty">' + status + '</div></section>';
  }
  const { choices, show } = displayFormat(side, pack);
  const headers =
    pack.headers && Object.keys(pack.headers).length
      ? '<details class="headers"><summary>' +
        (req ? '请求头' : '响应头') +
        '</summary>' +
        Object.entries(pack.headers)
          .map(([k, v]) => kv(esc(k), esc(v)))
          .join('') +
        '</details>'
      : '';
  const content = withMediaBucket(kind, () =>
    show === 'parts'
      ? pack.fragments
          .slice(0, viewSides.limit || 100)
          .map(
            (p, i) =>
              '<div class="piece"><div class="growrow"><small>分片 ' +
              (i + 1) +
              '</small>' +
              ico('copyFragment:' + side + '-' + i, 'copy', '复制分片', 15, 'pink') +
              '</div>' +
              rawCode(p) +
              '</div>',
          )
          .join('') +
        (pack.fragments.length > (viewSides.limit || 100)
          ? act('moreFragments', '显示更多分片', 'link seeAll')
          : '')
      : rawCode(bodyText(pack, show)),
  );
  const archiveOnlyPreview = pack.archivePart != null && !pack.fullLoaded;
  const archiveNotice =
    pack.archivePart == null
      ? ''
      : pack.fullLoaded
        ? ''
        : pack.fullPending
          ? '<div class="requestExport"><small>正在加载完整请求…</small>' +
            act('exportPart:' + pack.archivePart, icon('download', 15) + '导出完整请求', 'link') +
            '</div>'
          : pack.fullError
            ? '<div class="requestExport"><small>' + esc(pack.fullError) + '</small>' +
              act('loadFullPart:' + pack.archivePart, '重试加载', 'link') +
              act('exportPart:' + pack.archivePart, icon('download', 15) + '导出完整请求', 'link') +
              '</div>'
            : pack.archiveChunks > AUTO_LOAD_ARCHIVE_CHUNKS
              ? '<div class="requestExport"><small>较大请求（约 ' +
                (pack.archiveChunks * 0.25).toFixed(1) +
                ' MB），当前显示预览</small>' +
                act('loadFullPart:' + pack.archivePart, '加载完整内容', 'link') +
                act('exportPart:' + pack.archivePart, icon('download', 15) + '导出完整请求', 'link') +
                '</div>'
              : '<div class="requestExport"><small>正在准备完整请求…</small>' +
                act('exportPart:' + pack.archivePart, icon('download', 15) + '导出完整请求', 'link') +
                '</div>';
  return (
    top +
    (archiveOnlyPreview
      ? ''
      : '<div class="end">' +
        ico('fold:' + side, 'arrange', '折叠或展开 JSON', 16) +
        ico('copySide:' + side, 'copy', '复制' + (pack.title || sideTitles[side]), 16, 'pink') +
        '</div>') +
    '</div>' +
    '<div class="paneTools">' +
    headers +
    archiveNotice +
    (choices.length > 1 ? seg('format', choices, show) : '') +
    '</div><div class="viewCode">' +
    content +
    '</div></section>'
  );
}
function viewerBody(x) {
  if (!x)
    return (
      (phone()
        ? ''
        : '<div class="sheethead"><h2>请求与响应</h2>' + ico('closeViewer', 'close', '关闭', 18) + '</div>') +
      loading()
    );
  const data = capturePacks(x),
    v = viewSides;
  const showRound = phone() ? ['sent', 'upstream'].includes(v[v.tab]) : v.response === 'upstream' || v.request === 'sent';
  const roundPicker = data.rounds?.length > 1
    ? '<span class="viewRound"' + (showRound ? '' : ' hidden') + '>' +
      drop('round', '上游轮次', data.rounds.map((_, i) => [i, '第 ' + (i + 1) + ' 轮']), v.round) + '</span>'
    : '';
  const goCall = page === 'captures' && x.capture ? act('corresponding', '查看对应调用', 'link') : '';
  const info =
    '<div class="row wrap viewMeta">' +
    badgeFor(x) +
    '<b class="mono">' +
    esc(captureName(x)) +
    '</b>' +
    formatBadges(x, true) + replayMark(x) +
    '<small>' +
    when(x.time) +
    ' · ' +
    delay(x.total) +
    ' · ' +
    captureSize(x.size) +
    '</small>' +
    goCall + replayNote(x) +
    '</div>';
  const search =
    '<div class="search findText">' +
    icon('search', 15) +
    '<input type="text" autocomplete="off" id="findBody" aria-label="搜索正文" placeholder="搜索正文" value="' +
    esc(v.find) +
    '"><small id="hitCount"></small>' +
    ico('hit:prev', 'up', '上一个匹配', 14) +
    ico('hit:next', 'down', '下一个匹配', 14) +
    '</div>';
  const toolbar =
    '<div class="viewTools">' +
    search +
    roundPicker +
    (phone() ? '' : act('exportBody', icon('download', 15) + '导出文件', 'btn')) + replayAction(x, true) +
    '</div>';
  const title = phone()
    ? ''
    : '<div class="sheethead"><h2>请求与响应</h2>' + ico('closeViewer', 'close', '关闭 · Esc', 18) + '</div>';
  const tab = phone()
    ? seg(
        'viewKind',
        [
          ['request', '请求'],
          ['response', '响应'],
        ],
        v.tab,
      )
    : '';
  return (
    title +
    '<div class="viewerInner">' +
    info +
    toolbar +
    tab +
    '<div class="viewPanes">' +
    (phone() ? contentPanel(v.tab, data) : contentPanel('request', data) + contentPanel('response', data)) +
    '</div><div class="viewFoot"><small>请求 ID · ' +
    esc(x.capture || x.rid) +
    '</small>' +
    act('copy:id', '复制请求 ID', 'link') +
    '</div></div>'
  );
}
function showViewer(key) {
  if (!captureID()) return toast('未保存这条请求与响应');
  resetViewer();
  if (phone())
    return enterPane(
      'request',
      () => {
        mode = 'raw';
        viewSides.tab = 'response';
      },
      key,
    );
  const dialog = $('#viewer');
  const record = selectedCapture();
  if (!record || !dialog.firstChild || dialog.dataset.capture !== record.id) {
    dialog.innerHTML = viewerBody(record);
    dialog.dataset.capture = record?.id || '';
  } else {
    syncReplayElements(dialog);
    for (const pane of dialog.querySelectorAll('.viewCode')) pane.scrollTop = pane.scrollLeft = 0;
  }
  dialog.showModal();
  loadDetail();
  if (record) {
    loadUpstream(record);
    loadArchivedRequest(record);
  }
  document.body.classList.add('reading');
}
function closeMediaLightbox() {
  document.querySelectorAll('.mediaLightbox').forEach((el) => el.remove());
}
function closeViewer() {
  clearFindTimer();
  closeMediaLightbox();
  if ($('#viewer').open) $('#viewer').close();
  document.body.classList.remove('reading');
}
function refreshViewer(changed) {
  const record = selectedCapture();
  const dialog = $('#viewer');
  const packs = record && capturePacks(record);
  if (phone()) {
    const panel = $('#root .viewerInner .viewPane');
    if (panel && packs && changed && viewSides.tab === changed && panel.dataset.side === viewSides[changed])
      panel.outerHTML = contentPanel(changed, packs);
    else paint();
  } else {
    const panes = dialog.querySelectorAll('.viewPane');
    // Keep the other pane's scroll position, disclosure state and selection.
    if (changed && packs && panes.length === 2) {
      const picker = dialog.querySelector('.viewRound');
      if (picker) picker.hidden = viewSides.request !== 'sent' && viewSides.response !== 'upstream';
      for (const [i, side] of ['request', 'response'].entries()) {
        if (changed === side || (changed === 'round' && viewSides[side] !== side))
          panes[i].outerHTML = contentPanel(side, packs);
      }
    } else {
      dialog.innerHTML = viewerBody(record);
    }
    dialog.dataset.capture = record && !changed && !viewSides.find && viewSides.request === 'request' &&
      viewSides.response === 'response' && viewSides.format === 'merged' && !viewSides.limit ? record.id : '';
  }
  if (record) {
    loadUpstream(record);
    loadArchivedRequest(record);
  }
  if (viewSides.find) findText();
}
// A large value may span many layout blocks. Search each logical value once,
// then split its highlights at the block boundaries, keeping a single hit.
function markText(nodes, pattern, hits) {
  const text = nodes.length === 1 ? nodes[0].data : nodes.map(n => n.data).join('');
  pattern.lastIndex = 0;
  let match = pattern.exec(text);
  if (!match) return;
  let base = 0;
  for (const n of nodes) {
    const end = base + n.length;
    if (match.index < end) {
      const wrapper = document.createElement('span');
      wrapper.className = 'textHits';
      let pos = 0;
      do {
        if (match.index >= base) hits.push([]);
        const start = Math.max(0, match.index - base);
        const mark = document.createElement('mark');
        mark.textContent = n.data.slice(start, pattern.lastIndex - base);
        hits.at(-1).push(mark);
        wrapper.append(n.data.slice(pos, start), mark);
        pos = pattern.lastIndex - base;
        if (pattern.lastIndex > end) break;
        match = hits.length < 5000 ? pattern.exec(text) : null;
      } while (match && match.index < end);
      wrapper.append(n.data.slice(pos));
      n.replaceWith(wrapper);
      if (!match) break;
    }
    base = end;
  }
}
const viewerHits = new WeakMap();
function findText(dir = 0) {
  clearFindTimer();
  const root = phone() ? $('#root .viewerInner') : $('#viewer .viewerInner');
  const field = root?.querySelector('#findBody');
  if (!field) return;
  const v = viewSides;
  let hits = viewerHits.get(field);
  if (!dir || !hits || field.value !== v.find) {
    v.find = field.value;
    v.index = 0;
    hits = [];
    viewerHits.set(field, hits);
    for (const span of root.querySelectorAll('.viewCode .textHits')) span.replaceWith(span.textContent);
    if (v.find) {
      const pattern = new RegExp(v.find.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'giu');
      for (const area of root.querySelectorAll('.viewCode')) {
        const iter = document.createTreeWalker(area, NodeFilter.SHOW_TEXT);
        let node, last;
        const groups = [];
        while ((node = iter.nextNode())) {
          if (node.parentElement.closest('summary, button, .mediaMeta, .truncNote')) continue;
          const runs = node.parentElement.closest('.codeRuns');
          if (runs && last === runs) groups.at(-1).push(node);
          else groups.push([node]);
          last = runs;
        }
        for (const group of groups) {
          if (hits.length >= 5000) break;
          markText(group, pattern, hits);
        }
      }
    }
  } else if (hits.length) {
    for (const m of hits[v.index]) m.classList.remove('match');
    v.index = (v.index + hits.length + dir) % hits.length;
  }
  root.querySelector('#hitCount').textContent = v.find ? (hits.length ? v.index + 1 + ' / ' + hits.length : '0 / 0') : '';
  const hit = hits[v.index];
  if (hit) {
    for (const m of hit) m.classList.add('match');
    for (let n = hit[0].parentElement; n; n = n.parentElement) if (n.tagName === 'DETAILS') n.open = true;
    hit[0].scrollIntoView({ block: 'nearest', inline: 'nearest' });
  }
}

// Layout blocks do not represent extra line breaks in the captured text.
document.addEventListener('copy', (event) => {
  if (!event.clipboardData || event.defaultPrevented) return;
  const selection = document.getSelection();
  if (!selection || selection.isCollapsed || !selection.rangeCount) return;
  const range = selection.getRangeAt(0);
  const el = range.commonAncestorContainer;
  if (el.nodeType === 1 && el.matches('.viewCode .codeRuns, .viewCode .plainCode, .viewCode .str')) {
    event.clipboardData.setData('text/plain', range.toString());
    event.preventDefault();
  }
});
async function viewerAction(op, v) {
  if (op === 'closeMediaLightbox') return closeMediaLightbox();
  if (op === 'copyMedia') {
    const entry = viewerMedia.get(v);
    if (!entry) return toast('媒体数据已释放，请重新打开查看');
    return copy(entry.raw, '已复制 Base64');
  }
  if (op === 'toggleBase64') {
    const entry = viewerMedia.get(v);
    if (!entry) return;
    const scope = $('#viewer')?.open ? $('#viewer') : $('#root');
    const box = scope?.querySelector('.mediaField[data-media-id="' + v + '"]');
    if (!box) return;
    const rawEl = box.querySelector('.mediaRaw');
    const btn = box.querySelector('.mediaToggle');
    const opening = rawEl.hidden;
    if (opening && !rawEl.dataset.filled) {
      rawEl.innerHTML = '<span class="str">' + codeText(JSON.stringify(entry.raw)) + '</span>';
      rawEl.dataset.filled = '1';
    }
    rawEl.hidden = !opening;
    if (btn) btn.textContent = opening ? '收起 Base64' : '查看 Base64';
    return;
  }
  if (op === 'zoomMedia') {
    const entry = viewerMedia.get(v);
    if (!entry?.isImage) return;
    closeMediaLightbox();
    const host = $('#viewer')?.open ? $('#viewer') : document.body;
    const overlay = document.createElement('div');
    overlay.className = 'mediaLightbox';
    if (host === document.body) {
      overlay.style.position = 'fixed';
      overlay.style.zIndex = '9999';
    }
    overlay.innerHTML =
      '<img class="mediaLightboxImg" src="' + esc(entry.src) + '" alt="' + esc(entry.label) + '">' +
      '<div class="mediaLightboxBar"><span>' + esc(entry.label) + '</span>' +
      act('copyMedia:' + entry.id, '复制 Base64', 'link') +
      act('closeMediaLightbox', '关闭', 'link') +
      '</div>';
    overlay.addEventListener('click', (ev) => {
      if (ev.target === overlay) closeMediaLightbox();
    });
    host.appendChild(overlay);
    return;
  }
  const x = selectedCapture();
  if (!x) return;
  if (op === 'loadFullPart') {
    return loadArchivedRequest(x, true);
  }
  if (op === 'moreFragments') viewSides.limit = (viewSides.limit || 100) + 100;
  if (op === 'viewSide') {
    const side = ['request', 'sent'].includes(v) ? 'request' : 'response';
    viewSides[side] = v;
    if (v === 'upstream') {
      const pack = selectedPack(capturePacks(x), v);
      if (pack?.deferred) pack.error = '';
    }
    return refreshViewer(side);
  }
  if (op === 'viewKind') viewSides.tab = v;
  if (op === 'format') viewSides.format = v;
  if (op === 'exportPart') {
    const part = Number(v);
    return download(
      x.rid + (part ? '-upstream-' + part : '-request') + '.txt',
      await api('exportCapture', { id: x.id, part }),
    );
  }
  if (op === 'exportBody' && (x.requestParts || capParts(x).some((r) => r.deferredUpstream)))
    return download(x.rid + '.json', await api('exportCapture', { id: x.id }), 'application/json');
  if (op === 'exportBody')
    return download(
      x.rid + '.json',
      JSON.stringify({
        id: x.id,
        model: x.model,
        method: x.method,
        path: x.path,
        status: x.status,
        ...x.data,
      }),
      'application/json',
    );
  if (op === 'hit') return findText(v === 'next' ? 1 : -1);
  if (op === 'copySide') {
    const p = selectedPack(capturePacks(x), v);
    return copy(bodyText(p, displayFormat(v, p).show));
  }
  if (op === 'copyFragment') {
    const [side, i] = v.split('-');
    return copy(selectedPack(capturePacks(x), side).fragments[i]);
  }
  if (op === 'fold') {
    const items = $$('.viewPane[data-side="' + v + '"] .node'),
      open = !items.some((d) => d.open);
    items.forEach((item) => (item.open = open));
    return;
  }
  refreshViewer(op === 'format' || op === 'moreFragments' ? 'response' : null);
}
$('#viewer').addEventListener('cancel', (e) => {
  if ($('#viewer').querySelector('.mediaLightbox')) {
    e.preventDefault();
    closeMediaLightbox();
  }
});
$('#viewer').addEventListener('close', (e) => {
  const dialog = e.currentTarget;
  if (dialog.open) return;
  closeMediaLightbox();
  document.body.classList.remove('reading');
  if (!dialog.dataset.capture) {
    clearMediaBucket('request');
    clearMediaBucket('response');
    dialog.replaceChildren();
  }
});
$('#viewer').addEventListener('click', (e) => {
  if (e.target !== $('#viewer')) return;
  const r = e.target.getBoundingClientRect();
  if (e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom) closeViewer();
});
document.addEventListener('input', (e) => {
  if (e.target.id === 'findBody') {
    $('#viewer').dataset.capture = '';
    clearFindTimer();
    if (!e.target.value) findText();
    else findTimer = setTimeout(() => { findTimer = 0; findText(); }, 120);
  }
});
