'use strict';

// The console authenticates the stream exactly like its other POST requests.
// The cursor identifies replacements by group, so only the newest pending
// value of a group needs to survive a blocked main thread or a hidden tab.
let liveRequest = null, snapshotRequest = null, failures = 0, pollUntil = 0;
let queuedState = null, paintFrame = 0, deferredPaint = 0;
const pendingViews = new Set();

async function readEvents(body, receive, activity) {
  const reader = body.getReader(), decoder = new TextDecoder();
  let buffer = '', type = '', data = [];
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) return;
      activity();
      buffer += decoder.decode(value, { stream: true });
      let start = 0, end;
      while ((end = buffer.indexOf('\n', start)) !== -1) {
        const line = buffer.slice(start, end).replace(/\r$/, '');
        start = end + 1;
        if (!line) {
          if (data.length) receive(type, JSON.parse(data.join('\n')));
          type = '';
          data = [];
        } else if (line.startsWith('event:')) type = line.slice(6).trim();
        else if (line.startsWith('data:')) data.push(line.slice(5).replace(/^ /, ''));
      }
      buffer = buffer.slice(start);
    }
  } finally {
    reader.releaseLock();
  }
}

function stopStream() {
  clearTimeout(refreshTimer);
  liveRequest?.abort();
  liveRequest = null;
}
function suspendUpdates() {
  stopStream();
  snapshotRequest?.abort();
  snapshotRequest = null;
  requestVersion++;
  clearTimeout(deferredPaint);
  cancelAnimationFrame(paintFrame);
  paintFrame = 0;
}
function resetUpdates() {
  suspendUpdates();
  offline = false;
  failures = pollUntil = 0;
  queuedState = null;
  pendingViews.clear();
}
function schedule(wait = 0) {
  clearTimeout(refreshTimer);
  if (!access || !state || changingPassword || document.hidden || liveRequest || snapshotRequest) return;
  if (typeof ReadableStream === 'undefined' || typeof TextDecoder === 'undefined' || Date.now() < pollUntil) {
    const interval = state.starting ? 900 : state.active?.length ? 1400 : running ? 3000 : 6000;
    refreshTimer = setTimeout(() => run(refresh()), Math.min(interval, pollUntil > Date.now() ? pollUntil - Date.now() : interval));
  } else refreshTimer = setTimeout(connectStream, wait);
}
function consoleCursor() {
  return state ? { launch: state.launch, revision: state.revision, recheckAt: state.recheckAt } : {};
}
async function connectStream() {
  if (liveRequest || snapshotRequest || !state || !access || changingPassword || document.hidden) return;
  const controller = liveRequest = new AbortController();
  const started = Date.now();
  let ready = false, reload = false, fallback = false, timeout;
  const arm = (ms) => {
    clearTimeout(timeout);
    timeout = setTimeout(() => controller.abort(), ms);
  };
  arm(8000);
  try {
    const response = await api('events', consoleCursor(), controller.signal);
    if (response.status === 409) {
      reload = true;
      return;
    }
    if (!response.ok || !response.body?.getReader ||
        !/^text\/event-stream\b/i.test(response.headers.get('Content-Type') || '')) {
      fallback = true;
      return;
    }
    await readEvents(response.body, (type, patch) => {
      if (controller !== liveRequest || controller.signal.aborted) return;
      if (type === 'ready') {
        ready = true;
        offline = false;
        arm(60000);
      } else if (type === 'patch') {
        if (!ready || !Number.isSafeInteger(patch.revision)) throw Error('无效的状态更新');
        if (patch.revision <= (queuedState?.revision ?? state.revision)) return;
        queuedState = Object.assign(queuedState || {}, patch);
        queueView();
      }
    }, () => { if (ready) arm(60000); });
  } catch {
    // Includes an interrupted stream, a proxy buffering the first frame and
    // an invalid response. Explicit cancellation detaches the controller.
  } finally {
    clearTimeout(timeout);
    controller.abort();
    if (controller === liveRequest) {
      liveRequest = null;
      if (ready && Date.now() - started > 15000) failures = 0;
      if (reload) {
        failures = 0;
        run(refresh());
      } else if (fallback || ++failures >= 3) {
        failures = 0;
        pollUntil = Date.now() + 60000;
        run(refresh());
      } else {
        schedule(750 * 2 ** (failures - 1) + Math.random() * 200);
      }
    }
  }
}

function queueView(key) {
  if (key) pendingViews.add(key);
  if (paintFrame || !state || document.hidden) return;
  clearTimeout(deferredPaint);
  paintFrame = requestAnimationFrame(() => {
    paintFrame = 0;
    if (!state || document.hidden || snapshotRequest) return;
    // A settings change from another console can invalidate the open picker.
    if (queuedState?.keys && popAction === 'overviewKeys' && !$('#popup').hidden &&
        (!sameValue(queuedState.keys, state.keys) || !sameValue(queuedState.keyMasks, state.keyMasks)))
      hidePopup(true);
    // A replay can expire or be claimed while this console is reading or
    // confirming it. Keep the revision and the rest of the patch queued.
    if (queuedState) {
      const replay = Object.hasOwn(queuedState, 'replay') && !sameValue(queuedState.replay, state.replay);
      const receiving = Object.hasOwn(queuedState, 'receiving') && !sameValue(queuedState.receiving, state.receiving);
      if (replay) state.replay = queuedState.replay;
      if (receiving) state.receiving = queuedState.receiving;
      if (replay || receiving) syncReplayControls(replay, receiving);
    }
    if (busyView() || composing) {
      if (queuedState?.runId != null && page === 'settings') {
        let changed = false;
        for (const k of ['runId', 'started', 'starting', 'paused']) {
          if (!Object.hasOwn(queuedState, k) || queuedState[k] === state[k]) continue;
          state[k] = queuedState[k];
          pendingViews.add(k);
          changed = true;
        }
        if (changed) {
          born = state.started || 0;
          running = !!born;
          if (!phone()) {
            patchElement($('#root header'), heading());
            stamp();
          }
          saveStatus();
        }
      }
      // Only retry when there is pending work, never spin an idle render loop.
      deferredPaint = setTimeout(() => queueView(), 300);
      return;
    }
    const patch = queuedState;
    queuedState = null;
    const changes = new Set(pendingViews);
    pendingViews.clear();
    if (patch) {
      for (const k of Object.keys(patch)) {
        if (k === 'revision' || k === 'recheckAt') continue;
        if (sameValue(patch[k], state[k])) patch[k] = state[k];
        else changes.add(k);
      }
      useState({ ...state, ...patch }, changes);
    }
    if (changes.size) updateView(changes);
  });
}

// Compare only fields in the incoming patch. No full-state serialization.
function sameValue(a, b) {
  if (a === b) return true;
  if (!a || !b || typeof a !== 'object' || typeof b !== 'object' || Array.isArray(a) !== Array.isArray(b)) return false;
  const keys = Object.keys(a);
  return keys.length === Object.keys(b).length && keys.every(k => Object.hasOwn(b, k) && sameValue(a[k], b[k]));
}

// Returning to the foreground during a save cannot immediately resume
// updates. A failed save also skips the normal post-save snapshot.
function resumeAfterSave() {
  if (!liveRequest && !snapshotRequest) schedule();
}
function resumeUpdates() {
  if (document.hidden || !state || changingPassword || saving) return;
  if (queuedState || pendingViews.size) queueView();
  if (pollUntil > Date.now() || typeof ReadableStream === 'undefined') run(refresh());
  else schedule();
}
document.addEventListener('visibilitychange', () => {
  if (document.hidden) {
    hidePopup();
    if (state && !saving) suspendUpdates();
    else stopStream();
  } else {
    resumeUpdates();
    if (typeof scheduleReleaseCheck === 'function') scheduleReleaseCheck();
  }
});
window.addEventListener('pagehide', suspendUpdates);
window.addEventListener('pageshow', (e) => { if (e.persisted) resumeUpdates(); });
window.addEventListener('online', () => {
  if (!liveRequest && !snapshotRequest) {
    failures = pollUntil = 0;
    resumeUpdates();
  }
});
