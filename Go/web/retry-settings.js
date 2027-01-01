'use strict';

// Values are kept even when the corresponding master switch is off.
const retryConditions = {
  demand: ['模型高负载',
    'AI Studio 提示当前模型繁忙，例如返回 503 并提示「high demand」。',
    '同一模型的其他账号也可能受影响。可以稍等片刻再试。'],
  temporary: ['临时限流',
    'AI Studio 提示每分钟限流，或只提示用量上限和相对重置时间，未明确给出每日额度信息。',
    '同账号重试会遵守上游指定的等待时间。如果要求等待超过 60 秒，网关会跳过这次重试。'],
  daily: ['每日额度耗尽',
    'AI Studio 返回 429，明确指出当前账号在这个模型上的每日请求次数或 Token 已用完。',
    '以 AI Studio 返回的额度信息为准。即使「模型额度」里还有预估余量，也可能触发这条规则。'],
  rate: ['其他限流',
    'AI Studio 返回 429，但无法确定是临时限流还是当前模型的每日额度耗尽。',
    '例如，响应没有说明限流原因，或只提到了其他模型的额度。'],
  service: ['上游服务异常',
    'AI Studio 返回可重试的 5xx 错误，或出现特定的服务路由异常。',
    '提示模型繁忙的 503 归入「模型高负载」。服务路由异常不会触发冷却。'],
  timeout: ['上游连接超时',
    '连接 AI Studio 或等待响应时超时，或上游返回 408。',
    '如果已经收到了 AI Studio 返回的 504，则按「上游服务异常」处理。'],
  disconnect: ['上游连接中断',
    'GG Gateway 无法连接到 AI Studio，或在收到完整响应前连接中断。',
    '如果已经收到模型生成的内容，网关会返回错误，避免重复生成。'],
  signing: ['签名失败',
    'GG Gateway 在发送请求前没能通过浏览器生成有效签名，例如签名脚本执行出错。',
    '可通过「运行诊断」检查浏览器能否启动，再到「运行日志」查看签名错误。'],
  auth: ['认证失败',
    'AI Studio 返回 401（不含 unauthorized_client），或返回 403 并提示没有调用权限。',
    '开启「认证失败时刷新会话」后，每次调用中每个账号最多刷新一次。客户端填错 API Key 不会触发这条规则。'],
  verify: ['账号需要验证',
    'AI Studio 返回 403，明确要求先完成账号验证。网关会将该账号标记为「需要验证」，暂时跳过它。',
    '请先在 Google 完成验证，再到「账号池」为该账号选择「已验证，恢复使用」。'],
  other: ['其他上游错误',
    '上游返回了无法归类的错误，或未返回有效的生成结果。',
    '默认直接返回错误，不触发冷却。明确的请求错误不受此项影响。'],
};
const retryChoices = [
  ['retrySwitch', '重试后切号'], ['retry', '仅重试'], ['switch', '直接切号'], ['return', '返回错误'],
];
const intervalChoices = [['fixed', '固定间隔'], ['linear', '线性递增'], ['exponential', '指数退避']];
const retryLimits = {
  maxAccounts: ['最多尝试账号数', '个', 2, 9999, [2, 3, 5, 10]],
  maxAttempts: ['总尝试次数上限', '次', 1, 9999, [3, 5, 10, 20]],
  rateSeconds: [retryConditions.rate[0], '秒', 1, 86400, [10, 30, 60, 300], 'rate'],
  serviceSeconds: [retryConditions.service[0], '秒', 1, 86400, [5, 15, 30, 60], 'service'],
};
const retryDefaults = () => ({ retry: false, retries: 1, retryMs: 5000, retryPolicy: clone(state.retryDefaults) });
const retryRulesModified = rules => Object.keys(retryConditions).some(k => rules[k] !== state.retryDefaults.rules[k]);
const retryPolicyModified = () => Object.entries(retryDefaults()).some(([k, v]) =>
  JSON.stringify(prefs[k]) !== JSON.stringify(v));

function retryInfo(key, scope = phone() ? 'mobile' : 'editor', label = '') {
  const [title, meaning, detail] = retryConditions[key];
  const id = 'retryInfo-' + scope + '-' + key;
  const cooldown = key === 'daily'
    ? '开启后，仅暂停该账号的当前模型。上游未提供有效刷新时间时，先冷却 1 分钟。'
    : key === 'service' ? '仅暂停该账号的当前模型。模型高负载和服务路由异常不会触发冷却。'
    : '冷却期间仅跳过该账号的当前模型。关闭冷却不会改变重试或切号策略。';
  return `<button type="button" class="retryInfo" aria-label="${label || title}说明" aria-expanded="false"
      aria-controls="${id}" aria-describedby="${id}">${label || title}${icon('info', 17)}</button>
    <span class="retryExplanation" role="tooltip" id="${id}" hidden>
      <strong>${title}</strong>${meaning}<span>${scope === 'cooldown' ? cooldown : detail}</span>
    </span>`;
}

// Keep the explanation inside the active dialog so it stays accessible.
// Position it outside the row layout to avoid moving the selectors.
let openRetryInfo;
function hideRetryInfo() {
  if (!openRetryInfo) return false;
  const { button, tip } = openRetryInfo;
  openRetryInfo = null;
  button.setAttribute('aria-expanded', 'false');
  if (tip.hidden || !button.isConnected) return false;
  tip.hidden = true;
  return true;
}
function toggleRetryInfo(button) {
  const same = openRetryInfo?.button === button;
  if (hideRetryInfo() && same) return;
  const tip = button.nextElementSibling;
  const row = button.closest('.kv');
  const anchor = row.getBoundingClientRect();
  openRetryInfo = { button, tip, row, anchor };
  button.setAttribute('aria-expanded', 'true');
  tip.hidden = false;
  const gap = 6, margin = 12;
  const below = innerHeight - anchor.bottom - margin - gap;
  const above = anchor.top - margin - gap;
  tip.style.maxHeight = Math.max(above, below) + 'px';
  const left = Math.max(margin, Math.min(anchor.left, document.documentElement.clientWidth - tip.offsetWidth - margin));
  const top = tip.offsetHeight <= below ? anchor.bottom + gap : anchor.top - gap - tip.offsetHeight;
  tip.style.left = left + 'px';
  tip.style.top = top + 'px';
}
function dismissRetryInfo(event) {
  if (!openRetryInfo) return;
  const { button, tip, row, anchor } = openRetryInfo;
  if (button.contains(event.target) || tip.contains(event.target)) return;
  // A scroll that brought the button into view may be delivered after the click.
  if (event.type === 'scroll') {
    const now = row.getBoundingClientRect();
    if (now.top === anchor.top && now.left === anchor.left) return;
  }
  hideRetryInfo();
}
document.addEventListener('pointerdown', dismissRetryInfo);
document.addEventListener('focusin', dismissRetryInfo);
document.addEventListener('scroll', dismissRetryInfo, { capture: true, passive: true });
window.addEventListener('resize', hideRetryInfo);

function retryLimit(k) {
  const [name, unit, min, max, choices, condition] = retryLimits[k];
  const value = prefs.retryPolicy[k];
  const custom = customRetryLimits.has(k) || (value && !choices.includes(value));
  const options = [[0, unit === '秒' ? '关闭' : '不限'], ...choices.map(n =>
    [n, unit === '秒' && n % 60 === 0 ? n / 60 + ' 分钟' : n + ' ' + unit]), ['custom', '自定义']];
  const picker = drop('retryLimit-' + k, name, options, custom ? 'custom' : value);
  const label = condition ? retryInfo(condition, 'cooldown') : name;
  if (!custom) return kv(label, picker);
  const title = { '秒': '自定义时长', '个': '自定义账号数', '次': '自定义次数' }[unit];
  return '<div class="retryCustom">' + kv(label, picker) +
    numberRow(title, 'retryPolicy.' + k, min, max, unit) + '</div>';
}

function waitPreview() {
  const n = Math.min(10, prefs.retries);
  const list = Array.from({ length: n }, (_, i) => {
    const factor = { fixed: 1, linear: i + 1, exponential: 2 ** i }[prefs.retryPolicy.interval];
    return Math.min(60000, prefs.retryMs * factor) / 1000;
  });
  const sequence = list.every(v => v === list[0])
    ? list[0] === 0 ? '立即重试' : '每次等待 ' + list[0] + ' 秒'
    : '依次等待 ' + list.join(' → ') + ' 秒';
  return '每个账号最多重试 ' + n + ' 次，' + sequence + '。';
}
function retrySettings() {
  const policy = prefs.retryPolicy;
  const reset = prefButton('retryReset', 'retry', '恢复默认', '', '恢复重试与冷却的默认设置', retryPolicyModified() ? '' : 'disabled');
  const auto = prefGroup('自动重试', togglePref('同账号重试', 'retry') + (prefs.retry
    ? numberRow('重试次数', 'retries', 1, 10, '次') +
      numberRow('重试间隔', 'retryMs', 0, 60000, '毫秒') +
      kv('间隔策略', drop('retryInterval', '间隔策略', intervalChoices, policy.interval)) : ''),
    prefs.retry ? '<span id="retryPreview" aria-live="polite">' + waitPreview() + '</span>' : '');
  const switching = prefGroup('账号切换', togglePref('失败后自动切号', 'retryPolicy.switch') +
    (policy.switch ? retryLimit('maxAccounts') : ''),
    policy.switch ? '按调度顺序切换，首次选中的账号也计入上限。' : '同一次调用只使用一个账号。');
  const rules = act('retryRules', '<span>处理策略</span><span>' +
    (retryRulesModified(policy.rules) ? '已自定义' : '默认') + icon('right', 15) + '</span>', 'retryEntry');
  const handling = prefGroup('错误处理', rules + togglePref('认证失败时刷新会话', 'retryPolicy.refresh'),
    '可按错误类型设置策略。' + (policy.refresh ? '一次调用中，每个账号最多刷新一次会话。' : ''));
  const dailyLabel = '额度耗尽后自动冷却';
  const cooling = prefGroup('自动冷却', kv(retryInfo('daily', 'cooldown', dailyLabel),
    toggle('setting:retryPolicy.dailyCooldown', policy.dailyCooldown, dailyLabel)) +
    retryLimit('rateSeconds') + retryLimit('serviceSeconds'),
    policy.dailyCooldown ? '上游提示每日额度耗尽时，暂停使用该账号的对应模型，直至额度刷新。' :
    (saved.retryPolicy.dailyCooldown ? '保存后将解除已有的每日额度冷却。' : '') + '收到额度耗尽提示后，仍可使用该账号调用对应模型。');
  const advanced = prefGroup('高级', retryLimit('maxAttempts'),
    '包括首次尝试、重试、切号和刷新会话后的重发。自动续写不计入上限。');
  const groups = auto + switching + handling + cooling + advanced;
  return phone()
    ? groups + '<div class="retryReset">' + reset + '</div>'
    : '<div class="retryTitle"><h3>重试与冷却</h3>' + reset + '</div>' + groups;
}

function effectiveRetry(k, value) {
  const policy = prefs.retryPolicy;
  if (policy.maxAttempts === 1) return k === 'verify' ? '标记并返回错误' : '返回错误';
  const change = policy.switch && (value === 'retrySwitch' || value === 'switch');
  if (k === 'auth' && policy.refresh) return change ? '刷新会话后切号' : '仅刷新会话';
  if (k === 'verify') return change ? '标记并切号' : '标记并返回错误';
  const retry = prefs.retry && (value === 'retrySwitch' || value === 'retry');
  return retry ? change ? '重试后切号' : '仅重试' : change ? '直接切号' : '返回错误';
}
function policyChoices(k) {
  if (k === 'verify') return [['switch', '标记并切号'], ['return', '标记并返回错误']];
  if (k !== 'auth') return retryChoices;
  return prefs.retryPolicy.refresh
    ? [['switch', '刷新会话后切号'], ['return', '仅刷新会话']]
    : retryChoices.slice(2);
}
function retryRuleRow(k, value) {
  const [title] = retryConditions[k];
  const choices = policyChoices(k);
  const effective = effectiveRetry(k, value);
  const selected = choices.find(([key]) => key === value)[1];
  const hint = selected === effective ? '' : '<small class="settingHint">当前生效 · ' + effective + '</small>';
  return kv(retryInfo(k) + hint, drop('retryRule-' + k, title, choices, value));
}
function retryRulesContent(rules) {
  const rows = Object.keys(retryConditions).map(k => retryRuleRow(k, rules[k])).join('');
  const disabled = [!prefs.retry && '同账号重试', !prefs.retryPolicy.switch && '自动切号'].filter(Boolean);
  const note = prefs.retryPolicy.maxAttempts === 1 ? '总尝试次数上限为 1 次，失败后会直接返回错误。' :
    disabled.length ? '已关闭' + disabled.join('和') + '。已选策略会保留，重新开启后生效。' :
    '仅在输出内容前重试或切号。没有其他可用账号时，返回错误。';
  return '<p class="retryRuleHint">' + note + '</p><div class="panel prefSurface retryRows">' + rows + '</div>';
}
function resetRulesButton(rules) {
  return prefButton('retryRuleReset', 'retry', '恢复默认', '', '恢复默认处理策略', retryRulesModified(rules) ? '' : 'disabled');
}
function mobileRetryRules() {
  const rules = prefs.retryPolicy.rules;
  return mobileBack('处理策略') + '<div class="configGrid phoneConfig"><section class="prefsBlock" id="mobileRetryRules">' +
    retryRulesContent(rules) + '<div class="retryReset">' + resetRulesButton(rules) + '</div></section>' + saveArea() + '</div>';
}

let rulesDraft;
function showRetryEditor() {
  const dialog = $('#retryEditor');
  dialog.innerHTML = '<div class="sheethead row"><h2 class="grow" id="ruleTitle">处理策略</h2>' +
    ico('retryCancel', 'close', '关闭') + '</div><div class="prefsBlock retryRuleBody">' +
    retryRulesContent(rulesDraft) + '</div><div class="retryRuleFoot">' + resetRulesButton(rulesDraft) +
    '<span class="grow"></span>' + act('retryCancel', '取消', 'btn') + act('retryApply', '应用', 'primary') + '</div>';
  if (!dialog.open) dialog.showModal();
}
function retryAction(op) {
  const dialog = $('#retryEditor');
  switch (op) {
    case 'retryRules':
      if (phone()) return enterPane('retryRules');
      rulesDraft = clone(prefs.retryPolicy.rules);
      return showRetryEditor();
    case 'retryCancel':
      return dialog.close();
    case 'retryApply':
      prefs.retryPolicy.rules = rulesDraft;
      dialog.close();
      break;
    case 'retryRuleReset':
      if (dialog.open) {
        rulesDraft = clone(state.retryDefaults.rules);
        return showRetryEditor();
      }
      prefs.retryPolicy.rules = clone(state.retryDefaults.rules);
      break;
    case 'retryReset':
      return ask('恢复默认设置？', '仅恢复重试、切号和冷却设置，保存后生效。', '恢复默认', () => {
        customRetryLimits.clear();
        Object.assign(prefs, retryDefaults());
        paint();
      });
  }
  paint();
}
function changeRetryChoice(t, kind) {
  if (kind.startsWith('retryRule-')) {
    const editing = $('#retryEditor').open;
    const rules = editing ? rulesDraft : prefs.retryPolicy.rules;
    const k = kind.slice('retryRule-'.length);
    rules[k] = t.value;
    const panel = editing ? $('#retryEditor') : $('#mobileRetryRules');
    const changed = panel.querySelector('[data-action="retryRuleReset"]');
    changed.disabled = !retryRulesModified(rules);
    patchElement(t.closest('.kv'), retryRuleRow(k, t.value));
    if (!editing) saveStatus();
    return;
  }
  if (kind === 'retryInterval') prefs.retryPolicy.interval = t.value;
  else if (kind.startsWith('retryLimit-')) {
    const key = kind.slice('retryLimit-'.length);
    if (t.value === 'custom') {
      customRetryLimits.add(key);
      if (!prefs.retryPolicy[key]) prefs.retryPolicy[key] = retryLimits[key][4][0];
      paint();
      const input = $('#number-retryPolicy-' + key);
      if (input) {
        input.focus();
        input.select();
      }
      return;
    }
    customRetryLimits.delete(key);
    prefs.retryPolicy[key] = Number(t.value);
  }
  paint();
}
function updateRetryPreview() {
  const el = $('#retryPreview');
  if (el) el.textContent = waitPreview();
  const reset = $('#pref-retry [data-action="retryReset"]');
  if (reset) reset.disabled = !retryPolicyModified();
}
