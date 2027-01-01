'use strict';

// Prompt tokens already include cached tokens. Tool input is separate.
function callTokens(usage) {
  if (!usage) return null;
  const count = (n) => (Number.isFinite(n) ? Math.max(0, Math.trunc(n)) : 0);
  const prompt = count(usage.promptTokenCount);
  const cached = Math.min(prompt, count(usage.cachedContentTokenCount));
  const tools = count(usage.toolUsePromptTokenCount);
  const text = count(usage.candidatesTokenCount);
  const thoughts = count(usage.thoughtsTokenCount);
  const input = prompt + tools;
  const output = text + thoughts;
  if (!input && !output && usage.promptTokenCount == null && usage.candidatesTokenCount == null) return null;
  return { input, output, cached, uncached: prompt - cached, tools, text, thoughts };
}

// Round tenths together so displayed shares add up to exactly 100.0%.
function tokenShares(counts) {
  const total = counts.reduce((sum, n) => sum + n, 0);
  if (!total) return [];
  const shares = counts.map((n) => Math.floor((1000 * n) / total));
  const rest = 1000 - shares.reduce((sum, n) => sum + n, 0);
  const ranked = counts.map((n, i) => ({ i, remainder: (1000 * n) % total }));
  ranked.sort((a, b) => b.remainder - a.remainder);
  for (const { i } of ranked.slice(0, rest)) shares[i]++;
  return shares;
}

const callRate = (n, denominator) =>
  denominator ? Number(((n * 100) / denominator).toFixed(1)) + '%' : '—';

function tokenComposition(u) {
  if (!u) return '';
  const parts = [
    ['未缓存输入', u.uncached, 'prompt'],
    ['缓存命中', u.cached, 'cache'],
    ...(u.tools ? [['工具输入', u.tools, 'tool']] : []),
    ['思考', u.thoughts, 'thought'],
    ['输出正文', u.text, 'text'],
  ];
  const tenths = tokenShares(parts.map((p) => p[1]));
  const total = (title, count, note) =>
    `<div><span>${title}</span><strong>${fmt(count)}</strong><small>${note}</small></div>`;
  const strip = parts
    .filter(([, count]) => count > 0)
    .map(([, count, key]) => `<i class="token-${key}" style="flex-grow:${count}"></i>`)
    .join('');
  const rows = parts
    .map(
      ([label, count, key], i) => `<li class="token-${key}">
        <span class="tokenLabel">${label}</span>
        <span class="tokenCount">${fmt(count)}</span>
        ${tenths.length ? `<span class="tokenShare">${(tenths[i] / 10).toFixed(1)}%</span>` : ''}
      </li>`,
    )
    .join('');
  const toolNote = u.tools ? '<span class="toolNote">（含工具输入）</span>' : '';
  return `<section class="callBlock">
    <h3>Token 构成</h3>
    <div class="detailSurface composition">
      <div class="tokenTotals">
        ${total('输入' + toolNote, u.input, '缓存命中率 ' + callRate(u.cached, u.input))}
        ${total('输出', u.output, '思考占比 ' + callRate(u.thoughts, u.output))}
      </div>
      ${strip ? `<div class="tokenStrip" aria-hidden="true">${strip}</div>` : ''}
      <ul class="tokenParts${tenths.length ? ' withShares' : ''}">${rows}</ul>
    </div>
  </section>`;
}

function generationSpeed(x) {
  if (!x.status || x.status < 200 || x.status >= 400) return '';
  const sampled = x.generationStartTokens > 0;
  if (!sampled && (!x.stream || !x.first)) return '';
  const ms = sampled ? x.generationEndMs - (x.generationStartMs || 0) : x.total - x.first;
  const generated = x.output - (x.generationStartTokens || 0);
  return ms >= 100 && generated > 0 ? fmt(Math.round((1000 * generated) / ms)) + ' t/s' : '';
}

const callTime = (x) =>
  x.status
    ? delay(x.total)
    : `<span data-call-start="${Number(x.time)}">${delay(Math.max(0, Date.now() - x.time))}</span>`;

const callEvents = new Map([
  ['收到请求', ['receive', 'neutral']],
  ['解析模型', ['models', 'neutral']],
  ['选择账号', ['personCircle']],
  ['切换账号', ['arrows']],
  ['跳过账号', ['skip', 'warning']],
  ['签名完成', ['signature']],
  ['上游尝试失败', ['failure', 'failure']],
  ['重试', ['retry', 'warning']],
  ['自动重试', ['retry', 'warning']],
  ['刷新会话', ['refresh']],
  ['停止尝试', ['warn', 'warning']],
  ['跳过重试', ['skip', 'warning']],
  ['模型冷却', ['clock', 'warning']],
  ['首段响应', ['bolt']],
  ['自动续写', ['appendText']],
  ['工具调用', ['tool']],
  ['搜索来源', ['search']],
  ['请求结束', ['check', 'success']],
  ['匹配待回放响应', ['replay']],
  ['回放完成', ['check', 'success']],
  ['客户端断开', ['close', 'neutral']],
  ['响应已收全', ['check', 'success']],
]);
const eventAliases = new Map([
  ['选中账号', '选择账号'],
  ['网页签名', '签名完成'],
  ['收到首包', '首段响应'],
  ['收到上游首段响应', '首段响应'],
  ['长输出续写', '自动续写'],
  ['请求完成', '请求结束'],
  ['请求取消', '请求结束'],
  ['请求失败', '请求结束'],
]);

function timelineStep(x, step) {
  const title = eventAliases.get(step.name) || step.name || '其他事件';
  let [glyph, tone = 'accent'] = callEvents.get(title) || ['info', 'neutral'];
  let note = step.note || '';
  if (title === '收到请求') {
    note ||= x.path || '';
    if (x.method && note.startsWith('/')) note = x.method + ' ' + note;
  } else if (title === '首段响应' && !note) {
    note = x.stream ? '收到上游首段内容' : '收到上游首段响应';
  } else if (title === '自动续写' && step.outputLimit) {
    note += (note ? ' · ' : '') + '输出上限 ' + fmt(step.outputLimit) + ' tokens';
  } else if (title === '请求结束') {
    if (x.status === 499 || step.name === '请求取消') [glyph, tone] = ['close', 'neutral'];
    else if (x.status >= 400 || step.name === '请求失败') [glyph, tone] = ['failure', 'failure'];
    else if (x.blocked) [glyph, tone] = ['warn', 'warning'];
    if (!note || note === String(x.status)) {
      const reasons = [...new Set([x.finishReason, x.clientFinish].filter(Boolean))].join(' → ');
      note = reasons || (x.status ? 'HTTP ' + x.status : '');
    }
  }
  if (step.resumeAt) note += (note ? ' · ' : '') + when(step.resumeAt) + ' 恢复';
  return `<li class="step step-${tone}">
    <span class="stepIcon" aria-hidden="true">${icon(glyph, 15)}</span>
    <div class="stepText"><strong>${esc(title)}</strong>${note ? `<small>${esc(note)}</small>` : ''}</div>
    <span class="stepTime">+${delay(Math.max(0, step.offset || 0))}</span>
  </li>`;
}

function timeline(x) {
  if (!x.timeline?.length) return '';
  return `<section class="callBlock">
    <div class="tlCaption"><h3>调度与执行时间线</h3><small>相对收到请求</small></div>
    <ol class="timeline detailSurface">${x.timeline.map((step) => timelineStep(x, step)).join('')}</ol>
  </section>`;
}

function callSummary(x) {
  const messageTone = x.status === 499 ? 'muted' : x.blocked ? 'warn' : 'neg';
  const actions = [
    x.diagnosis ? act('copy:diagnosis', icon('copy', 15) + '复制诊断', 'soft') : '',
    x.capture ? act('detail:raw', icon('docs', 15) + '查看请求与响应', 'soft') : '',
    x.replayOf ? act('replaySource:' + x.replayCapture, icon('docs', 15) + '查看原记录', 'soft') : replayAction(x),
  ].join('');
  const captureNote = !x.replayOf && !x.capture && state.options?.captures?.enabled
    ? `<small class="captureNote">${x.status ? '此请求暂无请求与响应记录。' : '请求完成后可查看保存的请求与响应。'}</small>`
    : '';
  return `<div class="callSummary detailSurface">
    <div class="callIdentity">${badgeFor(x)}<div>
      <strong class="mono">${esc(x.model || x.path || '未知模型')}</strong>
      <div class="callDate">${when(x.time)}</div>
      <div class="callMeta">${callBadges(x, true)}</div>
    </div></div>
    ${capabilityTags(x)}
    ${x.message ? `<div class="callError ${messageTone}">${esc(x.message)}</div>` : ''}
    ${actions ? `<div class="detailLinks">${actions}</div>` : ''}${replayNote(x) || captureNote}
  </div>`;
}

function requestInfo(x) {
  const a = account(x.a);
  const name = x.account || a?.n;
  const selected = name
    ? esc(name) + (x.tier && tier(x.tier) ? ' · ' + esc(x.tier) : '') +
      (x.switches ? ' · 尝试 ' + fmt(x.switches + 1) + ' 个' : '')
    : '';
  const user = a
    ? act('account:' + a.id, `<span>${selected}</span>` + icon('right', 13), 'detailAccount')
    : selected + (x.a ? ' · 已删除' : '');
  const field = (label, value) => (value ? kv(label, `<span class="mono">${esc(value)}</span>`) : '');
  const rows = [
    field('请求 ID', x.id),
    field('路径', x.path),
    field('客户端模型', x.model),
    field('上游模型', x.upstream),
    field('思考配置', x.upstream && (x.thinking || '模型默认')),
    name ? kv(!x.status ? '当前账号' : x.status < 400 ? '命中账号' : '最后尝试账号', user) : '',
    field('API Key 名称', x.key),
    field('原请求 ID', x.replayOf),
    field('上游请求', x.replayOf ? '0 次' : x.upstreamRequests && fmt(x.upstreamRequests) + ' 次'),
    field('自动重试', fmt(x.retries) + ' 次'),
    field('切换账号', fmt(x.switches) + ' 次'),
    field('刷新会话', fmt(x.refreshes) + ' 次'),
    field('自动续写', fmt(x.rounds) + ' 轮'),
    field('累计等待', x.retryWaitMs ? delay(x.retryWaitMs) : '0 秒'),
    field('上游结束原因', x.finishReason),
    field('客户端结束原因', x.clientFinish !== x.finishReason && x.clientFinish),
    field('错误类型', x.errorType),
    field('工具', x.toolNames?.join(' · ')),
    field('搜索来源', x.sources && fmt(x.sources) + ' 个'),
  ].join('');
  return `<section class="callBlock"><h3>请求信息</h3><div class="requestInfo detailSurface">${rows}</div></section>`;
}

function inspect(x) {
  const copyID = !phone() && x ? ico('copy:id', 'copy', '复制请求 ID', 16) : '';
  const buttons = detailButtons(copyID);
  if (!x) return active ? panel('调用详情', loading(), buttons, 'inspector') : blankPanel('调用详情');
  const metrics = [
    chipValue('首字', x.first ? delay(x.first) : !x.status && x.stream ? '等待首字' : '—'),
    chipValue(x.status ? '总耗时' : '已用', callTime(x)),
    chipValue('生成速度', generationSpeed(x) || (!x.status && x.first && x.stream ? '生成中' : '—')),
  ].join('');
  const body = `<div class="content" data-call-id="${esc(x.id)}">
    ${callSummary(x)}
    <div class="aStats">${metrics}</div>
    ${detailError ? loading() : timeline(x)}
    ${tokenComposition(callTokens(x.usage))}
    ${requestInfo(x)}
  </div>`;
  return panel('调用详情', body, buttons, 'inspector callDetail');
}
