'use strict';

// Installed only in the local, bundled top-level WebView2 document. No
// credentials or privileged request headers are sent to a browser listener.
(() => {
  const host = globalThis.chrome?.webview;
  if (!host || !['https://panel.gggateway.invalid/', 'https://panel.gggateway.invalid/index.html'].includes(location.href) ||
      window !== window.top) return;
  const post = (message) => host.postMessage(JSON.stringify(message));
  // The host can distinguish a stalled navigation from a script error,
  // even when a later script never finishes initializing.
  post({ op: 'boot' });
  let starting = true;
  window.addEventListener('error', (event) => {
    if (!starting) return;
    const resource = event.filename || event.target?.src || event.target?.href || '';
    const file = resource.split('/').pop();
    if (!event.error && !file.endsWith('.js') && !file.endsWith('.css')) return;
    post({ op: 'bootError', file, line: event.lineno || 0, fault: event.error?.name || 'load' });
  }, true);
  const nonce = crypto.getRandomValues(new Uint32Array(2)).join('-');
  const pending = new Map();
  let next = 0;
  host.addEventListener('message', ({ data }) => {
    if (data?.op === 'closeQuery') {
      post({op: 'closeReply', id: data.id, dirty: !!globalThis.ggPanel.unsaved?.()});
      return;
    }
    const call = pending.get(data?.id);
    if (call) call(data);
  });

  function request(action, body, signal) {
    return new Promise((resolve, reject) => {
      const id = nonce + '-' + ++next;
      const aborted = () => new DOMException('请求已取消', 'AbortError');
      if (signal?.aborted) return reject(aborted());
      let stream, queued = 0;
      const finish = () => {
        signal?.removeEventListener('abort', abort);
        pending.delete(id);
      };
      const abort = () => {
        if (!pending.has(id)) return;
        finish();
        post({ id, op: 'cancel' });
        if (stream) stream.error(aborted());
        else reject(aborted());
      };
      const acknowledge = () => {
        while (queued > 0 && stream.desiredSize > 0) {
          post({ id, op: 'ack' });
          queued--;
        }
      };
      pending.set(id, (message) => {
        if (message.failed) {
          finish();
          const error = Error('面板数据传输中断，请重试');
          if (stream) stream.error(error);
          else reject(error);
        } else if (message.status) {
          const content = new ReadableStream({
            start(controller) { stream = controller; },
            pull: acknowledge,
            cancel: abort,
          }, { highWaterMark: 2 });
          resolve(new Response(content, {
            status: message.status,
            headers: { 'Content-Type': message.type || 'application/json' },
          }));
        } else if (message.data) {
          const raw = atob(message.data);
          const bytes = new Uint8Array(raw.length);
          for (let i = 0; i < raw.length; i++) bytes[i] = raw.charCodeAt(i);
          stream.enqueue(bytes);
          queued++;
          acknowledge();
        } else if (message.done) {
          finish();
          stream.close();
        }
      });
      signal?.addEventListener('abort', abort, { once: true });
      try {
        post({ id, op: 'call', action, body });
        if (action === 'state') starting = false;
      } catch (error) {
        finish();
        reject(error);
      }
    });
  }
  globalThis.ggPanel = {
    request,
    theme: (dark, color, mode) => post({ op: 'theme', dark, color, mode }),
  };
})();
