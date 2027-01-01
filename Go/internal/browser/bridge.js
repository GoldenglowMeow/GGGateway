// The same interface as WAAShellBridge in the iOS app. The page never receives Google cookies.
(() => {
  const install = async ({
    scriptDigest,
    entryGlobal,
    interpreterSource,
    bytecode,
    flagIDs,
    flagBuckets,
    persistedToken,
  }) => {
    if (window.__waaVM && typeof window.__waaVM.shutdown === 'function') {
      try {
        window.__waaVM.shutdown();
      } catch (_) {}
    }
    window.__waaVM = null;

    const digest = String(scriptDigest || '');
    const entry = String(entryGlobal || '');
    if (!entry) throw new Error('GG_ENTRY');

    if (window.__waaScriptDigest !== digest || !window[entry] || typeof window[entry].a !== 'function') {
      const source = String(interpreterSource || '');
      if (!source) throw new Error('GG_SOURCE');
      const script = document.createElement('script');
      script.textContent = source;
      (document.head || document.documentElement).appendChild(script);
      script.remove();
      window.__waaScriptDigest = digest;
    }

    const holder = window[entry];
    if (!holder || typeof holder.a !== 'function') {
      throw new Error('GG_ENTRY');
    }

    const bootstrapFlags = [
      Array.isArray(flagIDs) ? flagIDs : [],
      Array.isArray(flagBuckets) ? flagBuckets : [],
    ];
    const initialState =
      typeof persistedToken === 'string' && persistedToken.length > 0 ? persistedToken : undefined;
    const noop = function () {};
    const loggers = [noop, noop, noop, noop];

    await new Promise((resolve, reject) => {
      let settled = false;
      const timer = setTimeout(() => {
        if (!settled) {
          settled = true;
          reject(new Error('GG_INIT_TIMEOUT'));
        }
      }, 15000);
      try {
        holder.a(
          String(bytecode || ''),
          function (snapshotFn, shutdownFn) {
            if (settled) return;
            settled = true;
            clearTimeout(timer);
            if (typeof snapshotFn !== 'function') {
              reject(new Error('GG_SNAPSHOT'));
              return;
            }
            window.__waaVM = {
              snapshot: snapshotFn,
              shutdown: typeof shutdownFn === 'function' ? shutdownFn : null,
            };
            resolve(true);
          },
          true,
          undefined,
          noop,
          bootstrapFlags,
          initialState,
          false,
          loggers,
        );
      } catch (err) {
        if (!settled) {
          settled = true;
          clearTimeout(timer);
          reject(err);
        }
      }
    });
    return { ok: true };
  };
  const sign = async ({ digest, promptSample }) => {
    const vm = window.__waaVM;
    if (!vm || typeof vm.snapshot !== 'function') {
      throw new Error('GG_NOT_READY');
    }
    const field =
      document.getElementById('gg-prompt-input') || document.querySelector('ms-prompt-box textarea');
    const digestText = typeof digest === 'string' && digest.length > 0 ? digest : '';
    const nextSample = typeof promptSample === 'string' ? promptSample : '';
    if (field && (digestText.length > 0 || nextSample.length > 0)) {
      const sampleText = nextSample.length > 0 ? nextSample : 'hi';
      field.value = sampleText;
      try {
        field.dispatchEvent(
          new window.InputEvent('input', { bubbles: true, inputType: 'insertText', data: sampleText }),
        );
      } catch (_) {
        field.dispatchEvent(new window.Event('input', { bubbles: true }));
      }
      field.dispatchEvent(new window.Event('change', { bubbles: true }));
    }
    const binding = digestText ? { content: digestText } : undefined;
    try {
      const proof = await new Promise((resolve, reject) => {
        let settled = false;
        const timer = setTimeout(() => {
          if (!settled) {
            settled = true;
            reject(new Error('GG_SIGN_TIMEOUT'));
          }
        }, 15000);
        try {
          vm.snapshot(
            function (value) {
              if (settled) return;
              settled = true;
              clearTimeout(timer);
              resolve(String(value || ''));
            },
            [binding, undefined, undefined, undefined],
          );
        } catch (err) {
          if (!settled) {
            settled = true;
            clearTimeout(timer);
            reject(err);
          }
        }
      });
      return proof;
    } finally {
      if (field && field.value !== '') {
        field.value = '';
      }
    }
  };
  window.addEventListener('message', function connect(event) {
    if (event.source !== window || event.origin !== location.origin || event.data !== 'connect' || !event.ports[0]) return;
    window.removeEventListener('message', connect);
    const port = event.ports[0];
    port.onmessage = async ({ data }) => {
      try {
        const value = await { install, sign }[data.type](data.payload);
        port.postMessage({ id: data.id, value });
      } catch (error) {
        // Never send raw JS messages, script source or request data to the host.
        let code = data.type === 'install' ? 'GG_INIT' : 'GG_SIGN';
        try {
          const message = error?.message;
          if (['GG_ENTRY', 'GG_SOURCE', 'GG_INIT', 'GG_INIT_TIMEOUT', 'GG_SNAPSHOT', 'GG_NOT_READY',
               'GG_SIGN_TIMEOUT', 'GG_SIGN'].includes(message)) {
            code = message;
          } else {
            const name = error?.name;
            if (['TypeError', 'SyntaxError', 'ReferenceError', 'RangeError', 'EvalError', 'URIError',
                 'SecurityError', 'InvalidStateError', 'NotSupportedError'].includes(name)) code += '|' + name;
          }
        } catch (_) {}
        port.postMessage({ id: data.id, error: code });
      }
    };
    port.postMessage({ ready: true });
  });
})();
